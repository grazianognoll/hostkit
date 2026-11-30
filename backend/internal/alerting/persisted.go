package alerting

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"
)

type StateStore interface {
	Claim(context.Context, Condition, time.Time, time.Duration) (bool, error)
	Recover(context.Context, time.Time, map[Condition]struct{}) error
	Record(context.Context, Event) error
	Recent(context.Context) ([]Event, error)
}

type SQLState struct{ DB *sql.DB }

func (s SQLState) Claim(ctx context.Context, c Condition, at time.Time, cooldown time.Duration) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var claimed int64
	err = tx.QueryRowContext(ctx, `WITH candidate AS (
 SELECT $1 AS name, $2 AS resource, CAST($3 AS BIGINT) AS at, CAST($4 AS BIGINT) AS cutoff, CAST($5 AS BIGINT) AS failed_cutoff
 )
 INSERT INTO alert_state (name,resource,last_sent_at,observed_at,last_state,count)
 SELECT name,resource,at,at,'active',1 FROM candidate WHERE TRUE
 ON CONFLICT(name,resource) DO UPDATE SET
 last_sent_at=excluded.last_sent_at, observed_at=excluded.observed_at,
 last_state='active', count=alert_state.count+1
 WHERE alert_state.observed_at <= excluded.observed_at AND alert_state.last_sent_at < excluded.last_sent_at AND
 (alert_state.last_state='recovered' OR
  (alert_state.last_state='failed' AND alert_state.last_sent_at <= (SELECT failed_cutoff FROM candidate)) OR
  alert_state.last_sent_at <= (SELECT cutoff FROM candidate))
 RETURNING last_sent_at`, c.Name, c.Resource, at.UnixNano(), at.Add(-cooldown).UnixNano(), at.Add(-min(30*time.Second, cooldown)).UnixNano()).Scan(&claimed)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.ExecContext(ctx, `UPDATE alert_state SET observed_at=$1 WHERE name=$2 AND resource=$3 AND observed_at<$1`, at.UnixNano(), c.Name, c.Resource)
		if err != nil {
			return false, err
		}
		return false, tx.Commit()
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO alert_history(name,resource,sent_at,delivery) VALUES ($1,$2,$3,'claimed')`, c.Name, c.Resource, claimed); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s SQLState) Recover(ctx context.Context, at time.Time, firing map[Condition]struct{}) error {
	// Give other replicas time to report a still-firing condition. A
	// transient omission from one observer must not reset the cooldown.
	cutoff := at.Add(-2 * time.Minute).UnixNano()
	rows, err := s.DB.QueryContext(ctx, `SELECT name,resource FROM alert_state WHERE last_state<>'recovered' AND observed_at<$1`, cutoff)
	if err != nil {
		return err
	}
	var recovered []Condition
	for rows.Next() {
		var c Condition
		if err := rows.Scan(&c.Name, &c.Resource); err != nil {
			rows.Close()
			return err
		}
		if _, ok := firing[c]; !ok {
			recovered = append(recovered, c)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range recovered {
		if _, err := s.DB.ExecContext(ctx, `UPDATE alert_state SET last_state='recovered', observed_at=$1 WHERE name=$2 AND resource=$3 AND observed_at<$4`, at.UnixNano(), c.Name, c.Resource, cutoff); err != nil {
			return err
		}
	}
	return nil
}

func (s SQLState) Record(ctx context.Context, e Event) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE alert_history SET delivery=$1 WHERE name=$2 AND resource=$3 AND sent_at=$4`, e.Delivery, e.Name, e.Resource, e.At.UnixNano()); err != nil {
		return err
	}
	if e.Delivery == "failed" {
		if _, err := tx.ExecContext(ctx, `UPDATE alert_state SET last_state='failed' WHERE name=$1 AND resource=$2 AND last_sent_at=$3 AND last_state='active'`, e.Name, e.Resource, e.At.UnixNano()); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM alert_history WHERE (name,resource,sent_at) NOT IN (SELECT name,resource,sent_at FROM alert_history ORDER BY sent_at DESC,name,resource LIMIT 100)`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s SQLState) Recent(ctx context.Context) ([]Event, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT name,resource,sent_at,delivery FROM alert_history ORDER BY sent_at DESC,name,resource LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]Event, 0)
	for rows.Next() {
		var e Event
		var at int64
		if err := rows.Scan(&e.Name, &e.Resource, &at, &e.Delivery); err != nil {
			return nil, err
		}
		e.At = time.Unix(0, at).UTC()
		events = append(events, e)
	}
	return events, rows.Err()
}

func NewPersisted(cooldown time.Duration, send func(context.Context, Event) error, state StateStore) *Notifier {
	n := New(cooldown, send)
	n.state = state
	return n
}

func (n *Notifier) evaluatePersisted(ctx context.Context, at time.Time, firing []Condition, complete bool) {
	seen := make(map[Condition]struct{}, len(firing))
	for _, c := range firing {
		if _, ok := seen[c]; ok {
			continue
		}
		seen[c] = struct{}{}
		claimed, err := n.state.Claim(ctx, c, at, n.cooldown)
		if err != nil {
			slog.Error("claim alert", "error", err)
			continue
		}
		if !claimed {
			continue
		}
		e := Event{Condition: c, At: at, Delivery: "local"}
		if n.send != nil {
			e.Delivery = "sent"
			if n.send(ctx, e) != nil {
				e.Delivery = "failed"
			}
		}
		if err := n.state.Record(ctx, e); err != nil {
			slog.Error("record alert", "error", err)
		}
	}
	if !complete {
		return
	}
	if err := n.state.Recover(ctx, at, seen); err != nil {
		slog.Error("record alert recoveries", "error", err)
	}
}

func (n *Notifier) RecentContext(ctx context.Context) ([]Event, error) {
	if n.state != nil {
		return n.state.Recent(ctx)
	}
	return n.Recent(), nil
}

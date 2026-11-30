package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func Deliver(ctx context.Context, store repository.BillingRepository, send func(context.Context, []byte, string) error, now func() time.Time) (bool, error) {
	e, err := store.Claim(ctx, now(), time.Minute)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(e)
	if err == nil {
		err = send(ctx, body, e.ID)
	}
	var failure string
	at := now()
	var next time.Time
	if err != nil {
		failure = err.Error()
		next = at.Add(min(time.Hour, 5*time.Second<<min(e.Attempts-1, 10)))
	}
	return true, store.Complete(ctx, e, at, failure, next)
}

func Run(ctx context.Context, store repository.BillingRepository, send func(context.Context, []byte, string) error) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		for i := 0; i < 100 && ctx.Err() == nil; i++ {
			delivered, err := Deliver(ctx, store, send, time.Now)
			if err != nil {
				slog.Warn("billing outbox delivery failed", "error", err)
				break
			}
			if !delivered {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

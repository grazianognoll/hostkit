package repository

import (
	"context"
	"database/sql"
)

type CPanelSource struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
	Username     string `json:"username"`
	AllowPrivate bool   `json:"allow_private"`
	Secret       string `json:"-"`
}

type CPanelPull struct {
	JobID      int64     `json:"job_id"`
	SourceID   string    `json:"source_id"`
	Account    string    `json:"account"`
	FilesLater bool      `json:"files_later"`
	Phase      string    `json:"phase"`
	Session    string    `json:"-"`
	ImportID   *string   `json:"import_id,omitempty"`
	Status     JobStatus `json:"status"`
	Detail     *string   `json:"detail,omitempty"`
}

type CPanelSources interface {
	Create(context.Context, CPanelSource) error
	ByID(context.Context, string) (CPanelSource, error)
	List(context.Context) ([]CPanelSource, error)
	CreatePull(context.Context, CPanelPull) error
	Pull(context.Context, int64) (CPanelPull, error)
	Pulls(context.Context, string) ([]CPanelPull, error)
	Checkpoint(context.Context, Job, CPanelPull) error
}

type SQLCPanelSources struct{ DB *sql.DB }

func (r SQLCPanelSources) Create(ctx context.Context, s CPanelSource) error {
	return jobUpdated(DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO cpanel_sources(id,kind,host,port,username,allow_private,secret)
		VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(id) DO NOTHING`, s.ID, s.Kind, s.Host, s.Port, s.Username, s.AllowPrivate, s.Secret))
}

func scanSource(row interface{ Scan(...any) error }) (CPanelSource, error) {
	var s CPanelSource
	err := row.Scan(&s.ID, &s.Kind, &s.Host, &s.Port, &s.Username, &s.AllowPrivate, &s.Secret)
	return s, err
}

const sourceColumns = "id,kind,host,port,username,allow_private,secret"

func (r SQLCPanelSources) ByID(ctx context.Context, id string) (CPanelSource, error) {
	return scanSource(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+sourceColumns+" FROM cpanel_sources WHERE id=$1", id))
}

func (r SQLCPanelSources) List(ctx context.Context) ([]CPanelSource, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT "+sourceColumns+" FROM cpanel_sources ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CPanelSource{}
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r SQLCPanelSources) CreatePull(ctx context.Context, p CPanelPull) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO cpanel_pulls(job_id,source_id,account,files_later) VALUES($1,$2,$3,$4)`, p.JobID, p.SourceID, p.Account, p.FilesLater)
	return err
}

const pullSelect = `SELECT p.job_id,p.source_id,p.account,p.files_later,p.phase,p.remote_session,p.import_id,j.status,j.error
	FROM cpanel_pulls p JOIN jobs j ON j.id=p.job_id`

func scanPull(row interface{ Scan(...any) error }) (CPanelPull, error) {
	var p CPanelPull
	err := row.Scan(&p.JobID, &p.SourceID, &p.Account, &p.FilesLater, &p.Phase, &p.Session, &p.ImportID, &p.Status, &p.Detail)
	return p, err
}

func (r SQLCPanelSources) Pull(ctx context.Context, id int64) (CPanelPull, error) {
	return scanPull(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, pullSelect+" WHERE p.job_id=$1", id))
}

func (r SQLCPanelSources) Pulls(ctx context.Context, source string) ([]CPanelPull, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, pullSelect+" WHERE p.source_id=$1 ORDER BY p.job_id DESC LIMIT 100", source)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CPanelPull{}
	for rows.Next() {
		p, err := scanPull(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r SQLCPanelSources) Checkpoint(ctx context.Context, j Job, p CPanelPull) error {
	conn := DatabaseConn(ctx, r.DB)
	if err := jobUpdated(conn.ExecContext(ctx, `UPDATE jobs SET worker_id=worker_id WHERE id=$1 AND status='running' AND worker_id=$2`, j.ID, j.WorkerID)); err != nil {
		return err
	}
	return jobUpdated(conn.ExecContext(ctx, `UPDATE cpanel_pulls SET phase=$2,remote_session=$3,import_id=$4
		WHERE job_id=$1 AND EXISTS(SELECT 1 FROM jobs WHERE id=$1 AND status='running' AND worker_id=$5)`, j.ID, p.Phase, p.Session, p.ImportID, j.WorkerID))
}

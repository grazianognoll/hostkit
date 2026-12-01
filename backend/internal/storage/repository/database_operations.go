package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
)

type databaseTransactionKey struct{}

type databaseTransaction struct {
	db   *sql.DB
	conn DatabaseConnection
}

type DatabaseConnection interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func DatabaseConn(ctx context.Context, db *sql.DB) DatabaseConnection {
	if tx, ok := ctx.Value(databaseTransactionKey{}).(databaseTransaction); ok && tx.db == db {
		return tx.conn
	}
	return db
}

// DatabaseTransaction serializes database mutations per tenant and commits panel
// records together with their queued job or confirmed result.
func DatabaseTransaction(ctx context.Context, db *sql.DB, tenantID int64, postgres bool, fn func(context.Context) error) error {
	if conn := DatabaseConn(ctx, db); conn != db {
		if postgres && tenantID > 0 {
			var id int64
			if err := conn.QueryRowContext(ctx, "SELECT id FROM tenants WHERE id=$1 FOR UPDATE", tenantID).Scan(&id); err != nil {
				return err
			}
		}
		return fn(ctx)
	}
	if !postgres {
		return sqliteTenantTransaction(ctx, db, tenantID, fn)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int64
	if tenantID > 0 {
		if err := tx.QueryRowContext(ctx, "SELECT id FROM tenants WHERE id=$1 FOR UPDATE", tenantID).Scan(&id); err != nil {
			return err
		}
	}
	txCtx := context.WithValue(ctx, databaseTransactionKey{}, databaseTransaction{db, tx})
	if err := fn(txCtx); err != nil {
		return err
	}
	return tx.Commit()
}

func sqliteTenantTransaction(ctx context.Context, db *sql.DB, tenantID int64, fn func(context.Context) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil {
				// A connection with unknown transaction state must leave the pool.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
	}()
	var id int64
	if tenantID > 0 {
		if err := conn.QueryRowContext(ctx, "SELECT id FROM tenants WHERE id=?", tenantID).Scan(&id); err != nil {
			return err
		}
	}
	txCtx := context.WithValue(ctx, databaseTransactionKey{}, databaseTransaction{db, conn})
	if err := fn(txCtx); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

type DatabaseOperation struct {
	Status    string
	LastJobID int64
	LastError string
}

func databaseResourceTable(kind string) (string, error) {
	switch kind {
	case "database":
		return "managed_databases", nil
	case "user":
		return "managed_database_users", nil
	case "grant":
		return "managed_database_grants", nil
	default:
		return "", fmt.Errorf("invalid database resource")
	}
}

// Numbered placeholders below appear in binding order and work with both drivers.
func ReadDatabaseOperation(ctx context.Context, db *sql.DB, kind string, tenantID, id int64) (DatabaseOperation, error) {
	var op DatabaseOperation
	table, err := databaseResourceTable(kind)
	if err != nil {
		return op, err
	}
	err = DatabaseConn(ctx, db).QueryRowContext(ctx,
		"SELECT status, last_job_id, last_error FROM "+table+" WHERE tenant_id=$1 AND id=$2", tenantID, id).
		Scan(&op.Status, &op.LastJobID, &op.LastError)
	return op, err
}

func WriteDatabaseOperation(ctx context.Context, db *sql.DB, kind string, tenantID, id int64, op DatabaseOperation) error {
	table, err := databaseResourceTable(kind)
	if err != nil {
		return err
	}
	res, err := DatabaseConn(ctx, db).ExecContext(ctx,
		"UPDATE "+table+" SET status=$1, last_job_id=$2, last_error=$3 WHERE tenant_id=$4 AND id=$5",
		op.Status, op.LastJobID, op.LastError, tenantID, id)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err == nil && count != 1 {
		return sql.ErrNoRows
	}
	return err
}

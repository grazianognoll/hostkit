package repository

import (
	"context"
	"database/sql"
	"fmt"
)

type databaseTransactionKey struct{}

type DatabaseConnection interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func DatabaseConn(ctx context.Context, db *sql.DB) DatabaseConnection {
	if tx, ok := ctx.Value(databaseTransactionKey{}).(*sql.Tx); ok {
		return tx
	}
	return db
}

// DatabaseTransaction serializes database mutations per tenant and commits panel
// records together with their queued job or confirmed result.
func DatabaseTransaction(ctx context.Context, db *sql.DB, tenantID int64, postgres bool, fn func(context.Context) error) error {
	if DatabaseConn(ctx, db) != db {
		return fn(ctx)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if postgres {
		var id int64
		err = tx.QueryRowContext(ctx, "SELECT id FROM tenants WHERE id=$1 FOR NO KEY UPDATE", tenantID).Scan(&id)
	} else {
		var result sql.Result
		result, err = tx.ExecContext(ctx, "UPDATE tenants SET id=id WHERE id=?", tenantID)
		if err == nil {
			var count int64
			count, err = result.RowsAffected()
			if err == nil && count != 1 {
				err = sql.ErrNoRows
			}
		}
	}
	if err != nil {
		return err
	}
	if err := fn(context.WithValue(ctx, databaseTransactionKey{}, tx)); err != nil {
		return err
	}
	return tx.Commit()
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

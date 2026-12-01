package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) RunBillingUsage(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		tenants, err := s.store.Tenants().List(ctx)
		if err != nil {
			slog.Warn("list tenants for billing usage", "error", err)
		}
		for _, tenant := range tenants {
			if ctx.Err() != nil {
				break
			}
			if tenant.Status != "active" && tenant.Status != "suspended" {
				continue
			}
			if err := s.snapshotUsage(ctx, tenant, time.Now().UTC()); err != nil {
				slog.Warn("record daily usage", "tenant_id", tenant.ID, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) snapshotUsage(ctx context.Context, tenant repository.Tenant, at time.Time) error {
	day := at.Format(time.DateOnly)
	existing, err := s.store.Billing().Usage(ctx, tenant.ID, day, at.AddDate(0, 0, 1).Format(time.DateOnly))
	if err != nil || len(existing) > 0 {
		return err
	}
	u, err := s.tenantUsage(ctx, tenant, at, true)
	if err != nil {
		return err
	}
	return s.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		return s.store.Billing().RecordUsage(ctx, u)
	})
}

func (s *Server) tenantUsage(ctx context.Context, tenant repository.Tenant, at time.Time, live bool) (repository.UsageRecord, error) {
	u, err := s.store.Billing().Counts(ctx, tenant.ID)
	if err != nil {
		return u, err
	}
	u.Day, u.MeasuredAt = at.UTC().Format(time.DateOnly), at.Unix()

	if !live {
		prior, err := s.store.Billing().LatestUsage(ctx, tenant.ID)
		if err != nil {
			return u, err
		}
		if prior != nil {
			last := *prior
			u.MySQLBytes, u.PostgresBytes, u.MailBytes, u.DiskBytes = last.MySQLBytes, last.PostgresBytes, last.MailBytes, last.DiskBytes
			u.MeasuredAt, u.Day, u.BackupBytes = last.MeasuredAt, last.Day, last.BackupBytes
		}
		return u, nil
	}
	if s.cfg.BackupsEnabled {
		probe, cancel := context.WithTimeout(ctx, 45*time.Second)
		u.BackupBytes, _ = jobs.MeasureBackupStorage(probe, s.store, s.cfg.JobSecrets, s.cfg.AgentClient, tenant)
		cancel()
	}

	if disk, err := s.measureTenantUsage(ctx, tenant.ID); err == nil {
		u.DiskBytes = &disk.DiskBytes
	}
	databases, err := s.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return u, err
	}
	boxes, err := s.store.MailcowMailboxes().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return u, err
	}
	domains, err := s.store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return u, err
	}
	client, agentErr := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	totals := map[string]*int64{"mysql": ptr(int64(0)), "postgres": ptr(int64(0))}
	for _, db := range databases {
		total, ok := totals[db.Engine]
		if !ok || total == nil {
			continue
		}
		if db.Status != "active" && db.Status != "over_quota" {
			continue
		}
		if agentErr != nil || db.TenantID != tenant.ID || (tenant.Status == "suspended" && db.Engine == "mysql") {
			totals[db.Engine] = nil
			continue
		}
		bytes, err := databaseUsageSample(ctx, client, tenant.SystemID, db)
		if err != nil || bytes > math.MaxInt64-*total {
			totals[db.Engine] = nil
		} else {
			*total += bytes
		}
	}
	u.MySQLBytes, u.PostgresBytes = totals["mysql"], totals["postgres"]
	u.MailBytes = ptr(int64(0))
	byID := make(map[int64]repository.MailcowDomain, len(domains))
	for _, domain := range domains {
		byID[domain.ID] = domain
	}
	for _, box := range boxes {
		domain, ok := byID[box.MailcowDomainID]
		if !ok || !domain.MailcowActive || agentErr != nil || domain.TenantID != tenant.ID || box.TenantID != tenant.ID {
			u.MailBytes = nil
			break
		}
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		bytes, err := readMailboxUsage(probe, client, tenant, domain, box)
		cancel()
		if err != nil || bytes > math.MaxInt64-*u.MailBytes {
			u.MailBytes = nil
			break
		}
		*u.MailBytes += bytes
	}
	return u, nil
}

func databaseUsageSample(ctx context.Context, client *agentclient.Client, tenant string, db repository.ManagedDatabase) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := json.Marshal(map[string]string{"db_name": db.DBName})
	if err != nil {
		return 0, err
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Tenant: tenant, Action: db.Engine + "_database_usage", Payload: raw})
	if err != nil {
		return 0, err
	}
	var usage struct {
		Bytes *int64 `json:"usage_bytes"`
	}
	if result.Status != "ok" || json.Unmarshal([]byte(result.Output), &usage) != nil || usage.Bytes == nil || *usage.Bytes < 0 {
		return 0, errors.New("invalid database usage sample")
	}
	return *usage.Bytes, nil
}

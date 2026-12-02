package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/cronjobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) StartCron(ctx context.Context) {
	for range 4 {
		go w.loop(ctx, 2*time.Second, w.processCron)
	}
	var previous time.Time
	w.loop(ctx, 5*time.Second, func(ctx context.Context) error {
		now := time.Now()
		minute := now.Truncate(time.Minute)
		if minute.Equal(previous) {
			return nil
		}
		if err := w.scheduleCronAt(ctx, now); err != nil {
			return err
		}
		previous = minute
		return nil
	})
}

func (w *Worker) scheduleCronAt(ctx context.Context, now time.Time) error {
	minute := now.Truncate(time.Minute).Unix()
	return w.store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		repo := w.store.Cron()
		tick, err := repo.Tick(ctx, minute)
		if err != nil || !tick {
			return err
		}
		if err := repo.Expire(ctx, now.Unix()); err != nil {
			return err
		}
		due, err := repo.Due(ctx, minute)
		if err != nil {
			return err
		}
		for _, job := range due {
			schedule, err := cronjobs.Parse(job.Schedule, job.Timezone)
			var next, request int64
			if err == nil {
				next = cronjobs.Next(schedule, now)
				// A single catch-up represents the latest occurrence. Older
				// occurrences are collapsed, and its queue entry expires at the
				// next matching time. Stagger dispatch within the current minute.
				request = min(minute+((job.ID%23)*17)%23, next-1)
				request = max(now.Unix(), request)
				var active bool
				tenant, readErr := w.store.Tenants().ByID(ctx, job.TenantID)
				if readErr == nil {
					limits, limitErr := repository.EffectiveLimits(ctx, w.store, job.TenantID)
					if limitErr != nil {
						return limitErr
					}
					active = tenant.Status == "active" && limits.Get("max_cron_jobs") > 0
				} else if !errors.Is(readErr, sql.ErrNoRows) {
					return readErr
				}
				if !active {
					request = 0
				}
			}
			if err := repo.Advance(ctx, job, next, request, now.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *Worker) processCron(ctx context.Context) error {
	now := time.Now().Unix()
	repo := w.store.Cron()
	pending, err := repo.Pending(ctx, now)
	if err != nil {
		return err
	}
	for _, candidate := range pending {
		var job repository.CronJob
		err := w.store.WithDatabaseTransaction(ctx, candidate.TenantID, func(ctx context.Context) error {
			var err error
			job, err = repo.Claim(ctx, candidate.TenantID, candidate.ID, now)
			if err != nil {
				return err
			}
			_, err = w.store.AuditLogs().Create(ctx, repository.AuditLog{
				ActorRole: "system", TenantID: &job.TenantID, Action: "cron.run", Target: fmt.Sprint(job.ID),
				Result: "started", Metadata: "{}",
			})
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, time.Duration(job.Timeout+60)*time.Second)
		w.executeCron(call, &job)
		cancel()
		save, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		err = repo.Finish(save, job)
		if errors.Is(err, sql.ErrNoRows) {
			tenant, readErr := w.store.Tenants().ByID(save, job.TenantID)
			if readErr == nil && repository.TenantDeleting(tenant.Status) {
				return nil
			}
		}
		return err
	}
	return nil
}

func activeCronSite(site repository.Site, tenant int64) bool {
	return site.TenantID == tenant && site.DeploymentStatus == "active" && (site.Runtime == "php" || site.Runtime == "node")
}

func ResolveCronSite(ctx context.Context, store repository.Store, tenant int64, siteID *int64) (int64, error) {
	if siteID != nil {
		site, err := store.Sites().ByID(ctx, *siteID)
		if err != nil {
			return 0, err
		}
		if activeCronSite(site, tenant) {
			return site.ID, nil
		}
		return 0, sql.ErrNoRows
	}
	sites, err := store.Sites().ListByTenantID(ctx, tenant)
	if err != nil {
		return 0, err
	}
	var id int64
	for _, site := range sites {
		if activeCronSite(site, tenant) {
			if id != 0 {
				return 0, sql.ErrNoRows
			}
			id = site.ID
		}
	}
	if id == 0 {
		return 0, sql.ErrNoRows
	}
	return id, nil
}

func (w *Worker) executeCron(ctx context.Context, job *repository.CronJob) {
	job.LastStatus = "unavailable"
	tenant, err := w.store.Tenants().ByID(ctx, job.TenantID)
	if err != nil || tenant.Status != "active" {
		return
	}
	limits, err := repository.EffectiveLimits(ctx, w.store, tenant.ID)
	if err != nil || limits.Get("max_cron_jobs") == 0 {
		return
	}
	site, err := ResolveCronSite(ctx, w.store, tenant.ID, job.SiteID)
	if err != nil {
		return
	}
	command, err := w.secrets.Open(job.Command, cronjobs.CommandAAD(tenant.ID))
	if err != nil {
		return
	}
	client, err := agentclient.ForTenant(ctx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return
	}
	payload, err := json.Marshal(map[string]any{
		"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "site_id": site,
		"command": string(command), "timeout_seconds": job.Timeout,
		"total_cpu_cores": limits.Get("total_cpu_cores"), "total_memory_mb": limits.Get("total_memory_mb"),
		"total_pids": limits.Get("total_pids"), "runtime_slots": max(1, min(256, limits.Get("max_sites"))*2),
	})
	if err != nil {
		return
	}
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	go w.watchCronTenant(call, tenant.ID, cancel)
	result, err := client.Execute(call, agentclient.ExecuteRequest{Tenant: tenant.SystemID, Action: "cron_run", JobID: job.ID, Payload: payload})
	if err != nil || result.Status != "ok" {
		// The agent may have accepted the run before the connection was lost.
		job.LastStatus = "interrupted"
		return
	}
	var output struct {
		Status   string `json:"status"`
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}
	if json.Unmarshal([]byte(result.Output), &output) != nil || len(output.Output) > 64<<10 ||
		(output.Status != "succeeded" && output.Status != "failed" && output.Status != "timed_out") {
		job.LastStatus = "interrupted"
		return
	}
	job.LastStatus, job.LastExitCode, job.LastOutput = output.Status, &output.ExitCode, output.Output
}

// Cancel the client request as soon as deletion is queued, even if the
// deletion worker is still waiting for earlier jobs or the agent is busy.
func (w *Worker) watchCronTenant(ctx context.Context, id int64, cancel context.CancelFunc) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		tenant, err := w.store.Tenants().ByID(ctx, id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && repository.TenantDeleting(tenant.Status)) {
			cancel()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

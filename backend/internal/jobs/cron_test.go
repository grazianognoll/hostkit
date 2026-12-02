package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/cronjobs"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestCronWorkerLeaseAndDispatch(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cron.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "cron tenant", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	site, err := store.Sites().Create(ctx, repository.Site{TenantID: tenant.ID, Name: "cron site", Runtime: "node", RuntimeVersion: "22"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE sites SET deployment_status='active' WHERE id=?", site.ID); err != nil {
		t.Fatal(err)
	}
	secrets, err := secretbox.ParseKey(strings.Repeat("aa", 32))
	if err != nil {
		t.Fatal(err)
	}
	command, err := secrets.Seal([]byte("node task.js"), cronjobs.CommandAAD(tenant.ID))
	if err != nil {
		t.Fatal(err)
	}
	tick := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	repo := store.Cron()
	newJob := func(enabled bool, next int64) repository.CronJob {
		t.Helper()
		job, err := repo.Create(ctx, repository.CronJob{TenantID: tenant.ID, Schedule: "* * * * *", Timezone: "UTC",
			Command: command, Timeout: 30, NextAt: next, Enabled: enabled, CreatedAt: tick.Unix()})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	first := newJob(true, tick.Add(-time.Hour).Unix())
	second := newJob(true, tick.Add(time.Hour).Unix())
	disabled := newJob(false, first.NextAt)
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	deletionRun := make(chan struct{})
	releaseDeletionRun := make(chan struct{})
	defer close(releaseDeletionRun)
	server := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		switch calls.Add(1) {
		case 1:
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case 3:
			close(deletionRun)
			select {
			case <-r.Context().Done():
			case <-releaseDeletionRun:
			}
			return
		}
		var input struct {
			Tenant  string `json:"tenant_linux_user"`
			UID     int64  `json:"unix_uid"`
			Site    int64  `json:"site_id"`
			Command string `json:"command"`
		}
		if json.Unmarshal(request.Payload, &input) != nil || request.Action != "cron_run" || request.Tenant != tenant.SystemID ||
			input.Tenant != tenant.SystemID || input.UID != tenant.UnixUID || input.Site != site.ID || input.Command != "node task.js" ||
			r.Header.Get("X-Agent-Signature") == "" {
			t.Error("agent run used incorrect tenant scope, site, command or signing")
		}
		_, _ = fmt.Fprint(w, `{"status":"ok","output":"{\"status\":\"succeeded\",\"exit_code\":0,\"output\":\"test output\"}"}`)
	}))
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	client := agentclient.New(server.URL, "cron-fixture")
	a := NewWorker(store, client, slog.Default(), secrets)
	b := NewWorker(store, client, slog.Default(), secrets)
	// Advance a missed minute job to the latest occurrence without replaying
	// each of the missed minutes. Both schedulers compete for the same tick.
	result := make(chan error, 2)
	go func() { result <- a.scheduleCronAt(ctx, tick) }()
	go func() { result <- b.scheduleCronAt(ctx, tick) }()
	for range 2 {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	scheduled, err := repo.Get(ctx, tenant.ID, first.ID)
	if err != nil || scheduled.NextAt != tick.Add(time.Minute).Unix() || scheduled.RequestedAt < tick.Unix() {
		t.Fatalf("incorrect catch-up: %+v, %v", scheduled, err)
	}
	disabled, err = repo.Get(ctx, tenant.ID, disabled.ID)
	if err != nil || disabled.RequestedAt != 0 {
		t.Fatal("scheduler queued a disabled job")
	}
	// Dispatch the scheduled request at the real clock, independently of the
	// synthetic scheduler tick and its expiration window.
	if _, err := db.ExecContext(ctx, "UPDATE cron_jobs SET request_deadline=0 WHERE id=?", first.ID); err != nil {
		t.Fatal(err)
	}
	go func() { result <- a.processCron(ctx) }()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("run was not dispatched: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("cron dispatch did not start")
	}
	// This write must finish while the first agent response is blocked.
	if err := repo.Request(ctx, tenant.ID, second.ID, tick.Unix()); err != nil {
		t.Fatal(err)
	}
	if err := b.processCron(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("tenant runs overlapped")
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if err := b.processCron(ctx); err != nil || calls.Load() != 2 {
		t.Fatalf("manual run was not dispatched after release: %v", err)
	}
	for _, job := range []repository.CronJob{first, second} {
		stored, err := repo.Get(ctx, tenant.ID, job.ID)
		if err != nil || stored.LeaseUntil != 0 || stored.LastRunAt == nil || stored.LastStatus != "succeeded" ||
			stored.LastExitCode == nil || *stored.LastExitCode != 0 || stored.LastOutput != "test output" {
			t.Fatalf("run result not recorded: %+v, %v", stored, err)
		}
	}
	audit, err := store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant.ID, Action: "cron.run", Limit: 10})
	if err != nil || len(audit) != 2 || strings.Contains(fmt.Sprint(audit), "node task.js") {
		t.Fatal("run audit missing or contained command text")
	}
	if err := repo.Request(ctx, tenant.ID+1, first.ID, tick.Unix()); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant request returned %v", err)
	}
	if err := repo.Request(ctx, tenant.ID, first.ID, tick.Unix()); err != nil {
		t.Fatal(err)
	}
	runContext, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	go func() { result <- a.processCron(runContext) }()
	select {
	case <-deletionRun:
	case err := <-result:
		t.Fatalf("run was not dispatched before deletion: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("cron dispatch did not start")
	}
	actor, err := store.Users().Create(ctx, repository.User{Username: "cron-admin", Role: repository.RoleAdmin, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Deletions().Begin(ctx, tenant.ID, actor.ID, tenant.ClientName, "keep"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deletion did not cancel the in-flight agent call")
	}
	stopped, err := repo.Get(ctx, tenant.ID, first.ID)
	if err != nil || stopped.LastStatus != "interrupted" || stopped.LeaseUntil != 0 {
		t.Fatalf("canceled run left an incorrect result: %+v, %v", stopped, err)
	}
	if err := b.processCron(ctx); err != nil || calls.Load() != 3 {
		t.Fatalf("unexpected dispatch after deletion: %v", err)
	}
}

func TestCronExpiredLeaseIsNeverReplayed(t *testing.T) {
	db := mustOpenDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store := sqlite.NewStore(db)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "interrupted", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	repo := store.Cron()
	job, err := repo.Create(ctx, repository.CronJob{TenantID: tenant.ID, Schedule: "@daily", Timezone: "UTC", Timeout: 1, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Request(ctx, tenant.ID, job.ID, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.Claim(ctx, tenant.ID, job.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Expire(ctx, claimed.LeaseUntil); err != nil {
		t.Fatal(err)
	}
	job, err = repo.Get(ctx, tenant.ID, job.ID)
	if err != nil || job.LastStatus != "interrupted" || job.LeaseUntil != 0 || job.RequestedAt != 0 {
		t.Fatalf("expired work became runnable again: %+v, %v", job, err)
	}
}

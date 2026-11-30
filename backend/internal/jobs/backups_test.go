package jobs

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestBackupScheduleWindowAndIntervals(t *testing.T) {
	policy := BackupPolicy{IntervalDays: 2, StartMinute: 60, WindowMinutes: 2}
	tenant := "t0000000000000001"
	at := time.Date(2026, 4, 12, 1, 0, 0, 0, time.UTC)
	if policy.due(tenant, at.Add(-time.Minute), nil) || policy.due(tenant, at.Add(2*time.Minute), nil) {
		t.Fatal("scheduled outside UTC window")
	}
	due := at.Add(time.Minute)
	if !policy.due(tenant, due, nil) {
		t.Fatal("missed deterministic jitter")
	}
	yesterday := at.Add(-24 * time.Hour)
	twoDays := at.Add(-48 * time.Hour)
	if policy.due(tenant, due, &yesterday) || !policy.due(tenant, due, &twoDays) {
		t.Fatal("schedule ignored calendar-day interval")
	}
}

func TestBackupJobsAndCredentials(t *testing.T) {
	db := mustOpenDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "one", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "two", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Role: repository.RoleClient, Username: "one", PasswordHash: "unused", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	password, err := backupPassword(ctx, store, box, tenant, true)
	if err != nil || len(password) != 64 {
		t.Fatalf("password unavailable: %v", err)
	}
	envelope, err := store.Backups().Password(ctx, tenant.ID)
	if err != nil || !strings.HasPrefix(envelope, "enc:v1:") || strings.Contains(envelope, password) {
		t.Fatal("expected encrypted repository credential")
	}
	if err := store.Backups().SavePassword(ctx, other.ID, envelope); err != nil {
		t.Fatal(err)
	}
	if _, err := backupPassword(ctx, store, box, other, false); err == nil {
		t.Fatal("accepted another tenant's encrypted credential")
	}
	if repeated, err := ExportBackupPassword(ctx, store, box, tenant); repeated != password || err != nil {
		t.Fatalf("unstable password: %v", err)
	}
	now := time.Now()
	job, err := EnqueueBackup(ctx, store, tenant, user.ID, nil, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(job.Payload, password) {
		t.Fatal("persisted plaintext job secret")
	}
	if _, err := EnqueueBackup(ctx, store, tenant, user.ID, nil, false, now); !errors.Is(err, ErrBackupBusy) {
		t.Fatalf("concurrent request: %v", err)
	}
	if _, err := store.Jobs().ClaimNextPending(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("regular worker claimed backup: %v", err)
	}
	claimed, err := store.Jobs().ClaimBackup(ctx)
	if err != nil || claimed.ID != job.ID || claimed.Attempts != 1 || claimed.Status != repository.JobRunning {
		t.Fatalf("backup claim %+v: %v", claimed, err)
	}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Tenant != tenant.SystemID || request.JobID != job.ID ||
			request.Action != repository.BackupRunJob || r.Header.Get("X-Agent-Signature") == "" {
			t.Error("worker did not send a signed tenant-scoped backup request")
		}
		var input struct {
			Password string `json:"repository_password"`
			Check    bool   `json:"check"`
		}
		if json.Unmarshal(request.Payload, &input) != nil || input.Password != password || !input.Check {
			t.Error("worker sent incorrect backup credentials or policy")
		}
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok", Output: fmt.Sprintf(`{"targets":[{"target":"local","snapshot":%q,"size_bytes":12,"repository_bytes":5}]}`, strings.Repeat("a", 64))})
	}))
	defer agent.Close()
	worker := NewWorker(store, agentclient.New(agent.URL, "token"), slog.Default(), box)
	if _, err := worker.processBackup(repository.WithJobOwner(ctx, claimed), claimed); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Jobs().ByID(ctx, job.ID)
	if err != nil || updated.Status != repository.JobSucceeded || updated.Error == nil || !strings.Contains(*updated.Error, `"repository_bytes":5`) ||
		strings.Contains(updated.Payload, password) || strings.Contains(*updated.Error, password) {
		t.Fatalf("run status or result incorrect: %s %v", updated.Status, err)
	}

	if _, err := EnqueueBackup(ctx, store, tenant, user.ID, nil, false, now.Add(time.Minute)); !errors.Is(err, ErrBackupRate) {
		t.Fatalf("rate limit: %v", err)
	}
	history, err := store.Backups().Recent(ctx, other.ID, 10)
	if err != nil || len(history) != 0 {
		t.Fatalf("foreign history %+v: %v", history, err)
	}
	size := int64(14)
	if _, err := store.FeatureToggles().Upsert(ctx, repository.FeatureToggle{TenantID: tenant.ID, FeatureName: "backup_keep_daily", Enabled: true, LimitValue: &size}); err != nil {
		t.Fatal(err)
	}
	policy, err := BackupPolicyFor(ctx, store, tenant.ID)
	if err != nil || policy.KeepDaily != 14 || policy.KeepWeekly != 4 {
		t.Fatalf("retention %+v: %v", policy, err)
	}
	window := job.CreatedAt.UTC()
	start, span := int64(0), int64(1440)
	for feature, value := range map[string]*int64{"backup_start_minute_utc": &start, "backup_window_minutes": &span} {
		if _, err := store.FeatureToggles().Upsert(ctx, repository.FeatureToggle{TenantID: tenant.ID, FeatureName: feature, Enabled: true, LimitValue: value}); err != nil {
			t.Fatal(err)
		}
	}
	scheduledAt := time.Date(window.Year(), window.Month(), window.Day(), 23, 59, 0, 0, time.UTC)
	if queued, err := EnqueueBackup(ctx, store, tenant, 0, nil, true, scheduledAt); err != nil || queued.ID != 0 {
		t.Fatalf("manual backup did not cover current daily schedule: %d %v", queued.ID, err)
	}
	site, err := store.Sites().Create(ctx, repository.Site{TenantID: tenant.ID, Name: "restored"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Sites().ConfirmDeployment(ctx, tenant.ID, site.ID, "stopped"); err != nil {
		t.Fatal(err)
	}
	destination := fmt.Sprintf("sites/%d/public", site.ID)
	const message = "The site will use the restored files when next started."
	restoreAgent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		var input struct {
			Mode  string
			Asset BackupAsset
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Tenant != tenant.SystemID ||
			request.Action != repository.BackupRestoreJob || r.Header.Get("X-Agent-Signature") == "" ||
			json.Unmarshal(request.Payload, &input) != nil || input.Mode != "replace" || input.Asset.ID != site.ID {
			t.Error("worker did not send a signed restore for the selected site")
		}
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{
			Status: "ok", Output: fmt.Sprintf(`{"destination":%q,"message":%q}`, destination, message),
		})
	}))
	defer restoreAgent.Close()
	restoreWorker := NewWorker(store, agentclient.New(restoreAgent.URL, "token"), slog.Default(), box)
	selection := BackupSelection{Kind: "web", ResourceID: site.ID, Mode: "replace", Target: "local", Snapshot: strings.Repeat("a", 64), Confirm: true}
	if _, err := EnqueueBackup(ctx, store, tenant, user.ID, &selection, false, now); err != nil {
		t.Fatal(err)
	}
	restoreJob, err := store.Jobs().ClaimBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restoreWorker.processBackup(repository.WithJobOwner(ctx, restoreJob), restoreJob); err != nil {
		t.Fatal(err)
	}
	completed, err := store.Jobs().ByID(ctx, restoreJob.ID)
	var detail BackupResult
	if err != nil || completed.Status != repository.JobSucceeded || completed.Error == nil ||
		json.Unmarshal([]byte(*completed.Error), &detail) != nil || detail.Message != message || detail.Destination != destination {
		t.Fatalf("unexpected restore result: %+v, %v", detail, err)
	}

	if queued, err := EnqueueBackup(ctx, store, tenant, 0, nil, true, scheduledAt.AddDate(0, 0, 1)); err != nil || queued.ID == 0 {
		t.Fatalf("did not enqueue next day's backup: %d %v", queued.ID, err)
	}

}

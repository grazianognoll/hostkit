package jobs

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestReconciliationRecordsRepairsAndKeepsUnexpectedResources(t *testing.T) {
	db := mustOpenDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "reconcile", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	actor, err := store.Users().Create(ctx, repository.User{Username: "operator", Role: repository.RoleAdmin, Status: "active", PasswordHash: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	var repaired atomic.Bool
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request agentclient.ExecuteRequest
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.Tenant != tenant.SystemID || r.Header.Get("X-Agent-Signature") == "" {
			t.Error("inventory lacked signed tenant identity")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var account struct {
			Tenant string `json:"tenant_linux_user"`
			UID    int64  `json:"unix_uid"`
		}
		if json.Unmarshal(request.Payload, &account) != nil || account.UID != tenant.UnixUID || account.Tenant != tenant.SystemID {
			t.Error("account identity did not come from storage")
		}
		response := agentclient.ExecuteResponse{Status: "ok"}
		switch request.Action {
		case TenantInventoryAction:
			switch {
			case repaired.Load():
				response.Output = `{"sections":{"unix":{"account":"present","primary_group":"present","group:hostkit-sftp":"present"},"containers":{"foreign-service":"running"},"suspension":{"services":"active"}}}`
			default:
				response.Output = `{"sections":{"unix":{},"containers":{"foreign-service":"running"},"suspension":{"services":"active"}},"errors":{"postgres":"probe unavailable"}}`
			}
		case "create_linux_user":
			if repaired.Swap(true) {
				t.Error("duplicate account repair")
			}
		default:
			t.Errorf("unsafe or unexpected corrective job: %s", request.Action)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer agent.Close()
	worker := NewWorker(store, agentclient.New(agent.URL, "test"), slog.Default(), nil)
	enqueue := func(key string) repository.Job {
		t.Helper()
		job, err := EnqueueReconcile(ctx, store, tenant, actor.ID, key)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	process := func() {
		t.Helper()
		if err := worker.ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	first := enqueue("first-inventory")
	if duplicate := enqueue("first-inventory"); duplicate.ID != first.ID {
		t.Fatalf("idempotency key returned a different job: %d %d", first.ID, duplicate.ID)
	}
	process()
	open, err := store.Drift().Open(ctx, tenant.ID)
	if err != nil || len(open) != 5 {
		t.Fatalf("first drift snapshot: %+v %v", open, err)
	}
	items, err := store.Jobs().ListRecent(ctx, 20)
	if err != nil || len(items) != 2 {
		t.Fatalf("expected one corrective job: %+v %v", items, err)
	}
	process()
	enqueue("second-inventory")
	process()
	open, err = store.Drift().Open(ctx, tenant.ID)
	if err != nil || len(open) != 2 {
		t.Fatalf("unexpected or unavailable resources should remain open: %+v %v", open, err)
	}
	for _, item := range open {
		if item.Kind == "unix" {
			t.Fatalf("corrected account drift still open: %+v", item)
		}
	}
	log, err := store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant.ID, Action: "jobs.outcome", Limit: 20})
	if err != nil || len(log) != 3 {
		t.Fatalf("job audit: %+v %v", log, err)
	}
}

func TestCorrectiveJobsNeverRemoveUnexpectedResources(t *testing.T) {
	tenant := repository.Tenant{ID: 1, Status: "active"}
	desired := inventoryTarget{
		Sections: map[string]map[string]string{
			"containers": {"site-4-web": "running"},
			"routes":     {},
			"quota":      {"user_kib": "4096"},
			"postgres":   {"quota:t0000000000000001_example": "locked"},
		},
		ActiveSites: map[string]int64{"site-4-web": 4},
		PostgresDBs: map[string]int64{"quota:t0000000000000001_example": 1},
	}
	actual := tenantInventory{Sections: map[string]map[string]string{
		"unix":       {"account": "present", "primary_group": "present"},
		"suspension": {"services": "active"},
		"containers": {"unregistered": "running"},
		"routes":     {},
		"quota":      {"user_kib": "2048"},
		"postgres":   {"quota:t0000000000000001_example": "unlocked"},
	}}
	drift := diffInventory(tenant.ID, desired, actual)
	want := map[driftKey]string{
		{"containers", "unregistered"}:                  "",
		{"containers", "site-4-web"}:                    "",
		{"quota", "user_kib"}:                           "set_disk_quota",
		{"postgres", "quota:t0000000000000001_example"}: DatabaseQuotaRepairAction,
	}
	if len(drift) != len(want) {
		t.Fatalf("drift: %+v", drift)
	}
	for key, item := range drift {
		action, _ := correctiveAction(tenant, desired, actual, item, drift)
		if action != want[key] {
			t.Errorf("%+v repair = %q, want %q", key, action, want[key])
		}
	}
}

func TestLeaseHeartbeatAndStaleWorkerFence(t *testing.T) {
	db := mustOpenDB(t)
	db.SetMaxOpenConns(1)
	seedJobsSchema(t, db)
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenantID := int64(1)
	job, err := store.Jobs().Create(ctx, repository.Job{Type: "agent_action", ActorID: 1, TenantID: &tenantID,
		Payload: `{"action":"collect_access_stats","input":{}}`, Status: repository.JobPending})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Jobs().ClaimNextPending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expire := func() {
		t.Helper()
		if _, err := db.Exec("UPDATE jobs SET lease_until=datetime('now','-1 minute') WHERE id=?", job.ID); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	if err := store.Jobs().Heartbeat(ctx, first); err != nil {
		t.Fatal(err)
	}
	renewed, err := store.Jobs().ByID(ctx, job.ID)
	if err != nil || renewed.LeaseUntil == nil || time.Until(*renewed.LeaseUntil) < 4*time.Minute {
		t.Fatalf("heartbeat did not renew: %+v %v", renewed, err)
	}
	expire()
	second, err := store.Jobs().ClaimNextPending(ctx)
	if err != nil || second.ID != first.ID || second.WorkerID == first.WorkerID || second.Attempts != 2 {
		t.Fatalf("lease recovery: %+v %v", second, err)
	}
	if err := store.Jobs().Heartbeat(ctx, first); !errors.Is(err, repository.ErrJobChanged) {
		t.Fatalf("old heartbeat: %v", err)
	}
	if err := store.Jobs().Finish(repository.WithJobOwner(ctx, first), job.ID, repository.JobSucceeded, "{}", nil); !errors.Is(err, repository.ErrJobChanged) {
		t.Fatalf("stale worker finished a reclaimed job: %v", err)
	}
}

func TestRetryBackoffIsExponentialAndBounded(t *testing.T) {
	for _, test := range []struct {
		attempt        int
		floor, ceiling time.Duration
	}{
		{1, 2500 * time.Millisecond, 5 * time.Second},
		{2, 5 * time.Second, 10 * time.Second},
		{3, 10 * time.Second, 20 * time.Second},
		{50, 150 * time.Second, 300 * time.Second},
	} {
		samples := make(map[time.Duration]bool)
		for range 10 {
			delay := retryDelay(test.attempt)
			if delay < test.floor || delay >= test.ceiling {
				t.Errorf("attempt %d backoff: %v", test.attempt, delay)
			}
			samples[delay] = true
		}
		if len(samples) < 2 {
			t.Errorf("attempt %d has no jitter", test.attempt)
		}
	}
}

func TestExpiredFinalClaimGoesToDeadWithoutDispatch(t *testing.T) {
	db := mustOpenDB(t)
	db.SetMaxOpenConns(1)
	seedJobsSchema(t, db)
	store := sqlite.NewStore(db)
	ctx := t.Context()
	tenant := int64(1)
	lastError := "previous attempt failed"
	job, err := store.Jobs().Create(ctx, repository.Job{Type: "agent_action", ActorID: 1, TenantID: &tenant,
		Payload: `{"action":"collect_access_stats","input":{}}`, Error: &lastError, MaxAttempts: 1, Status: repository.JobPending})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Jobs().ClaimNextPending(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE jobs SET lease_until=datetime('now','-1 minute') WHERE id=?", job.ID); err != nil {
		t.Fatal(err)
	}
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("dispatched an exhausted job") }))
	defer agent.Close()
	worker := NewWorker(store, agentclient.New(agent.URL, "test"), slog.Default(), nil)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	dead, err := store.Jobs().ByID(ctx, job.ID)
	if err != nil || dead.Status != repository.JobDead || dead.Attempts != 1 || dead.Error == nil || *dead.Error != lastError {
		t.Fatalf("exhausted job: %+v %v", dead, err)
	}
}

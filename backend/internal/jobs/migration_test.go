package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	_ "modernc.org/sqlite"
)

func TestTwoNodeMigrationTransferCutoverAndRollback(t *testing.T) {
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	t.Setenv("AGENT_SIGNING_KEY", "migration-panel-key")
	store := migrationStore(t)
	ctx := context.Background()
	if _, err := store.Users().Create(ctx, repository.User{Role: repository.RoleAdmin, Username: "operator", PasswordHash: "hash", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	sourceAgent := fakeMigrationAgent(t, "source")
	targetAgent := fakeMigrationAgent(t, "target")
	source := mustMigrationNode(t, store, "source", sourceAgent.URL)
	target := mustMigrationNode(t, store, "target", targetAgent.URL)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "mover", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := placement.PlaceTenant(ctx, store, tenant.ID, &source.ID); err != nil {
		t.Fatal(err)
	}
	tenant, _ = store.Tenants().ByID(ctx, tenant.ID)
	sourceAgent.tenant = tenant.SystemID
	targetAgent.tenant = tenant.SystemID

	var migration repository.TenantMigration
	if err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		var err error
		migration, err = placement.PlanMigration(ctx, store, tenant.ID, target.ID, 1, "")
		if err != nil {
			return err
		}
		migration, err = placement.AdvanceMigration(ctx, store, migration.ID, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	worker := NewWorker(store, agentclient.New(sourceAgent.URL, "token"), slog.Default(), nil)
	migration = driveMigration(t, worker, store, migration.ID, "verifying")
	if migration.Status != "verifying" {
		t.Fatalf("status %s error %s", migration.Status, migration.Error)
	}
	if sourceAgent.bundle == nil || targetAgent.bundle == nil || !bytes.Equal(sourceAgent.bundle, targetAgent.bundle) {
		t.Fatal("bundle was not transferred to the target node")
	}

	migration, err = placement.AdvanceMigration(ctx, store, migration.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	migration, err = store.Migrations().ByID(ctx, migration.ID)
	if err != nil {
		t.Fatal(err)
	}
	if migration.Status != "completed" {
		t.Fatalf("cutover status %s error %s", migration.Status, migration.Error)
	}
	placed, err := store.Placements().ByTenantID(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if placed.WebNodeID == nil || *placed.WebNodeID != target.ID {
		t.Fatalf("placement %+v", placed)
	}

	rollbackTenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "stay", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := placement.PlaceTenant(ctx, store, rollbackTenant.ID, &source.ID); err != nil {
		t.Fatal(err)
	}
	rollbackTenant, _ = store.Tenants().ByID(ctx, rollbackTenant.ID)
	sourceAgent.tenant = rollbackTenant.SystemID
	targetAgent.tenant = rollbackTenant.SystemID
	var rollback repository.TenantMigration
	if err := store.WithDatabaseTransaction(ctx, rollbackTenant.ID, func(ctx context.Context) error {
		var err error
		rollback, err = placement.PlanMigration(ctx, store, rollbackTenant.ID, target.ID, 1, "")
		if err != nil {
			return err
		}
		rollback, err = placement.AdvanceMigration(ctx, store, rollback.ID, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rolled, err := placement.RollbackMigration(ctx, store, rollback.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rolled.CurrentJobID != nil {
		if err := worker.ProcessOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stay, err := store.Placements().ByTenantID(ctx, rollbackTenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stay.WebNodeID == nil || *stay.WebNodeID != source.ID {
		t.Fatalf("rollback moved tenant %+v", stay)
	}
}

func TestMigrationTransferRejectsTamperedChecksum(t *testing.T) {
	t.Setenv("AGENT_ALLOW_INSECURE_HTTP", "1")
	t.Setenv("AGENT_SIGNING_KEY", "migration-panel-key")
	store := migrationStore(t)
	ctx := context.Background()
	if _, err := store.Users().Create(ctx, repository.User{Role: repository.RoleAdmin, Username: "operator", PasswordHash: "hash", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	sourceAgent := fakeMigrationAgent(t, "source")
	targetAgent := fakeMigrationAgent(t, "target")
	targetAgent.tamper = true
	source := mustMigrationNode(t, store, "source", sourceAgent.URL)
	target := mustMigrationNode(t, store, "target", targetAgent.URL)
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "mover", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := placement.PlaceTenant(ctx, store, tenant.ID, &source.ID); err != nil {
		t.Fatal(err)
	}
	tenant, _ = store.Tenants().ByID(ctx, tenant.ID)
	sourceAgent.tenant = tenant.SystemID
	targetAgent.tenant = tenant.SystemID
	var migration repository.TenantMigration
	if err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		var err error
		migration, err = placement.PlanMigration(ctx, store, tenant.ID, target.ID, 1, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	migration, err = placement.AdvanceMigration(ctx, store, migration.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(store, agentclient.New(sourceAgent.URL, "token"), slog.Default(), nil)
	migration = driveMigration(t, worker, store, migration.ID, "failed")
	if migration.Status != "failed" {
		t.Fatalf("tampered transfer status %s error %s", migration.Status, migration.Error)
	}
}

func driveMigration(t *testing.T, worker *Worker, store repository.Store, id int64, want string) repository.TenantMigration {
	t.Helper()
	ctx := context.Background()
	migration, err := store.Migrations().ByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 16 && (migration.Status != want || migration.CurrentJobID != nil) && migration.Status != "failed" && migration.Status != "completed"; i++ {
		if migration.CurrentJobID != nil {
			job, jobErr := store.Jobs().ByID(ctx, *migration.CurrentJobID)
			if jobErr == nil && job.Status == repository.JobPending && job.Attempts == 0 {
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
			} else if jobErr == nil && job.Status != repository.JobSucceeded {
				job.Status = repository.JobDead
				if err := placement.OnMigrationJob(ctx, store, job); err != nil {
					t.Fatal(err)
				}
			}
		} else if migration.Status != "verifying" {
			migration, err = placement.AdvanceMigration(ctx, store, migration.ID, false)
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		migration, err = store.Migrations().ByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	return migration
}

type fakeAgent struct {
	*httptest.Server
	mu     sync.Mutex
	name   string
	tenant string
	bundle []byte
	sum    string
	tamper bool
}

func fakeMigrationAgent(t *testing.T, name string) *fakeAgent {
	t.Helper()
	agent := &fakeAgent{name: name}
	agent.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent.serve(w, r)
	}))
	t.Cleanup(agent.Close)
	return agent
}

func (a *fakeAgent) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/v1/execute":
		var req agentclient.ExecuteRequest
		_ = json.Unmarshal(body, &req)
		output := `{"status":"staged","bundle_sha256":"` + a.ensureBundle() + `","bundle_bytes":` + strconv.Itoa(len(a.bundle)) + `}`
		if req.Action == "tenant_migration_sync" || req.Action == "tenant_migration_verify" {
			sum := sha256.Sum256(a.bundle)
			output = `{"status":"ok","bundle_sha256":"` + hex.EncodeToString(sum[:]) + `","bundle_bytes":` + strconv.Itoa(len(a.bundle)) + `}`
		}
		writeSignedJSON(w, r, http.StatusOK, map[string]string{"status": "ok", "output": output})
	case "/v1/migration/manifest":
		writeSignedJSON(w, r, http.StatusOK, map[string]any{"status": "ok", "manifest": map[string]any{"bundle_sha256": a.ensureBundle()}, "signature": "sig"})
	case "/v1/migration/accept-manifest":
		writeSignedJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
	case "/v1/migration/export":
		sum := a.ensureBundle()
		mac := exportMAC(r, sum, int64(len(a.bundle)))
		w.Header().Set("X-HostKit-Bundle-SHA256", sum)
		w.Header().Set("X-HostKit-Bundle-Bytes", strconv.Itoa(len(a.bundle)))
		w.Header().Set("X-Agent-Response-Signature", mac)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(a.bundle)
	case "/v1/migration/import":
		sum := sha256.Sum256(body)
		got := hex.EncodeToString(sum[:])
		declared := r.Header.Get("X-HostKit-Bundle-SHA256")
		if a.tamper || got != declared {
			writeSignedJSON(w, r, http.StatusBadRequest, map[string]string{"error": "checksum mismatch"})
			return
		}
		a.mu.Lock()
		a.bundle = append([]byte(nil), body...)
		a.sum = got
		a.mu.Unlock()
		writeSignedJSON(w, r, http.StatusOK, map[string]any{"status": "ok", "bundle_sha256": got, "bundle_bytes": len(body)})
	default:
		writeSignedJSON(w, r, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (a *fakeAgent) ensureBundle() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bundle == nil {
		a.bundle = []byte("bundle-for-" + a.tenant)
		sum := sha256.Sum256(a.bundle)
		a.sum = hex.EncodeToString(sum[:])
	}
	return a.sum
}

func writeSignedJSON(w http.ResponseWriter, r *http.Request, status int, payload any) {
	raw, _ := json.Marshal(payload)
	secret := os.Getenv("AGENT_SIGNING_KEY")
	derive := hmac.New(sha256.New, []byte(secret))
	derive.Write([]byte("hostkit-agent-execute-v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	fmt.Fprintf(mac, "hostkit-agent-response-v1\n%s\n%d\n", r.Header.Get("X-Agent-Request-ID"), status)
	mac.Write(raw)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Agent-Response-Signature", hex.EncodeToString(mac.Sum(nil)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func exportMAC(r *http.Request, sum string, size int64) string {
	secret := os.Getenv("AGENT_SIGNING_KEY")
	derive := hmac.New(sha256.New, []byte(secret))
	derive.Write([]byte("hostkit-agent-execute-v1"))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	fmt.Fprintf(mac, "hostkit-agent-migration-export-v1\n%s\n%d\n%s\n%d\n", r.Header.Get("X-Agent-Request-ID"), http.StatusOK, sum, size)
	return hex.EncodeToString(mac.Sum(nil))
}

func migrationStore(t *testing.T) repository.Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+t.TempDir()+"/migrate.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	return sqlite.NewStore(db)
}

func mustMigrationNode(t *testing.T, store repository.Store, name, url string) repository.Agent {
	t.Helper()
	node, err := store.Agents().Create(context.Background(), repository.Agent{
		Name: name, URL: url, Token: "token", Status: "active", CapacityMaxTenants: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Agents().TouchLastSeen(context.Background(), node.ID); err != nil {
		t.Fatal(err)
	}
	return node
}

var _ = time.Second

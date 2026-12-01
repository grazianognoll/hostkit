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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestRecreationModesAndSafety(t *testing.T) {
	for _, tc := range []struct {
		name, mode, toggle, limit, want string
		manual                          bool
	}{
		{name: "default off"},
		{name: "explicitly off", mode: "off", toggle: "true"},
		{name: "report", mode: "report", toggle: "true", want: "eligible"},
		{name: "class disabled", mode: "on", toggle: "false"},
		{name: "on", mode: "on", toggle: "true", want: "recreated"},
		{name: "manual off", manual: true, want: "recreated"},
		{name: "circuit", mode: "on", toggle: "true", limit: "1", want: "circuit_open"},
		{name: "manual circuit", limit: "1", manual: true, want: "circuit_open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := mustOpenDB(t)
			db.SetMaxOpenConns(1)
			if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
				t.Fatal(err)
			}
			store := sqlite.NewStore(db)
			ctx := t.Context()
			tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "recreate", Status: "active"})
			if err != nil {
				t.Fatal(err)
			}
			other, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "other", Status: "active"})
			if err != nil {
				t.Fatal(err)
			}
			actor, err := store.Users().Create(ctx, repository.User{Username: "operator", Role: repository.RoleAdmin, Status: "active", PasswordHash: "unused"})
			if err != nil {
				t.Fatal(err)
			}
			username := tenant.SystemID + "_user"
			if _, err := store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{TenantID: tenant.ID, Username: username, Engine: "postgres", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if tc.limit != "" {
				if _, err := store.ManagedDatabaseUsers().Create(ctx, repository.ManagedDatabaseUser{TenantID: tenant.ID, Username: username + "2", Engine: "postgres", Status: "active"}); err != nil {
					t.Fatal(err)
				}
			}
			var created atomic.Bool
			agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request agentclient.ExecuteRequest
				if json.NewDecoder(r.Body).Decode(&request) != nil || request.Tenant != tenant.SystemID || r.Header.Get("X-Agent-Signature") == "" {
					t.Error("invalid agent scope")
					w.WriteHeader(400)
					return
				}
				response := agentclient.ExecuteResponse{Status: "ok"}
				switch request.Action {
				case TenantInventoryAction:
					accounts := map[string]string{"user:" + tenant.SystemID + "_unmanaged": "login"}
					if created.Load() {
						accounts["user:"+username] = "locked"
					}
					data, _ := json.Marshal(map[string]any{"sections": map[string]any{
						"postgres": accounts, "suspension": map[string]string{"services": "active"},
					}})
					response.Output = string(data)
				case "postgres_create_user":
					var fields map[string]any
					if json.Unmarshal(request.Payload, &fields) != nil || fields["username"] != username || fields["recreate_only"] != true || fields["password"] != nil || created.Swap(true) {
						t.Errorf("invalid locked role creation request: %s", request.Payload)
					}
				default:
					t.Errorf("unexpected host write: %s", request.Action)
					w.WriteHeader(400)
					return
				}
				_ = json.NewEncoder(w).Encode(response)
			}))
			worker := NewWorker(store, agentclient.New(agent.URL, "test"), slog.Default(), nil)
			settings := map[string]string{"HOSTKIT_RECONCILE_RECREATE": tc.mode, "HOSTKIT_RECONCILE_RECREATE_DB_USERS": tc.toggle, "HOSTKIT_RECONCILE_RECREATE_MAX_MISSING": tc.limit}
			cfg, err := parseRecreationConfig(func(key string) string { return settings[key] })
			if err != nil {
				t.Fatal(err)
			}
			notices := alerting.New(time.Hour, nil)
			worker.ConfigureRecreation(cfg, notices)
			if _, err := EnqueueReconcile(ctx, store, tenant, actor.ID, "inventory"); err != nil {
				t.Fatal(err)
			}
			if err := worker.ProcessOnce(ctx); err != nil {
				t.Fatal(err)
			}
			items, err := store.Drift().Open(ctx, tenant.ID)
			if err != nil {
				t.Fatal(err)
			}
			var missing, foreign repository.Drift
			for _, item := range items {
				if item.Resource == "user:"+username {
					missing = item
				}
				if strings.HasSuffix(item.Resource, "_unmanaged") {
					foreign = item
				}
			}
			if missing.ID == 0 || foreign.ID == 0 {
				t.Fatalf("inventory drift: %+v", items)
			}
			if _, err := EnqueueManualRecreation(ctx, store, other.ID, actor.ID, missing.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("cross-tenant request: %v", err)
			}
			if _, err := EnqueueManualRecreation(ctx, store, tenant.ID, actor.ID, foreign.ID); !errors.Is(err, ErrRecreationUnavailable) {
				t.Fatalf("unmanaged request: %v", err)
			}
			if tc.manual {
				if _, err := EnqueueManualRecreation(ctx, store, tenant.ID, actor.ID, missing.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := EnqueueManualRecreation(ctx, store, tenant.ID, actor.ID, missing.ID); !errors.Is(err, ErrRecreationUnavailable) {
					t.Fatalf("duplicate request: %v", err)
				}
			}
			if tc.manual || tc.want == "recreated" {
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := worker.ProcessOnce(ctx); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("unexpected queued recreation: %v", err)
			}
			drift, err := store.Drift().ByID(ctx, tenant.ID, missing.ID)
			if err != nil || drift.RecreateStatus != tc.want || created.Load() != (tc.want == "recreated") {
				t.Fatalf("outcome: %+v; agent write=%v; error=%v", drift, created.Load(), err)
			}
			if tc.want == "circuit_open" {
				alerts := notices.Recent()
				if len(alerts) != 1 || alerts[0].Name != "ReconcilerRecreationCircuitOpen" {
					t.Fatalf("circuit alerts: %+v", alerts)
				}
			}
			if tc.want == "recreated" {
				if drift.ResolvedAt == nil || drift.ResolutionReason != "recreated" || !drift.CredentialsResetRequired {
					t.Fatalf("missing recreation confirmation: %+v", drift)
				}
				logs, err := store.AuditLogs().List(ctx, repository.AuditFilter{TenantID: &tenant.ID, Action: "reconcile.recreate", Limit: 10})
				if err != nil || len(logs) != 1 || logs[0].ActorRole != "reconciler" || logs[0].Result != "recreated" {
					t.Fatalf("audit: %+v, %v", logs, err)
				}
				if _, err := EnqueueReconcile(ctx, store, tenant, actor.ID, "confirm"); err != nil {
					t.Fatal(err)
				}
				if err := worker.ProcessOnce(ctx); err != nil {
					t.Fatal(err)
				}
				open, err := store.Drift().Open(ctx, tenant.ID)
				if err != nil || len(open) != 1 || open[0].ID != foreign.ID {
					t.Fatalf("locked credential generated drift: %+v %v", open, err)
				}
			}
		})
	}
}

func TestRecreationRateReservation(t *testing.T) {
	db := mustOpenDB(t)
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	ctx := t.Context()
	actor, err := store.Users().Create(ctx, repository.User{Username: "operator", Role: repository.RoleAdmin, Status: "active", PasswordHash: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, name := range []string{"tenant-one", "tenant-two"} {
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		for i, offset := range []time.Duration{0, time.Minute, time.Hour} {
			job, err := EnqueueReconcile(ctx, store, tenant, actor.ID, fmt.Sprintf("%s-%d", name, i))
			if err != nil {
				t.Fatal(err)
			}
			err = store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
				ok, err := store.Drift().ReserveRecreation(ctx, tenant.ID, job.ID, now.Add(offset), 1)
				if err != nil {
					return err
				}
				if ok != (i != 1) {
					return fmt.Errorf("unexpected rate decision at offset %v: %v", offset, ok)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestRecreationConfigRejectsInvalidSettings(t *testing.T) {
	for key, value := range map[string]string{
		"HOSTKIT_RECONCILE_RECREATE":             "enabled",
		"HOSTKIT_RECONCILE_RECREATE_MAIL":        "maybe",
		"HOSTKIT_RECONCILE_RECREATE_MAX_MISSING": "-1",
		"HOSTKIT_RECONCILE_RECREATE_PER_HOUR":    "0",
	} {
		_, err := parseRecreationConfig(func(name string) string {
			if key == name {
				return value
			}
			return ""
		})
		if err == nil {
			t.Errorf("accepted %s=%s", key, value)
		}
	}
}

func TestRecreationRequiresMissingManagedResourceAndDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, kind, resource, action, expected, actual, class string
		sections                                              map[string]map[string]string
		ready                                                 bool
	}{
		{"database", "mysql", "db:managed", "mysql_create_database", "present", "absent", "databases", nil, true},
		{"existing database", "mysql", "db:managed", "mysql_create_database", "present", "locked", "", nil, false},
		{"unmanaged database", "mysql", "db:unmanaged", "", "absent", "present", "", nil, false},
		{"grant", "mysql", "grant:managed:login@local", "mysql_grant", "present", "absent", "grants",
			map[string]map[string]string{"mysql": {"db:managed": "present", "user:login@local": "locked"}}, true},
		{"missing grant dependency", "postgres", "grant:managed:login", "postgres_grant", "CONNECT", "absent", "grants", nil, false},
		{"mail domain", "mail", "domain:example.test", "mailcow_add_domain", "active", "absent", "mail", nil, true},
		{"mailbox in foreign domain", "mail", "mailbox:box@example.test", "mailcow_add_mailbox", "active", "absent", "mail",
			map[string]map[string]string{"mail": {"domain:example.test": "ownership_unverified"}}, false},
		{"alias in owned domain", "mail", "alias:box@example.test", "mailcow_sync_aliases", "active", "absent", "mail",
			map[string]map[string]string{"mail": {"domain:example.test": "active"}}, true},
		{"route", "routes", "site-1-web:example.test", "update_domain_routing", "present", "absent", "routing",
			map[string]map[string]string{"containers": {"site-1-web": "running"}}, true},
		{"route for stopped site", "routes", "site-1-web:example.test", "update_domain_routing", "present", "absent", "routing", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := repository.Drift{Kind: tc.kind, Resource: tc.resource, Expected: tc.expected, Actual: tc.actual}
			key := driftKey{tc.kind, tc.resource}
			if got := recreationClass(d); got != tc.class {
				t.Fatalf("class %q, want %q", got, tc.class)
			}
			sections := tc.sections
			if sections == nil {
				sections = map[string]map[string]string{}
			}
			if sections[tc.kind] == nil {
				sections[tc.kind] = map[string]string{}
			}
			sections["suspension"] = map[string]string{"services": "active"}
			desired := inventoryTarget{Recreate: map[driftKey]recreateTarget{key: {action: tc.action, domain: "example.test"}}}
			actual := tenantInventory{Sections: sections}
			if ready := recreationReady(desired, actual, d, nil); ready != tc.ready {
				t.Fatalf("ready = %v", ready)
			}
			sections["suspension"]["services"] = "suspended"
			if recreationReady(desired, actual, d, nil) {
				t.Fatal("recreation allowed for suspended host")
			}
		})
	}
}

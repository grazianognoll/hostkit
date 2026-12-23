package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestInventoryMetricsUseBoundedStatusLabels(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "metrics.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrator.Apply(db, os.DirFS("../../migrations"), false); err != nil {
		t.Fatal(err)
	}
	store := sqlite.NewStore(db)
	active, err := store.Tenants().Create(t.Context(), repository.Tenant{ClientName: "active-metrics", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Tenants().Create(t.Context(), repository.Tenant{ClientName: "suspended-metrics", Status: "suspended"}); err != nil {
		t.Fatal(err)
	}
	site, err := store.Sites().Create(t.Context(), repository.Site{TenantID: active.ID, Name: "metrics-site", Runtime: "static"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Sites().ConfirmDeployment(t.Context(), active.ID, site.ID, "active"); err != nil {
		t.Fatal(err)
	}

	s := NewServer(store, Config{})
	s.ConfigureOperations(store.Operations(), alerting.New(time.Hour, nil))
	snapshot, err := s.collectCore(context.Background(), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	s.operations.core.Store(snapshot)

	w := httptest.NewRecorder()
	s.MetricsHandler("").ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := w.Body.String()
	for _, needle := range []string{
		`hostkit_tenants{status="active"} 1`,
		`hostkit_tenants{status="suspended"} 1`,
		`hostkit_sites{status="active"} 1`,
		`hostkit_sites{status="draft"} 0`,
	} {
		if !strings.Contains(body, needle) {
			t.Errorf("missing metric %s in\n%s", needle, body)
		}
	}
	if strings.Contains(body, "active-metrics") || strings.Contains(body, "metrics-site") {
		t.Fatal("inventory metrics leaked tenant or site names")
	}
}

func TestMetricsEnvPrefersHostkitAliases(t *testing.T) {
	env := map[string]string{
		"HOSTKIT_METRICS_ADDR":  "127.0.0.1:9191",
		"METRICS_ADDR":          "127.0.0.1:9090",
		"HOSTKIT_METRICS_TOKEN": "hostkit-token",
		"METRICS_TOKEN":         "legacy-token",
	}
	getenv := func(key string) string { return env[key] }
	if got := MetricsAddrFromEnv(getenv, "127.0.0.1:9090"); got != "127.0.0.1:9191" {
		t.Fatalf("addr %q", got)
	}
	if got := MetricsTokenFromEnv(getenv); got != "hostkit-token" {
		t.Fatalf("token %q", got)
	}
	delete(env, "HOSTKIT_METRICS_ADDR")
	delete(env, "HOSTKIT_METRICS_TOKEN")
	if got := MetricsAddrFromEnv(getenv, "127.0.0.1:1"); got != "127.0.0.1:9090" {
		t.Fatalf("legacy addr %q", got)
	}
	if got := MetricsTokenFromEnv(getenv); got != "legacy-token" {
		t.Fatalf("legacy token %q", got)
	}
}

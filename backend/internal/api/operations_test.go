package api

import (
	"encoding/json"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

func TestOperationsAuditAndAdminJobControls(t *testing.T) {
	db := mustOpenTestDB(t)
	store := sqlite.NewStore(db)
	seedAuthFixture(t, db)
	migration, err := os.ReadFile("../../migrations/0026_tenant_drift.sql")
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, db, string(migration))
	server := NewServer(store, Config{DisableAdminMFA: true, JobSecrets: jobTestKey(t)})
	server.ConfigureOperations(store.Operations(), alerting.New(time.Hour, nil))
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()
	admin := newTestClient(t)
	client := newTestClient(t)
	login := func(client *http.Client, user, password string) string {
		t.Helper()
		res := postJSON(t, client, ts.URL+"/api/auth/login", map[string]any{"username": user, "password": password})
		if res.StatusCode != http.StatusOK {
			t.Fatalf("login %s: %d", user, res.StatusCode)
		}
		var body struct {
			CSRF string `json:"csrf_token"`
		}
		decodeBody(t, res, &body)
		return body.CSRF
	}
	adminCSRF := login(admin, "admin", "secret-admin")
	clientCSRF := login(client, "client1", "secret-client1")
	do := func(client *http.Client, method, path, csrf, key, body string, want int) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("User-Agent", "hostkit-audit-test")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.StatusCode != want {
			t.Fatalf("%s %s: got %d want %d", method, path, res.StatusCode, want)
		}
		return res
	}
	do(client, http.MethodGet, "/api/admin/health", clientCSRF, "", "", http.StatusForbidden)
	do(admin, http.MethodGet, "/api/admin/health?dead_before=-1", adminCSRF, "", "", http.StatusBadRequest)
	body := `{"tenant_id":1,"action":"collect_resource_usage","input":{}}`
	create := func(key string) int64 {
		t.Helper()
		res := do(admin, http.MethodPost, "/api/admin/jobs", adminCSRF, key, body, http.StatusAccepted)
		var job repository.Job
		decodeBody(t, res, &job)
		return job.ID
	}
	id := create("logical-operation")
	if create("logical-operation") != id {
		t.Fatal("duplicate created a second job")
	}
	path := "/api/admin/jobs/" + strconv.FormatInt(id, 10)
	do(client, http.MethodPost, path+"/cancel", clientCSRF, "", "", http.StatusForbidden)
	do(admin, http.MethodPost, path+"/cancel", "incorrect-csrf", "", "", http.StatusForbidden)
	do(admin, http.MethodPost, path+"/cancel", adminCSRF, "", "", http.StatusNoContent)
	do(admin, http.MethodPost, path+"/retry", adminCSRF, "", "", http.StatusConflict)
	another := create("another-operation")
	running, err := store.Jobs().ClaimNextPending(t.Context())
	if err != nil || running.ID != another {
		t.Fatalf("claim %+v: %v", running, err)
	}
	if err := store.Jobs().Finish(repository.WithJobOwner(t.Context(), running), another, repository.JobDead, running.Payload, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := server.collectCore(t.Context(), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.queue) != 1 || snapshot.queue[0].Status != repository.JobDead || snapshot.queue[0].Action != "collect_resource_usage" {
		t.Fatalf("unexpected job counts %+v", snapshot.queue)
	}
	server.operations.core.Store(snapshot)
	health := do(admin, http.MethodGet, "/api/admin/health", adminCSRF, "", "", http.StatusOK)
	var summary struct {
		Dead []struct {
			ID        int64
			Retryable bool
		} `json:"dead_letters"`
	}
	decodeBody(t, health, &summary)
	if len(summary.Dead) != 1 || summary.Dead[0].ID != another || !summary.Dead[0].Retryable {
		t.Fatalf("unexpected dead letters %+v", summary.Dead)
	}
	do(admin, http.MethodPost, "/api/admin/jobs/"+strconv.FormatInt(another, 10)+"/retry", adminCSRF, "", "", http.StatusNoContent)
	do(admin, http.MethodPost, "/api/admin/jobs", adminCSRF, "bad key", body, http.StatusBadRequest)
	do(client, http.MethodPost, "/api/admin/tenants/1/reconcile", clientCSRF, "", "", http.StatusForbidden)
	reconciled := do(admin, http.MethodPost, "/api/admin/tenants/1/reconcile", adminCSRF, "inventory-call", "", http.StatusAccepted)
	requestID := reconciled.Header.Get("X-Request-ID")
	if requestID == "" {
		t.Fatal("missing request ID")
	}
	res := do(admin, http.MethodGet, "/api/admin/audit-logs?tenant_id=1&action=http.POST&limit=1", adminCSRF, "", "", http.StatusOK)
	var data struct {
		Logs []repository.AuditLog `json:"audit_logs"`
	}
	decodeBody(t, res, &data)
	if len(data.Logs) != 1 {
		t.Fatalf("filtered audit response: %+v", data)
	}
	entry := data.Logs[0]
	if entry.RequestID != requestID || entry.ActorRole != repository.RoleAdmin || entry.IP != "127.0.0.1" ||
		entry.UserAgent != "hostkit-audit-test" || entry.Result != "success" || entry.ActorID == 0 {
		t.Fatalf("request audit: %+v", entry)
	}
	res = do(admin, http.MethodGet, "/api/admin/audit-logs?action=http.POST&before_id="+strconv.FormatInt(entry.ID, 10), adminCSRF, "", "", http.StatusOK)
	decodeBody(t, res, &data)
	if len(data.Logs) == 0 || data.Logs[0].ID >= entry.ID {
		t.Fatalf("cursor did not exclude current row: %+v", data.Logs)
	}

	entries, err := store.AuditLogs().ListRecent(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		raw, _ := json.Marshal(entry)
		if strings.Contains(string(raw), "secret-admin") || strings.Contains(string(raw), adminCSRF) {
			t.Fatalf("secret appeared in audit: %s", raw)
		}
	}
	adminUser, err := store.Users().ByUsername(t.Context(), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.audit(t.Context(), &adminUser, "test.override", "test", "success", `{"keep":17,"apiToken":"private","nested":[{"PassWORD":"password-value","credential":{"anything":"private-key"}}]}`); err != nil {
		t.Fatal(err)
	}
	entries, err = store.AuditLogs().List(t.Context(), repository.AuditFilter{Action: "test.override", Limit: 1})
	if err != nil || len(entries) != 1 || !strings.Contains(entries[0].Metadata, `"keep":17`) || strings.Contains(entries[0].Metadata, "private") || strings.Contains(entries[0].Metadata, "password-value") {
		t.Fatalf("explicit audit redaction: %+v %v", entries, err)
	}
}

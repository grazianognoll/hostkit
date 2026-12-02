package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/cpanel/cpanelfixture"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestCPanelImportAdminFlow(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { testCPanelImportAdminFlow(t, false) })
	t.Run("PostgreSQL", func(t *testing.T) { testCPanelImportAdminFlow(t, true) })
}

func testCPanelImportAdminFlow(t *testing.T, pg bool) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_CPANEL_IMPORT_ROOT", root)
	ctx := t.Context()
	var db *sql.DB
	migrations := "../../migrations"
	if pg {
		dsn := os.Getenv("HOSTKIT_TEST_PG_DSN")
		if dsn == "" {
			t.Skip("requires a disposable PostgreSQL instance")
		}
		conn, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, conn, "CREATE SCHEMA hostkit_cpanel_test")
		t.Cleanup(func() {
			if _, err := conn.Exec("DROP SCHEMA hostkit_cpanel_test CASCADE"); err != nil {
				t.Error(err)
			}
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		})
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", "hostkit_cpanel_test")
		u.RawQuery = q.Encode()
		db, err = sql.Open("postgres", u.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		migrations = "../../migrations-pg"
	} else {
		db = mustOpenTestDB(t)
	}
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS(migrations), pg); err != nil {
		t.Fatal(err)
	}
	var store repository.Store = sqlite.NewStore(db)
	if pg {
		store = postgres.NewStore(db)
	}
	normal, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "normal", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	makeSession := func(role repository.Role, tenant *int64, token string) repository.User {
		t.Helper()
		user, err := store.Users().Create(ctx, repository.User{TenantID: tenant, Role: role, Username: token, PasswordHash: "unused", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.Sessions().Create(ctx, repository.Session{UserID: user.ID, TokenID: token, CSRFToken: "valid", ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	admin := makeSession(repository.RoleAdmin, nil, "special")
	makeSession(repository.RoleClient, &normal.ID, "customer")
	makeSession(repository.RoleAdmin, nil, "stale")
	if _, err := db.Exec("UPDATE sessions SET created_at=$1 WHERE token_id=$2", time.Now().Add(-11*time.Minute).UTC(), repository.TokenDigest("stale")); err != nil {
		t.Fatal(err)
	}

	var copies atomic.Int32
	var importedTenant atomic.Value
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("request decode: %v", err)
		}
		var input struct {
			Tenant string `json:"tenant_linux_user"`
			SiteID int64  `json:"site_id"`
		}
		_ = json.Unmarshal(body.Payload, &input)
		if body.Tenant == normal.SystemID || body.Tenant != input.Tenant || !strings.HasPrefix(body.Tenant, "t") || body.JobID == 0 {
			t.Errorf("incorrect tenant scope in action %s", body.Action)
		}
		switch body.Action {
		case "create_linux_user":
			importedTenant.Store(body.Tenant)
		case "cpanel_copy_web":
			if body.Tenant != importedTenant.Load() || input.SiteID < 1 {
				t.Errorf("invalid copy scope: %+v", input)
			}
			if copies.Add(1) == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		default:
			t.Errorf("unexpected agent action %q", body.Action)
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	client := agentclient.New(agent.URL, "cpanel-test")
	server := NewServer(store, Config{DisableAdminMFA: true, SessionTTL: time.Hour, AgentClient: client, WebAuthnOrigin: "https://panel.example.org"}).Handler()

	const base = "/api/admin/cpanel-imports"
	request := func(method, path, user, csrf, contentType string, body []byte, expected int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		req.Header.Set(csrfHeaderName, csrf)
		req.Header.Set("Origin", "https://panel.example.org")
		req.Header.Set("Access-Control-Request-Method", "POST")
		if user != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: user})
		}
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != expected {
			t.Fatalf("%s %s => %d, wanted %d: %s", method, path, rec.Code, expected, rec.Body.String())
		}
		return rec
	}
	mock := cpanelfixture.Build(t, "cpmove-example/", true, cpanelfixture.Example(t))
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for i, data := range [][]byte{mock[:17], mock[17:]} {
		part, err := form.CreateFormFile("archive", []string{"cpmove-example.tar.gz.aa", "cpmove-example.tar.gz.ab"}[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	ct := form.FormDataContentType()
	request("OPTIONS", base, "", "", "", nil, 204)
	request("POST", base, "customer", "valid", ct, body.Bytes(), 403)
	request("POST", base, "special", "", ct, body.Bytes(), 403)
	request("POST", base, "stale", "valid", ct, body.Bytes(), 403)
	request("GET", base, "", "", "", nil, 401)
	res := request("POST", base, "special", "valid", ct, body.Bytes(), 201)
	var item repository.CPanelImport
	if err := json.Unmarshal(res.Body.Bytes(), &item); err != nil || item.ID == "" {
		t.Fatalf("invalid import record: %v", err)
	}
	path := base + "/" + item.ID
	request("GET", path, "customer", "", "", nil, 403)
	request("POST", path+"/confirm", "special", "valid", "application/json", []byte(`{}`), 400)
	res = request("POST", path+"/confirm", "special", "valid", "application/json", []byte(`{"confirm_web_only":true}`), 202)
	if err := json.Unmarshal(res.Body.Bytes(), &item); err != nil || item.TenantID == nil || item.UserID == nil || item.JobID == nil {
		t.Fatalf("invalid queued import: %v", err)
	}
	request("POST", path+"/confirm", "special", "valid", "application/json", []byte(`{"confirm_web_only":true}`), 202)
	worker := jobs.NewWorker(store, client, slog.Default(), jobTestKey(t))
	if err := worker.ProcessCPanelImportOnce(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := store.CPanelImports().ByID(ctx, item.ID)
	if err != nil || state.Checkpoint != 2 {
		t.Fatalf("incorrect first attempt checkpoint: %+v, %v", state, err)
	}
	if _, err := db.Exec("UPDATE jobs SET next_run_at=CURRENT_TIMESTAMP WHERE id=$1", *item.JobID); err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessCPanelImportOnce(ctx); err != nil {
		t.Fatal(err)
	}
	finished, err := store.Jobs().ByID(ctx, *item.JobID)
	if err != nil || finished.Status != repository.JobSucceeded || finished.Attempts != 2 || finished.ActorID != admin.ID || copies.Load() != 3 {
		t.Fatalf("incorrect resumed execution: %+v, %v, calls %d", finished, err, copies.Load())
	}
	res = request("GET", path, "special", "", "", nil, 200)
	if !strings.Contains(res.Body.String(), `"checkpoint":4`) || !strings.Contains(res.Body.String(), `"job_status":"succeeded"`) {
		t.Fatalf("progress missing: %s", res.Body)
	}
	request("POST", path+"/cancel", "special", "valid", "application/json", nil, 409)
	res = request("POST", base, "special", "valid", ct, body.Bytes(), 201)
	var conflict repository.CPanelImport
	if err := json.Unmarshal(res.Body.Bytes(), &conflict); err != nil || !bytes.Contains(conflict.Plan, []byte("Hostname already managed")) {
		t.Fatalf("expected a domain conflict: %v", err)
	}
	request("POST", base+"/"+conflict.ID+"/confirm", "special", "valid", "application/json", []byte(`{"confirm_web_only":true}`), 409)
	request("POST", base+"/"+conflict.ID+"/cancel", "special", "valid", "application/json", nil, 204)
	if _, err := os.Stat(filepath.Join(root, conflict.ID)); !os.IsNotExist(err) {
		t.Fatal("canceled upload kept its raw archive")
	}
}

package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/postgres"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
)

func TestTargetCPanelDNSAndRollback(t *testing.T) {
	const zone = "example.org"
	t.Setenv("HOSTKIT_MAIL_SPF", "")
	t.Setenv("HOSTKIT_MAIL_MTA_STS_ID", "policy1")
	t.Setenv("HOSTKIT_MAIL_TLS_RPT_RUA", "reports@example.org")
	mail, err := expectedMailRecords(zone, "hostkit-mail.example.net", "dkim", "v=DKIM1; p=key")
	if err != nil {
		t.Fatal(err)
	}
	archive := cpanel.Zone{Name: zone, ManualRecords: []dnsprovider.Record{
		{Name: zone, Type: "A", Content: "192.0.2.1", TTL: 3600},
		{Name: zone, Type: "MX", Content: "old-mail.example.org", TTL: 3600},
		{Name: zone, Type: "TXT", Content: "v=spf1 a:old-mail.example.org -all", TTL: 3600},
		{Name: zone, Type: "TXT", Content: "google-site-verification=example", TTL: 3600},
		{Name: "_hostkit-challenge.example.org", Type: "TXT", Content: "forged", TTL: 3600},
		{Name: "elsewhere.test", Type: "TXT", Content: "foreign", TTL: 3600},
		{Name: "www.example.org", Type: "TXT", Content: "conflicts with alias", TTL: 3600},
	}}
	managed := dnsprovider.Record{ID: "old", Name: zone, Type: "A", Content: "192.0.2.1", TTL: 3600, Comment: "managed-by:hostkit"}
	unmanaged := dnsprovider.Record{ID: "oldmx", Name: zone, Type: "MX", Content: "old-mail.example.org", TTL: 3600}
	alias := dnsprovider.Record{ID: "www", Name: "www.example.org", Type: "CNAME", Content: zone, TTL: 300}
	current := []dnsprovider.Record{managed, unmanaged, alias}
	ips := map[netip.Addr]bool{netip.MustParseAddr("198.51.100.1"): true, netip.MustParseAddr("2001:db8::1"): true}
	target := targetCPanelDNS(archive, []string{zone, "www.example.org"}, ips, mail, current)
	if len(target) != len(mail)+4 {
		t.Fatalf("unexpected target: %+v", target)
	}
	for _, record := range append(mail, []dnsprovider.Record{
		{Name: zone, Type: "A", Content: "198.51.100.1"},
		{Name: zone, Type: "AAAA", Content: "2001:db8::1"},
		{Name: zone, Type: "TXT", Content: "google-site-verification=example"},
		alias,
	}...) {
		if !slices.ContainsFunc(target, func(want dnsprovider.Record) bool { return sameDNSValue(record, want) }) {
			t.Errorf("missing %+v", record)
		}
	}
	changes, conflicts := diffCPanelDNS(current, target)
	if len(conflicts) != 1 || conflicts[0].ID != unmanaged.ID || len(changes.Delete) != 1 || changes.Delete[0].ID != managed.ID {
		t.Fatalf("incorrect change or ownership detection: %+v %+v", changes, conflicts)
	}

	snapshot := cutoverSnapshot{Before: []dnsprovider.Record{managed}, After: []dnsprovider.Record{{Name: zone, Type: "A", Content: "198.51.100.1", TTL: 300}}}
	added := snapshot.After[0]
	added.ID, added.Comment = "new", "managed-by:hostkit"
	rollback, err := rollbackChanges([]dnsprovider.Record{added, unmanaged, alias}, snapshot)
	if err != nil || len(rollback.Delete) != 1 || !sameDNSRecord(rollback.Delete[0], added) || len(rollback.Create) != 1 || !sameDNSRecord(rollback.Create[0], managed) {
		t.Fatalf("rollback: %+v %v", rollback, err)
	}
	added.Comment = ""
	if _, err := rollbackChanges([]dnsprovider.Record{added}, snapshot); !errors.Is(err, errCutoverChanged) {
		t.Fatal("rollback can overwrite an unmanaged replacement")
	}
	added.Comment, added.TTL = "managed-by:hostkit", 999
	if _, err := rollbackChanges([]dnsprovider.Record{added}, snapshot); !errors.Is(err, errCutoverChanged) {
		t.Fatal("rollback overwrote an intervening edit")
	}
}

func openCutoverTestStore(t *testing.T, pg bool) (*sql.DB, repository.Store) {
	t.Helper()
	dir := "../../migrations"
	var db *sql.DB
	if pg {
		dsn := os.Getenv("HOSTKIT_TEST_PG_DSN")
		if dsn == "" {
			t.Skip("requires a disposable PostgreSQL instance")
		}
		adminDB, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Fatal(err)
		}
		execSQL(t, adminDB, "CREATE SCHEMA hostkit_cpanel_cutover_test")
		t.Cleanup(func() {
			if _, err := adminDB.Exec("DROP SCHEMA hostkit_cpanel_cutover_test CASCADE"); err != nil {
				t.Error(err)
			}
			_ = adminDB.Close()
		})
		databaseURL, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		query := databaseURL.Query()
		query.Set("search_path", "hostkit_cpanel_cutover_test")
		databaseURL.RawQuery = query.Encode()
		db, err = sql.Open("postgres", databaseURL.String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		dir = "../../migrations-pg"
	} else {
		db = mustOpenTestDB(t)
	}
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS(dir), pg); err != nil {
		t.Fatal(err)
	}
	if pg {
		return db, postgres.NewStore(db)
	}
	return db, sqlite.NewStore(db)
}

func TestCPanelSourcesRouteAndQueueIsolation(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { testCPanelSourceQueue(t, false) })
	t.Run("PostgreSQL", func(t *testing.T) { testCPanelSourceQueue(t, true) })
}

func testCPanelSourceQueue(t *testing.T, pg bool) {
	db, store := openCutoverTestStore(t, pg)
	ctx := t.Context()
	box, err := secretbox.ParseKey(strings.Repeat("02", 32))
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{JobSecrets: box, DisableAdminMFA: true, WebAuthnOrigin: "https://panel.example.org"}).Handler()
	tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: "customer", Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct {
		name   string
		role   repository.Role
		tenant *int64
	}{
		{"admin", repository.RoleAdmin, nil}, {"stale", repository.RoleAdmin, nil}, {"client", repository.RoleClient, &tenant.ID},
	} {
		user, err := store.Users().Create(ctx, repository.User{Username: entry.name, Role: entry.role, TenantID: entry.tenant, Status: "active", PasswordHash: "unused"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.Sessions().Create(ctx, repository.Session{UserID: user.ID, TokenID: entry.name, CSRFToken: "valid", ExpiresAt: time.Now().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
	}
	execSQL(t, db, "UPDATE sessions SET created_at='2020-01-01 00:00:00' WHERE token_id='"+repository.TokenDigest("stale")+"'")
	const prefix = "/api/admin/cpanel-sources"
	const token = "sensitive-token-for-test"
	pin := strings.Repeat("a", 64)
	source := func(id, kind, host, username string, port int) string {
		return fmt.Sprintf(`{"id":%q,"kind":%q,"host":%q,"username":%q,"token":%q,"tls_pin":%q,"port":%d}`, id, kind, host, username, token, pin, port)
	}
	request := func(method, path, session, csrf, body string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Origin", "https://panel.example.org")
		req.Header.Set(csrfHeaderName, csrf)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body)
		}
		if strings.Contains(rec.Body.String(), token) || strings.Contains(rec.Body.String(), pin) {
			t.Fatal("response leaks credentials")
		}
		return rec.Body.Bytes()
	}
	body := source("primary", "whm", "whm.example.org", "root", 2087)
	request("POST", prefix, "client", "valid", body, 403)
	request("POST", prefix, "admin", "wrong", body, 403)
	request("POST", prefix, "stale", "valid", body, 403)
	request("POST", prefix, "admin", "valid", source("bad", "whm", "whm.example.org", "root", 0), 400)
	request("POST", prefix, "admin", "valid", source("bad", "whm", "169.254.169.254", "root", 2087), 400)
	request("POST", prefix, "admin", "valid", body, 201)
	request("POST", prefix, "admin", "valid", source("other", "cpanel", "whm.example.org", "alice", 2083), 201)
	request("GET", prefix, "admin", "", "", 200)
	request("POST", prefix+"/primary/test", "stale", "valid", "{}", 403)
	request("POST", prefix+"/primary/pulls", "stale", "valid", `{"accounts":["alice"]}`, 403)
	request("POST", prefix+"/primary/pulls", "admin", "valid", `{"accounts":["alice;echo"]}`, 400)
	request("POST", prefix+"/other/pulls", "admin", "valid", `{"accounts":["bob"]}`, 400)
	request("POST", prefix+"/primary/pulls", "admin", "valid", `{"accounts":["alice","bob"]}`, 202)
	request("POST", prefix+"/other/pulls", "admin", "valid", `{"accounts":["alice"]}`, 202)

	first, err := store.Jobs().ClaimCPanelPull(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pull, err := store.CPanelSources().Pull(ctx, first.ID)
	if err != nil || pull.Account != "alice" || pull.SourceID != "primary" {
		t.Fatalf("first pull %+v %v", pull, err)
	}
	if _, err := store.Jobs().ClaimCPanelPull(ctx); err == nil {
		t.Fatal("a competing job was allowed on the same host")
	}
	pull.Phase, pull.Session = "polling", "test-session"
	if err := store.CPanelSources().Checkpoint(ctx, first, pull); err != nil {
		t.Fatal(err)
	}
	if err := store.Jobs().Finish(repository.WithJobOwner(ctx, first), first.ID, repository.JobDead, first.Payload, nil); err != nil {
		t.Fatal(err)
	}
	request("POST", fmt.Sprintf("%s/other/pulls/%d/resume", prefix, first.ID), "admin", "valid", "{}", 409)
	request("POST", fmt.Sprintf("%s/primary/pulls/%d/resume", prefix, first.ID), "admin", "valid", "{}", 204)
	replay, err := store.Jobs().ClaimCPanelPull(ctx)
	if err != nil || replay.ID != first.ID {
		t.Fatalf("resume claim: %+v %v", replay, err)
	}
	pull, err = store.CPanelSources().Pull(ctx, replay.ID)
	if err != nil || pull.Session != "test-session" || pull.Phase != "polling" {
		t.Fatalf("resume lost checkpoint: %+v %v", pull, err)
	}
	if err := store.CPanelSources().Checkpoint(ctx, first, pull); !errors.Is(err, repository.ErrJobChanged) {
		t.Fatal("stale worker could update checkpoint")
	}

	audits, err := store.AuditLogs().ListRecent(ctx, 100)
	if err != nil || len(audits) == 0 {
		t.Fatalf("read audits: %v", err)
	}
	raw, err := json.Marshal(audits)
	if err != nil || strings.Contains(string(raw), token) || strings.Contains(string(raw), pin) {
		t.Fatal("audit leaked credentials")
	}
}

func TestCPanelDNSPreviewRequiresImportTenantOwnership(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) { testCPanelDNSScope(t, false) })
	t.Run("PostgreSQL", func(t *testing.T) { testCPanelDNSScope(t, true) })
}

func testCPanelDNSScope(t *testing.T, pg bool) {
	db, store := openCutoverTestStore(t, pg)
	ctx := t.Context()
	newTenant := func(name string) (repository.Tenant, repository.Site) {
		t.Helper()
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: name, Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		site, err := store.Sites().Create(ctx, repository.Site{TenantID: tenant.ID, Name: "migration", Path: tenant.BasePath + "/migration"})
		if err != nil {
			t.Fatal(err)
		}
		return tenant, site
	}
	tenant, site := newTenant("owner")
	_, foreignSite := newTenant("foreign")
	user, err := store.Users().Create(ctx, repository.User{Username: "admin", Role: repository.RoleAdmin, Status: "active", PasswordHash: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	job, err := store.Jobs().Create(ctx, repository.Job{ActorID: user.ID, TenantID: &tenant.ID, Type: cpanel.WebJob, Payload: "{}", Status: repository.JobSucceeded})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(siteID int64, host string, verified bool) int64 {
		t.Helper()
		domain, err := store.Domains().Create(ctx, repository.Domain{SiteID: siteID, Hostname: host, Active: true})
		if err != nil {
			t.Fatal(err)
		}
		if verified {
			if _, err := db.Exec("UPDATE domains SET verified=TRUE,verification_status='verified' WHERE id=$1", domain.ID); err != nil {
				t.Fatal(err)
			}
		}
		return domain.ID
	}
	claim(foreignSite.ID, "foreign.example.org", true)
	claim(site.ID, "example.org", true)
	claim(site.ID, "www.example.org", true)
	pending := claim(site.ID, "shop.example.org", false)
	saved := repository.CPanelImport{ID: "import-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	plan := cpanel.Plan{Domains: []cpanel.Domain{{Name: "example.org"}, {Name: "www.example.org"}, {Name: "shop.example.org"}}, Zones: []cpanel.Zone{
		{Name: "example.org", ManualRecords: []dnsprovider.Record{{Name: "_verify.example.org", Type: "TXT", Content: "safe", TTL: 300}, {Name: "_verify.foreign.example.org", Type: "TXT", Content: "foreign", TTL: 300}}},
		{Name: "foreign.example.org"},
	}}
	saved.Plan, err = json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	repo := store.CPanelImports()
	if err := repo.Create(ctx, saved, &user.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Queue(ctx, saved.ID, tenant.ID, user.ID, job.ID, "{}", string(saved.Plan)); err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{})
	if err := server.ConfigureDomainDNS("1.1.1.1", "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	if _, err := server.PreviewCPanelDNS(ctx, saved.ID, "foreign.example.org"); err == nil {
		t.Fatal("verified hostname from a foreign tenant accepted")
	}
	if _, err := server.PreviewCPanelDNS(ctx, saved.ID, "example.org"); err == nil {
		t.Fatal("unverified imported web hostname accepted")
	}
	if _, err := db.Exec("UPDATE domains SET verified=TRUE,verification_status='verified' WHERE id=$1", pending); err != nil {
		t.Fatal(err)
	}
	preview, err := server.PreviewCPanelDNS(ctx, saved.ID, "example.org")
	if err != nil || preview.Provider != "manual" || len(preview.Target) != 4 || preview.Revision == "" {
		t.Fatalf("dry-run DNS preview: %+v %v", preview, err)
	}
	for _, record := range preview.Target {
		if strings.Contains(record.Name, "foreign.") {
			t.Fatalf("carried TXT into foreign hostname: %+v", record)
		}
	}
	snapshot := snapshotChanges(preview)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ReserveDNSCutover(ctx, saved.ID, preview.Zone, raw); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReserveDNSCutover(ctx, saved.ID, preview.Zone, raw); !errors.Is(err, repository.ErrJobChanged) {
		t.Fatal("an active rollback snapshot could be replaced")
	}
	status, stored, err := repo.DNSCutover(ctx, saved.ID, preview.Zone)
	if err != nil || status != "pending" || string(stored) != string(raw) {
		t.Fatalf("persisted rollback snapshot %s %v", status, err)
	}
	if err := repo.FinishDNSCutover(ctx, saved.ID, preview.Zone, "pending", "published"); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishDNSCutover(ctx, saved.ID, preview.Zone, "published", "rolled_back"); err != nil {
		t.Fatal(err)
	}

}

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func updateTestContact(t *testing.T, f keyFixture, id int64, address string) {
	t.Helper()
	if err := f.store.WithDatabaseTransaction(t.Context(), 0, func(ctx context.Context) error {
		return f.store.Notifications().SetContact(ctx, id, address)
	}); err != nil {
		t.Fatal(err)
	}
}

func configureTestNotifications(t *testing.T, f keyFixture, enabled bool) (*notify.Service, *secretbox.Box) {
	t.Helper()
	t.Setenv("HOSTKIT_SMTP_HOST", "")
	if enabled {
		t.Setenv("HOSTKIT_SMTP_HOST", "smtp.example.test")
		t.Setenv("HOSTKIT_SMTP_PORT", "587")
		t.Setenv("HOSTKIT_SMTP_USERNAME", "system")
		t.Setenv("HOSTKIT_SMTP_PASSWORD", "fixture")
		t.Setenv("HOSTKIT_SMTP_PASSWORD_FILE", "")
		t.Setenv("HOSTKIT_SMTP_FROM", "system@example.test")
		t.Setenv("HOSTKIT_PUBLIC_URL", "https://panel.example.test")
	}
	box, err := secretbox.ParseKey(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	service, err := notify.FromEnv(f.store, box)
	if err != nil {
		t.Fatal(err)
	}
	return service, box
}

func TestNotificationPreferencesAndDeliveryAccess(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", pg), func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			const panel = "/api/me/notifications/preferences"
			const v1 = "/api/v1/notifications/preferences"
			const admin = "/api/admin/notifications"
			expectKeyStatus(t, f.call(GET, panel, &f.session, "", "", ""), 200, "")
			expectKeyStatus(t, f.call(PATCH, panel, &f.session, "", `{"quota":false,"user_id":2}`, ""), 400, "")
			expectKeyStatus(t, f.call(PATCH, panel, &f.session, "", `{"password_reset":false}`, ""), 400, "")
			expectKeyStatus(t, f.call(PATCH, panel, &f.session, "", `{"quota":false}`, ""), 200, "")
			if got := f.call(GET, panel, &f.otherSession, "", "", "").Body.String(); !strings.Contains(got, `"quota":true`) {
				t.Fatalf("other user's preference changed: %s", got)
			}
			expectKeyStatus(t, f.call(GET, admin, &f.session, "", "", ""), 403, "")
			expectKeyStatus(t, f.call(GET, admin, &f.adminSession, "", "", ""), 200, "")
			expectKeyStatus(t, f.call(POST, admin, &f.adminSession, "", `{"recipient":"user@example.test\r\nBcc: evil@example.test"}`, ""), 400, "")
			expectKeyStatus(t, f.call(PUT, admin+"/contact", &f.session, "", `{"username":"keys-other","address":"x@example.test"}`, ""), 403, "")
			expectKeyStatus(t, f.call(PUT, admin+"/contact", &f.adminSession, "", `{"username":"keys-other","address":"x@example.test"}`, ""), 200, "")
			if addr, err := f.store.Notifications().Contact(t.Context(), f.other.ID); err != nil || addr != "x@example.test" {
				t.Fatalf("contact=%q err=%v", addr, err)
			}

			_, read := f.issue(t, f.user, f.session, []string{apikeys.Read}, 100, nil)
			_, write := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.NotificationsWrite}, 100, nil)
			expectKeyStatus(t, f.call(GET, v1, nil, read, "", ""), 200, "")
			expectKeyStatus(t, f.call(PATCH, v1, nil, read, `{"certificate":false}`, ""), 403, "scope_forbidden")
			expectKeyStatus(t, f.call(PATCH, v1, nil, write, `{"certificate":false,"user_id":2}`, ""), 400, "validation_failed")
			expectKeyStatus(t, f.call(PATCH, v1, nil, write, `{"certificate":false}`, ""), 200, "")
			if got := f.call(GET, v1, nil, read, "", "").Body.String(); !strings.Contains(got, `"quota":false`) || !strings.Contains(got, `"certificate":false`) {
				t.Fatalf("v1 response missing updated booleans: %s", got)
			}
			mcp := mcpRequest(f.handler, POST, write, "", mcpCall("update_notification_preferences", `{"quota":true}`))
			if mcp.Code != 200 || strings.Contains(mcp.Body.String(), `"isError":true`) {
				t.Fatalf("MCP preference update failed: %s", mcp.Body.String())
			}
			mcp = mcpRequest(f.handler, POST, read, "", mcpCall("get_notification_preferences", `{}`))
			if mcp.Code != 200 || !strings.Contains(mcp.Body.String(), `\"quota\":true`) {
				t.Fatalf("MCP preference read failed: %s", mcp.Body.String())
			}
			if got := f.call(GET, "/api/v1/openapi.json", nil, "", "", "").Body.String(); !strings.Contains(got, `"notification_preferences"`) {
				t.Fatal("notification resource missing from OpenAPI")
			}
		})
	}
}

func resetEmailToken(t *testing.T, db *sql.DB, box *secretbox.Box, id int64, template string) string {
	t.Helper()
	var key, params string
	if err := db.QueryRow(`SELECT event_key,params FROM notification_outbox WHERE user_id=$1 AND template=$2 ORDER BY created_at DESC LIMIT 1`, id, template).Scan(&key, &params); err != nil {
		t.Fatal(err)
	}
	var p notify.Params
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		t.Fatal(err)
	}
	raw, err := box.Open(p.Link, []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(string(raw))
	if err != nil || link.Host != "panel.example.test" || link.RawQuery != "" {
		t.Fatal("invalid reset link")
	}
	token := strings.TrimPrefix(link.Fragment, "token=")
	if len(token) != 43 || strings.Contains(params, token) {
		t.Fatal("reset link is missing or leaked")
	}
	var digest string
	if err := db.QueryRow(`SELECT token FROM password_reset_tokens WHERE user_id=$1`, id).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	if digest != repository.TokenDigest(token) {
		t.Fatal("reset token must be stored as a digest")
	}
	return token
}

func TestForgotPasswordIssuanceAndRedemption(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", pg), func(t *testing.T) {
			f := setupAPIKeyTest(t, pg)
			n, box := configureTestNotifications(t, f, true)
			s := NewServer(f.store, Config{Notifications: n})
			f.handler = s.Handler()
			updateTestContact(t, f, f.user.ID, "client@example.test")
			updateTestContact(t, f, f.admin.ID, "admin@example.test")

			const forgot = "/api/auth/forgot-password"
			first := f.call(POST, forgot, nil, "", `{"username":"keys-owner"}`, "")
			unknown := f.call(POST, forgot, nil, "", `{"username":"does-not-exist"}`, "")
			if first.Code != 202 || unknown.Code != first.Code || unknown.Body.String() != first.Body.String() {
				t.Fatalf("forgot password disclosed account existence: %d vs %d", first.Code, unknown.Code)
			}
			for range 10 {
				limited := f.call(POST, forgot, nil, "", `{"username":"keys-owner"}`, "")
				if limited.Code != first.Code || limited.Body.String() != first.Body.String() {
					t.Fatal("rate limit changed public response")
				}
			}
			if len(s.forgotRequests) != 5 {
				t.Fatalf("expected exactly 5 admissions, got %d", len(s.forgotRequests))
			}
			for _, user := range []repository.User{f.user, f.admin, f.user} {
				if err := s.issueForgotPassword(t.Context(), user.Username); err != nil {
					t.Fatal(err)
				}
			}
			token := resetEmailToken(t, f.db, box, f.user.ID, notify.PasswordReset)
			adminToken := resetEmailToken(t, f.db, box, f.admin.ID, notify.PasswordReset)
			if _, err := f.db.Exec(`UPDATE password_reset_tokens SET expires_at=$1 WHERE user_id=$2`, time.Now().UTC().Add(-time.Hour), f.admin.ID); err != nil {
				t.Fatal(err)
			}
			reset := func(token string) *http.Response {
				out := f.call(POST, "/api/auth/reset-password", nil, "", fmt.Sprintf(`{"token":%q,"new_password":"new-fixture-password"}`, token), "")
				return out.Result()
			}
			for _, tc := range []struct {
				token  string
				status int
			}{{token, 200}, {token, 401}, {adminToken, 401}} {
				out := reset(tc.token)
				out.Body.Close()
				if out.StatusCode != tc.status {
					t.Fatalf("reset: expected %d got %d", tc.status, out.StatusCode)
				}
			}
			if _, err := f.store.Sessions().ByTokenID(t.Context(), f.session.TokenID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("old session still active: %v", err)
			}

			// A valid administrator reset still leads to an MFA enrollment-only session.
			if _, err := f.db.Exec(`UPDATE password_reset_tokens SET expires_at=$1 WHERE user_id=$2`, time.Now().UTC().Add(time.Minute), f.admin.ID); err != nil {
				t.Fatal(err)
			}
			out := reset(adminToken)
			out.Body.Close()
			if out.StatusCode != 200 {
				t.Fatalf("admin reset status: %d", out.StatusCode)
			}
			login := f.call(POST, "/api/auth/login", nil, "", `{"username":"keys-admin","password":"new-fixture-password"}`, "")
			if login.Code != 403 || !strings.Contains(login.Body.String(), "mfa_enrollment_required") {
				t.Fatalf("admin MFA bypassed: %d %s", login.Code, login.Body.String())
			}
		})
	}
}

func TestNotificationWelcomeSetupAndDisabled(t *testing.T) {
	for _, pg := range []bool{false, true} {
		t.Run(fmt.Sprintf("postgres=%t", pg), func(t *testing.T) {
			testNotificationWelcomeSetup(t, setupAPIKeyTest(t, pg))
		})
	}
}

func testNotificationWelcomeSetup(t *testing.T, f keyFixture) {
	t.Helper()
	n, box := configureTestNotifications(t, f, true)
	s := NewServer(f.store, Config{Notifications: n, DisableAdminMFA: true})
	f.handler = s.Handler()
	out := f.call(POST, "/api/admin/tenants", &f.adminSession, "", `{"client_name":"welcome-customer","notification_email":"invite@example.test"}`, "")
	if out.Code != 202 {
		t.Fatalf("tenant create: %d %s", out.Code, out.Body.String())
	}
	user, err := f.store.Users().ByUsername(t.Context(), "welcome-customer")
	if err != nil {
		t.Fatal(err)
	}
	_ = resetEmailToken(t, f.db, box, user.ID, notify.Welcome)

	repo := f.store.Notifications()
	now := time.Now().Unix()
	lease, err := repo.Claim(t.Context(), now, now+90, "welcome-lease")
	if err != nil || lease.UserID == nil || *lease.UserID != user.ID || lease.Template != notify.Welcome {
		t.Fatalf("welcome lease: template=%s err=%v", lease.Template, err)
	}
	if err := repo.BeginSubmission(t.Context(), lease, now); err != nil {
		t.Fatal(err)
	}
	if err := repo.Finish(t.Context(), lease, "sent", "", now); err != nil {
		t.Fatal(err)
	}

	disabled, _ := configureTestNotifications(t, f, false)
	if err := disabled.EnqueueTenant(t.Context(), "status-change", notify.Suspended, *user.TenantID, notify.Params{}); err != nil {
		t.Fatal(err)
	}
	items, err := f.store.Notifications().Recent(t.Context())
	if err != nil || len(items) != 2 {
		t.Fatalf("deliveries=%+v err=%v", items, err)
	}
	for _, item := range items {
		if item.Template == notify.Suspended && (item.Status != "skipped" || item.Error != "SMTP disabled") {
			t.Fatal(item)
		}
	}
}

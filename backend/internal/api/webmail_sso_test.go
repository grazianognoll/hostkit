package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestWebmailSSOLaunchRedeemAndTenantIsolation(t *testing.T) {
	secret := strings.Repeat("s", 32)
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "webmail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", secret)
	f := setupAPIKeyTest(t, false)
	v1TestFeatures(t, f, *f.user.TenantID)
	owned := seedOwnedMailbox(t, f, *f.user.TenantID, "owned.example.test", "hello")
	foreign := seedOwnedMailbox(t, f, *f.other.TenantID, "foreign.example.test", "other")
	_, mailKey := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.MailWrite}, 300, nil)
	_, readKey := f.issue(t, f.user, f.session, []string{apikeys.Read}, 300, nil)

	denied := v1TestCall(f, POST, "/mailboxes/"+itoa(owned)+"/webmail", readKey, "", "")
	expectKeyStatus(t, denied, 403, "scope_forbidden")
	foreignLaunch := v1TestCall(f, POST, "/mailboxes/"+itoa(foreign)+"/webmail", mailKey, "", "")
	expectKeyStatus(t, foreignLaunch, 404, "not_found")

	launch := f.call(POST, "/api/me/mailcow/webmail", &f.session, "", `{"mailbox_id":`+itoa(owned)+`}`, "")
	if launch.Code != 200 {
		t.Fatalf("launch: %d %s", launch.Code, launch.Body)
	}
	var payload webmailLaunchResponse
	if err := json.Unmarshal(launch.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.SSO || payload.Method != http.MethodPost || payload.Token == "" ||
		payload.Action != "https://webmail.example.test/hostkit-sso.php" ||
		payload.Mailbox != "hello@owned.example.test" || strings.Contains(launch.Body.String(), "password") {
		t.Fatalf("unexpected launch payload: %s", launch.Body)
	}

	redeem := redeemWebmailSSO(f, secret, payload.Token)
	if redeem.Code != 200 || !strings.Contains(redeem.Body.String(), `"mailbox":"hello@owned.example.test"`) ||
		strings.Contains(redeem.Body.String(), payload.Token) {
		t.Fatalf("redeem: %d %s", redeem.Code, redeem.Body)
	}
	replay := redeemWebmailSSO(f, secret, payload.Token)
	if replay.Code != 401 {
		t.Fatalf("replay accepted: %d %s", replay.Code, replay.Body)
	}
	badAuth := redeemWebmailSSO(f, strings.Repeat("x", 32), payload.Token)
	if badAuth.Code != 401 {
		t.Fatalf("wrong secret accepted: %d %s", badAuth.Code, badAuth.Body)
	}

	v1 := v1TestCall(f, POST, "/mailboxes/"+itoa(owned)+"/webmail", mailKey, "", "webmail-launch-1")
	if v1.Code != 200 || !strings.Contains(v1.Body.String(), `"sso":true`) || !strings.Contains(v1.Body.String(), `"token":`) {
		t.Fatalf("v1 launch: %d %s", v1.Code, v1.Body)
	}
	replayV1 := v1TestCall(f, POST, "/mailboxes/"+itoa(owned)+"/webmail", mailKey, "", "webmail-launch-1")
	if replayV1.Code != 200 || strings.Contains(replayV1.Body.String(), `"token":`) || !strings.Contains(replayV1.Body.String(), `"secret_redacted":true`) {
		t.Fatalf("v1 replay leaked token: %d %s", replayV1.Code, replayV1.Body)
	}
}

func TestWebmailSSORejectsInactiveMailboxAndFallsBackWithoutSecret(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "webmail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", strings.Repeat("s", 32))
	f := setupAPIKeyTest(t, false)
	v1TestFeatures(t, f, *f.user.TenantID)
	id := seedOwnedMailbox(t, f, *f.user.TenantID, "owned.example.test", "hello")
	box, err := f.store.MailcowMailboxes().ByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	box.Active = false
	if _, err := f.store.MailcowMailboxes().Update(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	inactive := f.call(POST, "/api/me/mailcow/webmail", &f.session, "", `{"mailbox_id":`+itoa(id)+`}`, "")
	if inactive.Code != 409 {
		t.Fatalf("inactive mailbox: %d %s", inactive.Code, inactive.Body)
	}

	box.Active = true
	if _, err := f.store.MailcowMailboxes().Update(t.Context(), box); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", "")
	fallback := f.call(POST, "/api/me/mailcow/webmail", &f.session, "", `{"mailbox_id":`+itoa(id)+`}`, "")
	if fallback.Code != 200 || !strings.Contains(fallback.Body.String(), `"sso":false`) ||
		!strings.Contains(fallback.Body.String(), `_user=hello%40owned.example.test`) ||
		strings.Contains(fallback.Body.String(), `"token"`) {
		t.Fatalf("fallback: %d %s", fallback.Code, fallback.Body)
	}
}

func TestMailcowWebmailLaunchUsesSOGoFallback(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_BACKEND", "mailcow")
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "")
	f := setupAPIKeyTest(t, false)
	v1TestFeatures(t, f, *f.user.TenantID)
	id := seedOwnedMailbox(t, f, *f.user.TenantID, "owned.example.test", "hello")
	launch := f.call(POST, "/api/me/mailcow/webmail", &f.session, "", `{"mailbox_id":`+itoa(id)+`}`, "")
	if launch.Code != 200 || !strings.Contains(launch.Body.String(), `"sso":false`) ||
		!strings.Contains(launch.Body.String(), `https://mail.example.test/SOGo`) ||
		!strings.Contains(launch.Body.String(), "Mailcow does not provide a mailbox SSO API") {
		t.Fatalf("mailcow fallback: %d %s", launch.Code, launch.Body)
	}
}

func TestWebmailSSOTokenExpiry(t *testing.T) {
	secret := strings.Repeat("s", 32)
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "webmail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", secret)
	f := setupAPIKeyTest(t, false)
	v1TestFeatures(t, f, *f.user.TenantID)
	id := seedOwnedMailbox(t, f, *f.user.TenantID, "owned.example.test", "hello")
	token, err := newWebmailSSOToken()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WebmailSSO().Create(t.Context(), repositoryTokenDigest(token), repository.WebmailSSOToken{
		TenantID: *f.user.TenantID, MailboxID: id, UserID: f.user.ID, ExpiresAt: time.Now().Add(-time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	expired := redeemWebmailSSO(f, secret, token)
	if expired.Code != 401 {
		t.Fatalf("expired token: %d %s", expired.Code, expired.Body)
	}
}

func seedOwnedMailbox(t *testing.T, f keyFixture, tenantID int64, hostname, local string) int64 {
	t.Helper()
	site, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: tenantID, Name: hostname, Runtime: "static"})
	if err != nil {
		t.Fatal(err)
	}
	claim, err := f.store.Domains().Create(t.Context(), repository.Domain{SiteID: site.ID, Hostname: hostname, Active: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Domains().SetVerified(t.Context(), claim.ID, true); err != nil {
		t.Fatal(err)
	}
	domain, err := f.store.MailcowDomains().Create(t.Context(), repository.MailcowDomain{
		TenantID: tenantID, DomainName: hostname, MailcowActive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	box, err := f.store.MailcowMailboxes().Create(t.Context(), repository.MailcowMailbox{
		TenantID: tenantID, MailcowDomainID: domain.ID, LocalPart: local, Active: true, QuotaMB: 256,
	})
	if err != nil {
		t.Fatal(err)
	}
	return box.ID
}

func redeemWebmailSSO(f keyFixture, secret, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(POST, "/api/internal/webmail/sso/redeem", strings.NewReader(`{"token":"`+token+`"}`))
	req.Header.Set("X-HostKit-Webmail-SSO", secret)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, req)
	return out
}

func itoa(id int64) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(
		jsonNumber(id), "\n", ""), " ", ""))
}

func jsonNumber(id int64) string {
	raw, _ := json.Marshal(id)
	return string(raw)
}

func repositoryTokenDigest(token string) string {
	return repository.TokenDigest(token)
}

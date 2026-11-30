package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

const testLegacyClientHash = "sha256$iter=5$MDEyMzQ1Njc4OWFiY2RlZg$A9xGdShFW1dM06rVTFIT9lcbRx0Dqoqn1T1Eu/zRluU"

func TestLoginUpgradesLegacyPassword(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	ts := httptest.NewServer(NewServer(store, Config{}).Handler())
	t.Cleanup(ts.Close)
	client := newTestClient(t)
	execSQL(t, db, "UPDATE users SET password_hash = ? WHERE username = 'client1'", testLegacyClientHash)

	login := func(password string, status int) {
		t.Helper()
		response := postJSON(t, client, ts.URL+"/api/auth/login", map[string]string{
			"username": "client1", "password": password,
		})
		if response.StatusCode != status {
			t.Fatalf("login status = %d, want %d", response.StatusCode, status)
		}
	}

	login("wrong", http.StatusUnauthorized)
	user, err := store.Users().ByUsername(t.Context(), "client1")
	if err != nil || user.PasswordHash != testLegacyClientHash {
		t.Fatalf("failed login changed stored hash or lookup failed: %v", err)
	}
	login("secret-client1", http.StatusOK)
	user, err = store.Users().ByUsername(t.Context(), "client1")
	if err != nil {
		t.Fatal(err)
	}
	if ok, rehash := auth.VerifyPassword(user.PasswordHash, "secret-client1"); !ok || rehash {
		t.Fatalf("persisted password verification = %t, %t", ok, rehash)
	}
	updated, err := store.Users().UpdatePasswordHash(t.Context(), user.ID, testLegacyClientHash, "stale write")
	if err != nil || updated {
		t.Fatalf("stale password update = %t, %v", updated, err)
	}
}

func TestAdminMFAEnrollmentSession(t *testing.T) {
	t.Setenv("AUTH_REQUIRE_ADMIN_MFA", "")
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	ts := httptest.NewServer(NewServer(sqlite.NewStore(db), Config{}).Handler())
	t.Cleanup(ts.Close)

	client, stale := newTestClient(t), newTestClient(t)
	login := func(c *http.Client, code string, expected int) map[string]any {
		t.Helper()
		resp := postJSON(t, c, ts.URL+"/api/auth/login", map[string]string{
			"username": "admin", "password": "secret-admin", "totp_code": code,
		})
		var body map[string]any
		decodeBody(t, resp, &body)
		if resp.StatusCode != expected {
			t.Fatalf("login status = %d, want %d: %v", resp.StatusCode, expected, body)
		}
		return body
	}
	enrollment := login(client, "", http.StatusForbidden)
	if enrollment["code"] != "mfa_enrollment_required" || enrollment["user"] != nil {
		t.Fatalf("unexpected enrollment response: %v", enrollment)
	}
	staleEnrollment := login(stale, "", http.StatusForbidden)
	csrf := enrollment["csrf_token"].(string)
	staleCSRF := staleEnrollment["csrf_token"].(string)
	for _, path := range []string{"/api/admin/ping", "/api/admin/dashboard", "/api/me", "/api/auth/mfa/recovery-codes"} {
		if resp := get(t, client, ts.URL+path); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("enrollment session accessed %s: %d", path, resp.StatusCode)
		}
	}

	post := func(c *http.Client, path, token string, payload any, want int) *http.Response {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", token)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode != want {
			t.Fatalf("%s status = %d, want %d", path, resp.StatusCode, want)
		}
		return resp
	}

	const enrollPath = "/api/auth/mfa/totp/enroll"
	const verifyPath = "/api/auth/mfa/totp/verify"
	post(client, enrollPath, "", nil, http.StatusForbidden)
	post(client, "/api/admin/impersonation/start", csrf, nil, http.StatusForbidden)
	post(client, "/api/auth/mfa/passkey/register/begin", csrf, nil, http.StatusForbidden)

	enroll := func(c *http.Client, token string) map[string]any {
		t.Helper()
		var factor map[string]any
		decodeBody(t, post(c, enrollPath, token, nil, http.StatusOK), &factor)
		return factor
	}
	factor := enroll(client, csrf)
	staleFactor := enroll(stale, staleCSRF)
	post(client, verifyPath, csrf, map[string]any{"factor_id": factor["factor_id"], "code": "forged"}, http.StatusUnauthorized)
	post(client, verifyPath, csrf, map[string]any{
		"factor_id": factor["factor_id"], "code": testTOTP(t, factor["secret"].(string)),
	}, http.StatusOK)
	if resp := get(t, stale, ts.URL+"/api/admin/ping"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("old enrollment session gained admin access: %d", resp.StatusCode)
	}
	post(stale, verifyPath, staleCSRF, map[string]any{
		"factor_id": staleFactor["factor_id"], "code": testTOTP(t, staleFactor["secret"].(string)),
	}, http.StatusConflict)
	if body := login(client, "", http.StatusUnauthorized); body["mfa_required"] != true {
		t.Fatalf("expected MFA challenge: %v", body)
	}
	login(client, testTOTP(t, factor["secret"].(string)), http.StatusOK)
	if resp := get(t, client, ts.URL+"/api/admin/ping"); resp.StatusCode != http.StatusOK {
		t.Fatalf("MFA-authenticated admin access = %d", resp.StatusCode)
	}

	// Legacy recovery hashes remain usable for their single successful verification.
	execSQL(t, db, "INSERT INTO recovery_codes (user_id, code_hash) VALUES (3, ?)", testLegacyClientHash)
	for _, want := range []int{http.StatusOK, http.StatusUnauthorized} {
		resp := postJSON(t, newTestClient(t), ts.URL+"/api/auth/login", map[string]string{
			"username": "admin", "password": "secret-admin", "recovery_code": "secret-client1",
		})
		if resp.StatusCode != want {
			t.Fatalf("recovery code login = %d, want %d", resp.StatusCode, want)
		}
	}
}

func TestAdminMFASwitchAndClientLogin(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	t.Setenv("AUTH_REQUIRE_ADMIN_MFA", "false")
	disabled := NewServer(store, Config{}).Handler()
	t.Setenv("AUTH_REQUIRE_ADMIN_MFA", "off")
	enabled := NewServer(store, Config{}).Handler()

	login := func(handler http.Handler, username, password string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewBufferString(
			fmt.Sprintf(`{"username":%q,"password":%q}`, username, password),
		)))
		return w
	}
	admin := login(disabled, "admin", "secret-admin")
	if admin.Code != http.StatusOK {
		t.Fatalf("admin login with MFA disabled = %d", admin.Code)
	}
	if w := login(enabled, "admin", "secret-admin"); w.Code != http.StatusForbidden {
		t.Fatalf("unexpected admin login status with unrecognized flag value: %d", w.Code)
	}
	for _, test := range []struct {
		handler http.Handler
		login   *httptest.ResponseRecorder
		path    string
		status  int
	}{
		{disabled, admin, "/api/admin/ping", http.StatusOK},
		{enabled, admin, "/api/admin/ping", http.StatusUnauthorized},
		{enabled, login(enabled, "client1", "secret-client1"), "/api/me", http.StatusOK},
	} {
		cookies := test.login.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("login status %d, expected session cookie", test.login.Code)
		}
		r := httptest.NewRequest(http.MethodGet, test.path, nil)
		r.AddCookie(cookies[0])
		w := httptest.NewRecorder()
		test.handler.ServeHTTP(w, r)
		if w.Code != test.status {
			t.Fatalf("%s status = %d, want %d", test.path, w.Code, test.status)
		}
	}
}

func testTOTP(t *testing.T, secret string) string {
	t.Helper()
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(time.Now().Unix()/30))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(counter[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[offset:])&0x7fffffff)%1000000)
}

func TestAuthBrowserOrigin(t *testing.T) {
	const origin = "https://panel.example.test"
	handler := NewServer(sqlite.NewStore(mustOpenTestDB(t)), Config{WebAuthnOrigin: origin}).Handler()
	for _, path := range []string{
		"/api/auth/login", "/api/auth/login/passkey/finish", "/api/auth/logout",
		"/api/auth/mfa/totp/enroll", "/api/auth/mfa/totp/verify",
	} {
		for _, from := range []string{origin, origin + ".invalid"} {
			req := httptest.NewRequest(http.MethodOptions, path, nil)
			req.Header.Set("Origin", from)
			req.Header.Set("Access-Control-Request-Method", http.MethodPost)
			req.Header.Set("Access-Control-Request-Headers", "content-type,x-csrf-token")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			allowed := w.Header().Get("Access-Control-Allow-Origin")
			if from != origin {
				if allowed != "" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
					t.Fatalf("%s allowed untrusted origin %q", path, from)
				}
				continue
			}
			if w.Code != http.StatusNoContent || allowed != origin ||
				w.Header().Get("Access-Control-Allow-Credentials") != "true" ||
				w.Header().Get("Access-Control-Allow-Headers") != "Content-Type, X-CSRF-Token" {
				t.Fatalf("%s preflight = %d, %v", path, w.Code, w.Header())
			}
		}
	}
}

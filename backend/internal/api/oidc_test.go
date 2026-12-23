package api

import (
	"crypto/rand"
	"crypto/rsa"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/oidc"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite/migrator"
	"github.com/golang-jwt/jwt/v5"
)

func TestOIDCDisabledStatusAndLocalLoginRemainAvailable(t *testing.T) {
	db := mustOpenMigratedDB(t)
	server := NewServer(sqlite.NewStore(db), Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	resp, err := http.Get(ts.URL + "/api/auth/oidc/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil || payload["enabled"] != false {
		t.Fatalf("status=%v err=%v", payload, err)
	}
	start, err := http.Get(ts.URL + "/api/auth/oidc/start")
	if err != nil {
		t.Fatal(err)
	}
	start.Body.Close()
	if start.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled start status=%d", start.StatusCode)
	}
}

func TestOIDCLoginBridgeAndErrorPaths(t *testing.T) {
	db := mustOpenMigratedDB(t)
	store := sqlite.NewStore(db)
	hash, err := auth.HashPassword("secret-client1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Users().Create(t.Context(), repository.User{Username: "client1@example.test", Role: repository.RoleClient, PasswordHash: hash, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	idp := newAPITestIDP(t)
	client, err := oidc.New(oidc.Config{
		Enabled: true, Issuer: idp.URL, ClientID: "hostkit", ClientSecret: "secret",
		RedirectURL: "http://panel.example/api/auth/oidc/callback", Audience: "hostkit",
		FrontendURL: "http://panel.example", Scopes: []string{"openid", "email", "roles"},
		AdminGroups: []string{"hostkit-admin"},
	}, idp.Client())
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, OIDC: client, WebAuthnOrigin: "http://panel.example"})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	status, err := http.Get(ts.URL + "/api/auth/oidc/status")
	if err != nil {
		t.Fatal(err)
	}
	var enabled map[string]any
	_ = json.NewDecoder(status.Body).Decode(&enabled)
	status.Body.Close()
	if enabled["enabled"] != true {
		t.Fatalf("status=%v", enabled)
	}

	jarClient := newTestClient(t)
	jarClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	startOIDC := func() url.Values {
		t.Helper()
		start, err := jarClient.Get(ts.URL + "/api/auth/oidc/start?next=/billing")
		if err != nil {
			t.Fatal(err)
		}
		start.Body.Close()
		if start.StatusCode != http.StatusFound {
			t.Fatalf("start status=%d", start.StatusCode)
		}
		var bound bool
		for _, cookie := range start.Cookies() {
			if cookie.Name == "hostkit_oidc_state" && cookie.HttpOnly && cookie.Value != "" {
				bound = true
			}
		}
		if !bound {
			t.Fatal("missing OIDC state cookie")
		}
		authURL, err := url.Parse(start.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := authURL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || q.Get("nonce") == "" {
			t.Fatalf("authorize query=%v", q)
		}
		idp.nonce = q.Get("nonce")
		idp.challenge = q.Get("code_challenge")
		return q
	}

	_ = startOIDC()
	bad, err := jarClient.Get(ts.URL + "/api/auth/oidc/callback?code=ok&state=wrong")
	if err != nil {
		t.Fatal(err)
	}
	bad.Body.Close()
	if !strings.Contains(bad.Header.Get("Location"), "sso_error=invalid_state") {
		t.Fatalf("state error redirect=%s", bad.Header.Get("Location"))
	}

	q := startOIDC()
	idp.nonceOverride = "replayed"
	replay, err := jarClient.Get(ts.URL + "/api/auth/oidc/callback?code=ok&state=" + url.QueryEscape(q.Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	replay.Body.Close()
	if !strings.Contains(replay.Header.Get("Location"), "sso_error=invalid_token") {
		t.Fatalf("nonce error redirect=%s", replay.Header.Get("Location"))
	}

	q = startOIDC()
	idp.nonceOverride = ""
	okResp, err := jarClient.Get(ts.URL + "/api/auth/oidc/callback?code=ok&state=" + url.QueryEscape(q.Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	okResp.Body.Close()
	location := okResp.Header.Get("Location")
	if okResp.StatusCode != http.StatusFound || !strings.Contains(location, "sso=1") || strings.Contains(location, "csrf=") {
		t.Fatalf("success redirect=%s status=%d", location, okResp.StatusCode)
	}
	var sessionCookie *http.Cookie
	for _, cookie := range okResp.Cookies() {
		if cookie.Name == "hostkit_session" {
			sessionCookie = cookie
		}
	}
	if sessionCookie == nil {
		t.Fatal("missing session cookie")
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/me", nil)
	req.AddCookie(sessionCookie)
	me, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer me.Body.Close()
	if me.StatusCode != http.StatusOK {
		t.Fatalf("me status=%d", me.StatusCode)
	}

	local, err := http.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"username":"client1@example.test","password":"secret-client1"}`))
	if err != nil {
		t.Fatal(err)
	}
	local.Body.Close()
	if local.StatusCode != http.StatusOK {
		t.Fatalf("local login status=%d", local.StatusCode)
	}
}

func mustOpenMigratedDB(t *testing.T) *sql.DB {
	t.Helper()
	db := mustOpenTestDB(t)
	db.SetMaxOpenConns(1)
	if err := migrator.Apply(db, os.DirFS(filepath.Join("..", "..", "migrations")), false); err != nil {
		t.Fatal(err)
	}
	return db
}

type apiTestIDP struct {
	*httptest.Server
	key              *rsa.PrivateKey
	nonce, challenge string
	nonceOverride    string
}

func newAPITestIDP(t *testing.T) *apiTestIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &apiTestIDP{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize",
			"token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/jwks",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "test", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "ok" || oidc.ChallengeS256(r.Form.Get("code_verifier")) != p.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		nonce := p.nonce
		if p.nonceOverride != "" {
			nonce = p.nonceOverride
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": p.URL, "sub": "user-1", "aud": "hostkit", "exp": time.Now().Add(5 * time.Minute).Unix(),
			"iat": time.Now().Unix(), "nonce": nonce, "email": "client1@example.test",
			"email_verified": true, "preferred_username": "client1", "roles": []string{"client"},
		})
		token.Header["kid"] = "test"
		signed, err := token.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": signed, "access_token": "access", "token_type": "Bearer"})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

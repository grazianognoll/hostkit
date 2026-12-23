package oidc

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestPKCEChallengeS256(t *testing.T) {
	verifier, challenge, err := NewPKCE()
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier) < 43 || ChallengeS256(verifier) != challenge {
		t.Fatalf("verifier=%q challenge=%q", verifier, challenge)
	}
	if ChallengeS256("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk") != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Fatal("RFC 7636 appendix B mismatch")
	}
}

func TestConfigDisabledByDefault(t *testing.T) {
	cfg, err := ConfigFromEnv(func(string) string { return "" })
	if err != nil || cfg.Enabled {
		t.Fatalf("cfg=%+v err=%v", cfg, err)
	}
}

func TestConfigRejectsUnsafeFrontendURL(t *testing.T) {
	_, err := ConfigFromEnv(func(key string) string {
		switch key {
		case "HOSTKIT_OIDC_ENABLED":
			return "1"
		case "HOSTKIT_OIDC_ISSUER_URL":
			return "https://idp.example"
		case "HOSTKIT_OIDC_CLIENT_ID":
			return "hostkit"
		case "HOSTKIT_OIDC_CLIENT_SECRET":
			return "secret"
		case "HOSTKIT_OIDC_REDIRECT_URL":
			return "https://panel.example/api/auth/oidc/callback"
		case "HOSTKIT_OIDC_FRONTEND_URL":
			return "http://evil.example"
		default:
			return ""
		}
	})
	if err == nil {
		t.Fatal("expected unsafe frontend URL to fail")
	}
}

func TestConfigRequiresIssuerAndClient(t *testing.T) {
	_, err := ConfigFromEnv(func(key string) string {
		if key == "HOSTKIT_OIDC_ENABLED" {
			return "1"
		}
		return ""
	})
	if err == nil {
		t.Fatal("expected incomplete OIDC configuration to fail")
	}
}

func TestRoleMapping(t *testing.T) {
	cfg := Config{AdminGroups: []string{"hostkit-admin", "ops"}}
	if role := MapRole(cfg, Claims{Roles: []string{"admin"}}); role != "client" {
		t.Fatalf("unconfigured admin role mapped to %s", role)
	}
	if role := MapRole(cfg, Claims{Groups: []string{"ops"}}); role != "admin" {
		t.Fatalf("groups ops mapped to %s", role)
	}
	if role := MapRole(cfg, Claims{Roles: []string{"client"}, Groups: []string{"users"}}); role != "client" {
		t.Fatalf("non-admin mapped to %s", role)
	}
}

func TestAuthorizationURLIncludesPKCEStateNonce(t *testing.T) {
	provider := newTestProvider(t)
	client, err := New(Config{
		Enabled: true, Issuer: provider.URL, ClientID: "hostkit", ClientSecret: "secret",
		RedirectURL: "https://panel.example/api/auth/oidc/callback", Scopes: []string{"openid", "email", "roles"},
		Audience: "hostkit-app",
	}, provider.Client())
	if err != nil {
		t.Fatal(err)
	}
	start, err := client.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(start.RedirectURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != "hostkit" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("query=%v", q)
	}
	if q.Get("state") != start.State || q.Get("nonce") != start.Nonce || q.Get("code_challenge") != ChallengeS256(start.Verifier) {
		t.Fatalf("pkce/state/nonce missing: %v start=%+v", q, start)
	}
	if !strings.Contains(q.Get("scope"), "openid") {
		t.Fatalf("scope=%s", q.Get("scope"))
	}
}

func TestExchangeRejectsStateNonceAndPKCE(t *testing.T) {
	provider := newTestProvider(t)
	client := mustClient(t, provider)
	start, err := client.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	provider.codes["good"] = start

	if _, err := client.Complete(t.Context(), start, "good", "other-state"); err == nil {
		t.Fatal("expected state mismatch")
	}
	provider.nonceOverride = "wrong-nonce"
	if _, err := client.Complete(t.Context(), start, "good", start.State); err == nil {
		t.Fatal("expected nonce mismatch")
	}
	provider.nonceOverride = ""
	provider.requireVerifier = "not-the-verifier"
	if _, err := client.Complete(t.Context(), start, "good", start.State); err == nil {
		t.Fatal("expected PKCE mismatch")
	}
}

func TestCompleteValidatesIDTokenAndMapsIdentity(t *testing.T) {
	provider := newTestProvider(t)
	client := mustClient(t, provider)
	start, err := client.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	provider.codes["good"] = start
	identity, err := client.Complete(t.Context(), start, "good", start.State)
	if err != nil {
		t.Fatal(err)
	}
	if identity.Subject != "user-1" || identity.Email != "alice@example.test" || identity.Username != "alice" {
		t.Fatalf("identity=%+v", identity)
	}
	if MapRole(client.cfg, identity.Claims) != "admin" {
		t.Fatalf("claims=%+v", identity.Claims)
	}
}

func TestCompleteRejectsExpiredAndWrongAudience(t *testing.T) {
	provider := newTestProvider(t)
	client := mustClient(t, provider)
	start, err := client.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	provider.codes["good"] = start
	provider.exp = time.Now().Add(-time.Hour)
	if _, err := client.Complete(t.Context(), start, "good", start.State); err == nil {
		t.Fatal("expected expired token")
	}
	provider.exp = time.Time{}
	provider.audience = "someone-else"
	if _, err := client.Complete(t.Context(), start, "good", start.State); err == nil {
		t.Fatal("expected audience mismatch")
	}
}

func mustClient(t *testing.T, provider *testProvider) *Client {
	t.Helper()
	client, err := New(Config{
		Enabled: true, Issuer: provider.URL, ClientID: "hostkit", ClientSecret: "secret",
		RedirectURL: provider.URL + "/callback", Scopes: []string{"openid", "email", "roles"},
		Audience: "hostkit-app", AdminGroups: []string{"hostkit-admin"},
	}, provider.Client())
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type testProvider struct {
	*httptest.Server
	key             *rsa.PrivateKey
	codes           map[string]Start
	nonceOverride   string
	requireVerifier string
	audience        string
	exp             time.Time
}

func newTestProvider(t *testing.T) *testProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &testProvider{key: key, codes: map[string]Start{}, audience: "hostkit-app"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 p.URL,
			"authorization_endpoint": p.URL + "/authorize",
			"token_endpoint":         p.URL + "/token",
			"jwks_uri":               p.URL + "/jwks",
			"userinfo_endpoint":      p.URL + "/userinfo",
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
		start, ok := p.codes[r.Form.Get("code")]
		if !ok || r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("client_id") != "hostkit" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		verifier := r.Form.Get("code_verifier")
		if (p.requireVerifier != "" && verifier != p.requireVerifier) || (p.requireVerifier == "" && verifier != start.Verifier) {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		nonce := start.Nonce
		if p.nonceOverride != "" {
			nonce = p.nonceOverride
		}
		exp := time.Now().Add(5 * time.Minute)
		if !p.exp.IsZero() {
			exp = p.exp
		}
		token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": p.URL, "sub": "user-1", "aud": p.audience, "exp": exp.Unix(), "iat": time.Now().Unix(),
			"nonce": nonce, "email": "alice@example.test", "email_verified": true,
			"preferred_username": "alice", "roles": []string{"hostkit-admin"},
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

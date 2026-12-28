package api

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

func TestSetupPasskeyAndRuntimePolicy(t *testing.T) {
	t.Setenv("AUTH_REQUIRE_ADMIN_MFA", "0")
	s, ts := setupServer(t, "policy-test")
	client := newTestClient(t)
	var csrf string
	send := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+"/api/"+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(csrfHeaderName, csrf)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var data map[string]any
		if err := json.NewDecoder(res.Body).Decode(&data); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != want {
			t.Fatalf("%s got %d want %d: %v", path, res.StatusCode, want, data)
		}
		return data
	}
	send("POST", "setup/unlock", map[string]string{"token": "policy-test"}, 200)
	send("POST", "setup/admin", map[string]any{"email": "owner@example.com", "password": "CorrectHorse1", "require_admin_mfa": true}, 201)
	send("POST", "setup/validate", map[string]any{"kind": "s3", "values": map[string]string{"BACKUP_S3_ENDPOINT": "https://example.org", "BACKUP_S3_BUCKET": "example", "BACKUP_S3_ACCESS_KEY": "example", "BACKUP_S3_SECRET_KEY": "example"}}, 200)
	if s.setting("BACKUP_S3_BUCKET") != "" {
		t.Fatal("test persisted settings")
	}
	csrf = send("POST", "setup/complete", nil, 403)["csrf_token"].(string)
	begin := send("POST", "auth/mfa/passkey/register/begin", nil, 200)["public_key"].(map[string]any)
	// Model a CTAP2 security key using ES256 and none attestation.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	marshal := func(v any) []byte {
		b, err := cbor.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	clientData := func(kind string, challenge any) []byte {
		data, _ := json.Marshal(map[string]any{"type": "webauthn." + kind, "challenge": challenge, "origin": "http://localhost:3000"})
		return data
	}
	id := []byte("credential")
	rp := sha256.Sum256([]byte("localhost"))
	authData := append(rp[:], 0x45, 0, 0, 0, 0)
	authData = append(authData, make([]byte, 16)...)
	authData = append(authData, 0, byte(len(id)))
	authData = append(authData, id...)
	authData = append(authData, marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})...)
	attestation := marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authData})
	credential := map[string]any{"id": encode(id), "rawId": encode(id), "type": "public-key", "response": map[string]string{"clientDataJSON": encode(clientData("create", begin["challenge"])), "attestationObject": encode(attestation)}}
	send("POST", "auth/mfa/passkey/register/finish", map[string]any{"credential": credential}, 200)
	send("GET", "admin/settings", nil, 401)
	login := send("POST", "auth/login", map[string]string{"username": "owner@example.com", "password": "CorrectHorse1"}, 200)
	options := login["passkey_options"].(map[string]any)["publicKey"].(map[string]any)
	data := clientData("get", options["challenge"])
	hash := sha256.Sum256(data)
	assertion := append(rp[:], 5, 0, 0, 0, 1)
	digest := sha256.Sum256(append(assertion, hash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	credential["response"] = map[string]string{"clientDataJSON": encode(data), "authenticatorData": encode(assertion), "signature": encode(sig)}
	finish := map[string]any{"credential": credential, "mfa_ticket": login["mfa_ticket"]}
	csrf = send("POST", "auth/login/passkey/finish", finish, 200)["csrf_token"].(string)
	send("POST", "auth/login/passkey/finish", finish, 401)
	factor := send("POST", "auth/mfa/totp/enroll", nil, 200)
	send("POST", "auth/mfa/totp/verify", map[string]any{"factor_id": factor["factor_id"], "code": testTOTP(t, factor["secret"].(string))}, 200)
	both := send("POST", "auth/login", map[string]string{"username": "owner@example.com", "password": "CorrectHorse1"}, 200)
	methods := both["methods"].([]any)
	if !slices.Contains(methods, any("totp")) || !slices.Contains(methods, any("passkey")) {
		t.Fatalf("missing MFA method: %v", methods)
	}
	for _, required := range []bool{false, true} {
		send("PATCH", "admin/settings", map[string]bool{"require_admin_mfa": required}, 200)
		if err := s.ApplyRuntimeSettings(t.Context()); err != nil {
			t.Fatal(err)
		}
		if send("GET", "admin/settings", nil, 200)["require_admin_mfa"] != required {
			t.Fatal("policy did not persist")
		}
	}
}

func TestRuntimePolicyAppliesToExistingPasswordSession(t *testing.T) {
	s, ts := setupServer(t, "runtime-policy")
	// Model an installation whose default requires enrollment until setup opts out.
	s.cfg.DisableAdminMFA = false
	if !s.requireAdminMFA() {
		t.Fatal("missing environment fallback")
	}
	client := newTestClient(t)
	postJSON(t, client, ts.URL+"/api/setup/unlock", map[string]string{"token": "runtime-policy"})
	postJSON(t, client, ts.URL+"/api/setup/admin", map[string]any{"email": "owner@example.com", "password": "CorrectHorse1", "require_admin_mfa": false})
	var result map[string]any
	decodeBody(t, postJSON(t, client, ts.URL+"/api/setup/complete", map[string]any{}), &result)
	if s.requireAdminMFA() || result["csrf_token"] == nil {
		t.Fatal("explicit off did not override default")
	}
	req, err := http.NewRequestWithContext(t.Context(), "PATCH", ts.URL+"/api/admin/settings", bytes.NewBufferString(`{"require_admin_mfa":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(csrfHeaderName, result["csrf_token"].(string))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || get(t, client, ts.URL+"/api/admin/settings").StatusCode != 401 {
		t.Fatal("password-only session survived mandatory MFA")
	}
	login := postJSON(t, client, ts.URL+"/api/auth/login", map[string]string{"username": "owner@example.com", "password": "CorrectHorse1"})
	if login.StatusCode != 403 {
		t.Fatalf("expected enrollment gate, got %d", login.StatusCode)
	}
}

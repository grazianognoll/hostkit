package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestResellerBrandingHostResolutionAndValidation(t *testing.T) {
	_, ts, _ := resellerTestServer(t)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 2, 20480, 2048)
	createReseller(t, ts, admin, "bravo", 2, 20480, 2048)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")

	badLogo := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/alpha/branding", map[string]any{
		"brand_name": "Alpha Hosting", "logo_url": "javascript:alert(1)", "primary_color": "#112233",
	})
	if badLogo.StatusCode != http.StatusBadRequest {
		t.Fatalf("javascript logo status=%d", badLogo.StatusCode)
	}
	badColor := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/alpha/branding", map[string]any{
		"brand_name": "Alpha Hosting", "primary_color": "blue",
	})
	if badColor.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad hex status=%d", badColor.StatusCode)
	}
	saved := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/alpha/branding", map[string]any{
		"custom_domain": "Panel.Alpha.Test", "brand_name": "Alpha Hosting",
		"logo_url": "https://cdn.example.test/alpha.png", "primary_color": "#112233",
		"support_email": "help@alpha.test", "support_url": "https://alpha.test/support",
	})
	if saved.StatusCode != http.StatusOK {
		t.Fatalf("save branding status=%d", saved.StatusCode)
	}
	dup := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/bravo/branding", map[string]any{
		"custom_domain": "panel.alpha.test", "brand_name": "Bravo Hosting",
	})
	if dup.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate domain status=%d", dup.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/public/branding", nil)
	req.Host = "panel.alpha.test"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var branding publicBranding
	if err := json.NewDecoder(resp.Body).Decode(&branding); err != nil {
		t.Fatal(err)
	}
	if branding.BrandName != "Alpha Hosting" || branding.PrimaryColor != "#112233" || branding.LogoURL != "https://cdn.example.test/alpha.png" {
		t.Fatalf("host branding: %+v", branding)
	}

	fallback, err := http.Get(ts.URL + "/api/public/branding")
	if err != nil {
		t.Fatal(err)
	}
	defer fallback.Body.Close()
	var def publicBranding
	if err := json.NewDecoder(fallback.Body).Decode(&def); err != nil {
		t.Fatal(err)
	}
	if def.BrandName != "HostKit" {
		t.Fatalf("default branding: %+v", def)
	}

	preview := resellerJSON(t, ts, alpha, http.MethodGet, "/api/public/branding?reseller=alpha", nil)
	if preview.StatusCode != http.StatusOK {
		t.Fatalf("preview status=%d", preview.StatusCode)
	}
	own := resellerJSON(t, ts, alpha, http.MethodPut, "/api/reseller/branding", map[string]any{
		"custom_domain": "panel.alpha.test", "brand_name": "Alpha Cloud", "primary_color": "#112233",
		"logo_url": "https://cdn.example.test/alpha.png", "support_url": "https://alpha.test/support",
	})
	if own.StatusCode != http.StatusOK {
		t.Fatalf("reseller branding update status=%d", own.StatusCode)
	}
}

func TestResellerUsageLedgerAndBilling(t *testing.T) {
	_, ts, store := resellerTestServer(t)
	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 4, 40960, 4096)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")
	plan := createResellerPlan(t, ts, alpha, "alpha-starter")
	createResellerCustomer(t, ts, alpha, "alpha-customer", plan)

	billing := resellerJSON(t, ts, admin, http.MethodPut, "/api/admin/resellers/alpha/billing", map[string]any{
		"billing_mode": "stripe", "wholesale_currency": "EUR", "wholesale_monthly_cents": 2500,
		"billing_external_customer_id": "cus_alpha",
	})
	if billing.StatusCode != http.StatusOK {
		t.Fatalf("billing update status=%d", billing.StatusCode)
	}
	usageResp := resellerJSON(t, ts, admin, http.MethodGet, "/api/admin/resellers/alpha/usage", nil)
	if usageResp.StatusCode != http.StatusOK {
		t.Fatalf("admin usage status=%d", usageResp.StatusCode)
	}
	var usage repository.ResellerCommercialUsage
	decodeBody(t, usageResp, &usage)
	if usage.ActiveTenants != 1 || usage.AllocatedTenants != 1 || usage.AllocatedDiskMB != 1024 || usage.BillingMode != "stripe" || usage.WholesaleMonthlyCents != 2500 {
		t.Fatalf("usage ledger: %+v", usage)
	}
	resellerUsage := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/usage", nil)
	if resellerUsage.StatusCode != http.StatusOK {
		t.Fatalf("reseller usage status=%d", resellerUsage.StatusCode)
	}
	snap := resellerJSON(t, ts, admin, http.MethodPost, "/api/admin/resellers/alpha/usage/snapshots", map[string]any{})
	if snap.StatusCode != http.StatusCreated {
		t.Fatalf("snapshot status=%d", snap.StatusCode)
	}
	listed := resellerJSON(t, ts, admin, http.MethodGet, "/api/admin/resellers/alpha/usage/snapshots", nil)
	if listed.StatusCode != http.StatusOK {
		t.Fatalf("list snapshots status=%d", listed.StatusCode)
	}
	var body map[string]any
	decodeBody(t, listed, &body)
	items, _ := body["snapshots"].([]any)
	if len(items) != 1 {
		t.Fatalf("snapshots: %#v", body)
	}
	_ = store
}

func TestResellerAPIKeyAndMCPIsolation(t *testing.T) {
	db, store := resellerTestStore(t)
	hash, err := auth.HashPassword("AdminPass-12")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Users().Create(t.Context(), repository.User{Role: repository.RoleAdmin, Username: "panel-admin", PasswordHash: hash, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cfg := apikeys.Config{Pepper: bytes.Repeat([]byte{7}, 32), MaxRate: 300, MaxActive: 20}
	server := NewServer(store, Config{SessionTTL: time.Hour, CookieSecure: false, DisableAdminMFA: true, JobSecrets: jobTestKey(t), APIKeys: cfg, WebAuthnOrigin: "https://panel.example.test"})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	admin := resellerLogin(t, ts, "panel-admin", "AdminPass-12")
	createReseller(t, ts, admin, "alpha", 4, 40960, 4096)
	createReseller(t, ts, admin, "bravo", 4, 40960, 4096)
	addMember(t, ts, admin, "alpha", "alpha-owner", "ResellerA-12")
	addMember(t, ts, admin, "bravo", "bravo-owner", "ResellerB-12")
	alpha := resellerLogin(t, ts, "alpha-owner", "ResellerA-12")
	bravo := resellerLogin(t, ts, "bravo-owner", "ResellerB-12")
	planA := createResellerPlan(t, ts, alpha, "alpha-starter")
	planB := createResellerPlan(t, ts, bravo, "bravo-starter")
	customerB := createResellerCustomer(t, ts, bravo, "bravo-customer", planB)
	_ = planA

	created := resellerJSON(t, ts, alpha, http.MethodPost, "/api/reseller/api-keys", map[string]any{
		"name": "alpha-bot", "scopes": []string{"reseller:read"}, "current_password": "ResellerA-12",
	})
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create reseller key status=%d", created.StatusCode)
	}
	var keyBody map[string]any
	decodeBody(t, created, &keyBody)
	secret, _ := keyBody["secret"].(string)
	if secret == "" {
		t.Fatalf("missing secret: %#v", keyBody)
	}

	listed := resellerJSON(t, ts, alpha, http.MethodGet, "/api/reseller/api-keys", nil)
	if listed.StatusCode != http.StatusOK {
		t.Fatalf("list keys status=%d", listed.StatusCode)
	}

	overview := bearerJSON(t, ts, secret, http.MethodGet, "/api/v1/reseller/overview", nil)
	if overview.StatusCode != http.StatusOK {
		t.Fatalf("reseller overview status=%d", overview.StatusCode)
	}
	foreign := bearerJSON(t, ts, secret, http.MethodGet, fmt.Sprintf("/api/v1/reseller/customers/%d", customerB), nil)
	if foreign.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign customer status=%d", foreign.StatusCode)
	}
	foreignPlan := bearerJSON(t, ts, secret, http.MethodGet, fmt.Sprintf("/api/v1/reseller/plans/%d", planB), nil)
	if foreignPlan.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign plan status=%d", foreignPlan.StatusCode)
	}
	adminDenied := bearerJSON(t, ts, secret, http.MethodGet, "/api/v1/admin/account", nil)
	if adminDenied.StatusCode != http.StatusForbidden && adminDenied.StatusCode != http.StatusNotFound {
		t.Fatalf("admin endpoint status=%d", adminDenied.StatusCode)
	}
	clientDenied := bearerJSON(t, ts, secret, http.MethodGet, "/api/v1/sites", nil)
	if clientDenied.StatusCode != http.StatusForbidden {
		t.Fatalf("client endpoint status=%d", clientDenied.StatusCode)
	}

	mcp := mcpRequest(ts.Config.Handler, http.MethodPost, secret, "https://panel.example.test", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if mcp.Code != http.StatusOK {
		t.Fatalf("mcp list status=%d body=%s", mcp.Code, mcp.Body.String())
	}
	if !bytes.Contains(mcp.Body.Bytes(), []byte("reseller")) {
		t.Fatalf("mcp catalog missing reseller tools: %s", mcp.Body.String())
	}
	if bytes.Contains(mcp.Body.Bytes(), []byte("list_sites")) || bytes.Contains(mcp.Body.Bytes(), []byte(`"name":"get_sites"`)) {
		t.Fatalf("mcp catalog leaked client tools: %s", mcp.Body.String())
	}

	item, _ := keyBody["item"].(map[string]any)
	id := int64(item["id"].(float64))
	revoked := resellerJSON(t, ts, alpha, http.MethodDelete, fmt.Sprintf("/api/reseller/api-keys/%d", id), nil)
	if revoked.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke status=%d", revoked.StatusCode)
	}
	after := bearerJSON(t, ts, secret, http.MethodGet, "/api/v1/reseller/overview", nil)
	if after.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked key status=%d", after.StatusCode)
	}
	_ = db
}

func bearerJSON(t *testing.T, ts *httptest.Server, token, method, path string, payload any) *http.Response {
	t.Helper()
	var body *bytes.Reader
	if payload != nil {
		body = bytes.NewReader(mustJSON(payload))
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, ts.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

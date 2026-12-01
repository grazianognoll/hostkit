package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/emanuele/hostkit/backend/internal/storage/sqlite"
)

type fakeDomainResolver struct {
	txt    []string
	txtErr error
	ips    []netip.Addr
	ipErr  error
}

func (f fakeDomainResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	if !strings.HasPrefix(name, domainChallengePrefix) || name != strings.ToLower(name) || !strings.HasSuffix(name, ".") {
		return nil, fmt.Errorf("lookup name must be normalized and absolute: %s", name)
	}
	return f.txt, f.txtErr
}

func (f fakeDomainResolver) LookupIPs(_ context.Context, _ string) ([]netip.Addr, error) {
	return f.ips, f.ipErr
}

func TestDomainDNSRequiresEveryResolver(t *testing.T) {
	ip := netip.MustParseAddr("203.0.113.20")
	ip6 := netip.MustParseAddr("2001:db8::20")
	matching := fakeDomainResolver{txt: []string{"v=spf1 -all", "hostkit-verify=abcdef"}, ips: []netip.Addr{ip, ip6}}
	for _, tc := range []struct {
		name     string
		second   fakeDomainResolver
		verified bool
		pointing string
	}{
		{"match across resolvers", matching, true, "pointing"},
		{"mismatch", fakeDomainResolver{txt: []string{"hostkit-verify=wrong"}, ips: []netip.Addr{ip}}, false, "pointing"},
		{"case-sensitive TXT", fakeDomainResolver{txt: []string{"hostkit-verify=ABCDEF"}, ips: []netip.Addr{ip}}, false, "pointing"},
		{"NXDOMAIN", fakeDomainResolver{txtErr: &net.DNSError{IsNotFound: true}, ipErr: &net.DNSError{IsNotFound: true}}, false, "unresolved"},
		{"timeout", fakeDomainResolver{txtErr: context.DeadlineExceeded, ipErr: context.DeadlineExceeded}, false, "unresolved"},
		{"unexpected AAAA", fakeDomainResolver{txt: matching.txt, ips: []netip.Addr{ip, netip.MustParseAddr("2001:db8::1")}}, true, "mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifier := domainDNS{resolvers: []domainResolver{matching, tc.second}, publicIPs: map[netip.Addr]bool{ip: true, ip6: true}}
			verified, pointing := verifier.check(t.Context(), "example.com", "abcdef", true)
			if verified != tc.verified || pointing != tc.pointing {
				t.Fatalf("verified=%t pointing=%s", verified, pointing)
			}
		})
	}
}

func TestDomainClaimsAndTenantOwnership(t *testing.T) {
	db := mustOpenTestDB(t)
	db.SetMaxOpenConns(1)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	server := NewServer(store, Config{})
	ctx := t.Context()
	ownerID, otherID := int64(1), int64(2)
	ownerSite, err := store.Sites().Create(ctx, repository.Site{TenantID: ownerID, Name: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	otherSite, err := store.Sites().Create(ctx, repository.Site{TenantID: otherID, Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(site repository.Site, hostname string) repository.Domain {
		w := websiteRequest(t, server.handleMeSiteDomains, http.MethodPost, fmt.Sprintf("/api/me/sites/%d/domains", site.ID),
			fmt.Sprintf(`{"hostname":%q}`, hostname), site.TenantID, http.StatusAccepted)
		return domainFromResponse(t, w)
	}
	first := create(ownerSite, "Example.COM")
	second := create(otherSite, "example.com")
	if first.Hostname != "example.com" || len(first.VerificationToken) != 64 || len(second.VerificationToken) != 64 ||
		first.VerificationToken == second.VerificationToken || first.ClaimExpiresAt <= time.Now().Unix() {
		t.Fatalf("invalid independent claims: %+v %+v", first, second)
	}
	server.domainDNS = domainDNS{resolvers: []domainResolver{fakeDomainResolver{txt: []string{domainTokenPrefix + second.VerificationToken}}}}
	check := func(tenant, id int64, want int) *httptest.ResponseRecorder {
		return websiteRequest(t, server.handleMeDomain, http.MethodPost, fmt.Sprintf("/api/me/domains/%d/check", id), "", tenant, want)
	}
	check(ownerID, second.ID, http.StatusNotFound)
	saved := domainFromResponse(t, check(otherID, second.ID, http.StatusOK))
	if !saved.Verified || saved.VerificationStatus != "verified" || saved.DNSStatus != "unconfigured" {
		t.Fatalf("pending claim blocked the domain owner: %+v", saved)
	}
	retry := check(otherID, second.ID, http.StatusTooManyRequests)
	if retry.Header().Get("Retry-After") != "60" {
		t.Fatal("no Retry-After on a limited check")
	}
	server.domainDNS.resolvers = []domainResolver{fakeDomainResolver{txt: []string{domainTokenPrefix + first.VerificationToken}}}
	saved = domainFromResponse(t, check(ownerID, first.ID, http.StatusOK))
	if saved.Verified || saved.VerificationStatus != "failed" {
		t.Fatalf("duplicate ownership: %+v", saved)
	}

	server.domainDNS.resolvers = []domainResolver{fakeDomainResolver{txt: []string{domainTokenPrefix + second.VerificationToken}}}
	www := create(otherSite, "WWW.Example.COM")
	foreignChild := create(ownerSite, "admin.example.com")
	if saved := domainFromResponse(t, check(otherID, www.ID, http.StatusOK)); !saved.Verified {
		t.Fatalf("same-tenant apex did not authorize the subdomain: %+v", saved)
	}
	if saved := domainFromResponse(t, check(ownerID, foreignChild.ID, http.StatusOK)); saved.VerificationStatus != "pending" {
		t.Fatalf("foreign apex authorized a subdomain: %+v", saved)
	}
	execSQL(t, db, `UPDATE domains SET claim_expires_at=1,checked_at=0 WHERE id=?`, foreignChild.ID)
	server.recheckDueDomains(ctx)
	expired, err := store.Domains().ByID(ctx, foreignChild.ID)
	if err != nil || expired.VerificationStatus != "failed" {
		t.Fatalf("expired claim: %+v %v", expired, err)
	}

	remove := fmt.Sprintf("/api/me/sites/%d/domains?domain_id=%d", ownerSite.ID, first.ID)
	websiteRequest(t, server.handleMeSiteDomains, http.MethodDelete, remove, "", ownerID, http.StatusAccepted)
	if _, err := store.Domains().ByID(ctx, first.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unverified claim removal did not complete immediately: %v", err)
	}
}

func domainFromResponse(t *testing.T, w *httptest.ResponseRecorder) repository.Domain {
	t.Helper()
	var result struct {
		Item repository.Domain `json:"item"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Item.ID == 0 {
		t.Fatalf("invalid domain response %s (%v)", w.Body, err)
	}
	return result.Item
}

func websiteRequest(t *testing.T, handler http.HandlerFunc, method, path, body string, tenant int64, want int) *httptest.ResponseRecorder {
	t.Helper()
	user := repository.User{ID: tenant, TenantID: &tenant, Role: repository.RoleClient}
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	handler(w, r.WithContext(context.WithValue(r.Context(), principalContextKey{}, Principal{User: user})))
	if w.Code != want {
		t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
	}
	return w
}

func TestVerifiedDomainProofExpiresAndWithdrawsRoutes(t *testing.T) {
	db := mustOpenTestDB(t)
	seedAuthFixture(t, db)
	store := sqlite.NewStore(db)
	server := NewServer(store, Config{DomainProofGrace: 7 * 24 * time.Hour})
	ctx := t.Context()
	site, err := store.Sites().Create(ctx, repository.Site{TenantID: 1, Name: "mail"})
	if err != nil {
		t.Fatal(err)
	}
	domain, err := store.Domains().Create(ctx, repository.Domain{
		SiteID: site.ID, Hostname: "example.com", Active: true, VerificationToken: "test-proof",
	})
	if err != nil {
		t.Fatal(err)
	}
	resolver := func(present bool) {
		server.domainDNS.resolvers = []domainResolver{fakeDomainResolver{}}
		if present {
			server.domainDNS.resolvers = []domainResolver{fakeDomainResolver{txt: []string{domainTokenPrefix + domain.VerificationToken}}}
		}
	}
	resolver(true)
	domain, err = server.checkDomain(ctx, domain)
	if err != nil || domain.ProofCheckedAt == 0 || domain.VerificationStatus != "verified" {
		t.Fatalf("initial verification = %+v, %v", domain, err)
	}
	if err := store.Domains().ConfirmRouting(ctx, domain.ID, domain.RoutingRevision); err != nil {
		t.Fatal(err)
	}
	assertMailProof := func(tenant int64, fresh, want bool) {
		t.Helper()
		ok, err := store.MailcowDomains().VerifiedOwnership(ctx, tenant, domain.Hostname, fresh)
		if err != nil || ok != want {
			t.Fatalf("verified ownership for tenant %d, fresh=%t: %t, %v", tenant, fresh, ok, err)
		}
	}
	assertMailProof(1, true, true)
	assertMailProof(2, true, false)

	old := time.Now().Add(-25 * time.Hour).Unix()
	execSQL(t, db, `UPDATE domains SET checked_at=?,proof_checked_at=? WHERE id=?`, old, old, domain.ID)
	assertMailProof(1, true, false)
	resolver(false)
	server.recheckDueDomains(ctx)
	missing, err := store.Domains().ByID(ctx, domain.ID)
	if err != nil || missing.VerificationStatus != "verified" || missing.ProofMissingSince == 0 {
		t.Fatalf("first missing check = %+v, %v", missing, err)
	}
	assertMailProof(1, false, true)
	assertMailProof(1, true, false)

	resolver(true)
	execSQL(t, db, `UPDATE domains SET checked_at=? WHERE id=?`, old, domain.ID)
	server.recheckDueDomains(ctx)
	assertMailProof(1, true, true)

	resolver(false)
	expired := time.Now().Add(-8 * 24 * time.Hour).Unix()
	execSQL(t, db, `UPDATE domains SET checked_at=?,proof_missing_since=? WHERE id=?`, old, expired, domain.ID)
	server.recheckDueDomains(ctx)
	server.retryDomainRouting(ctx)
	data, err := store.Domains().ByID(ctx, domain.ID)
	if err != nil || data.VerificationStatus != "revoking" || data.RoutingRevision <= domain.RoutingRevision {
		t.Fatalf("expired verification = %+v, %v", data, err)
	}
	assertMailProof(1, false, false)
	var jobs int
	if err := db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE tenant_id=1 AND payload LIKE '%update_domain_routing%'`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("route withdrawal jobs = %d, %v", jobs, err)
	}
	if err := store.Domains().ConfirmRouting(ctx, domain.ID, data.RoutingRevision); err != nil {
		t.Fatal(err)
	}
	data, err = store.Domains().ByID(ctx, domain.ID)
	if err != nil || data.Verified || data.VerificationStatus != "failed" {
		t.Fatalf("expired reservation after withdrawal = %+v, %v", data, err)
	}
}

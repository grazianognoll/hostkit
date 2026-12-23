package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"golang.org/x/net/publicsuffix"
)

const (
	domainChallengePrefix = "_hostkit-challenge."
	domainTokenPrefix     = "hostkit-verify="
	domainCheckInterval   = time.Minute
	domainClaimTTL        = 7 * 24 * time.Hour
	domainRecheckInterval = 24 * time.Hour
)

type domainResolver interface {
	LookupTXT(context.Context, string) ([]string, error)
	LookupIPs(context.Context, string) ([]netip.Addr, error)
}

type domainDNS struct {
	resolvers []domainResolver
	publicIPs map[netip.Addr]bool
}

// ConfigureDomainDNS requires literal resolver addresses so lookups never fall
// back to the system resolver. The Go resolver can retry truncated UDP over TCP.
func (s *Server) ConfigureDomainDNS(upstreams, publicIPs string) error {
	dns := domainDNS{publicIPs: make(map[netip.Addr]bool)}
	for _, raw := range strings.Split(upstreams, ",") {
		raw = strings.TrimSpace(raw)
		endpoint, err := netip.ParseAddrPort(raw)
		if err != nil {
			addr, err := netip.ParseAddr(raw)
			if err != nil || addr.Zone() != "" {
				return fmt.Errorf("invalid website DNS resolver %q", raw)
			}
			endpoint = netip.AddrPortFrom(addr, 53)
		}
		if endpoint.Port() == 0 || endpoint.Addr().Zone() != "" {
			return fmt.Errorf("invalid website DNS resolver %q", raw)
		}
		dns.resolvers = append(dns.resolvers, upstreamDomainResolver{address: endpoint.String()})
	}
	if publicIPs != "" {
		for _, raw := range strings.Split(publicIPs, ",") {
			addr, err := netip.ParseAddr(strings.TrimSpace(raw))
			if err != nil || addr.Zone() != "" || addr.IsUnspecified() {
				return fmt.Errorf("invalid website public IP %q", raw)
			}
			dns.publicIPs[addr.Unmap()] = true
		}
	}
	s.domainDNS = dns
	return nil
}

func newDomainToken() string {
	var data [32]byte
	rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

func (d domainDNS) check(ctx context.Context, hostname, token string, ownership bool) (bool, string) {
	return d.checkIPs(ctx, hostname, token, ownership, d.publicIPs)
}

func (d domainDNS) checkIPs(ctx context.Context, hostname, token string, ownership bool, publicIPs map[netip.Addr]bool) (bool, string) {
	if len(d.resolvers) == 0 {
		return false, "unchecked"
	}
	type answer struct {
		verified bool
		pointing string
	}
	results := make(chan answer, len(d.resolvers))
	for _, resolver := range d.resolvers {
		go func() {
			var result answer
			if ownership && token != "" {
				lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
				values, err := resolver.LookupTXT(lookup, domainChallengePrefix+hostname+".")
				cancel()
				if err == nil {
					for _, value := range values {
						if value == domainTokenPrefix+token {
							result.verified = true
							break
						}
					}
				}
			}
			result.pointing = "unconfigured"
			if len(publicIPs) > 0 {
				lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
				// The upstream resolver follows CNAMEs to terminal A/AAAA records.
				ips, err := resolver.LookupIPs(lookup, hostname+".")
				cancel()
				switch {
				case err != nil || len(ips) == 0:
					result.pointing = "unresolved"
				default:
					result.pointing = "pointing"
					for _, ip := range ips {
						if !publicIPs[ip.Unmap()] {
							result.pointing = "mismatch"
							break
						}
					}
				}
			}
			results <- result
		}()
	}
	verified := ownership
	pointing := "unconfigured"
	if len(publicIPs) > 0 {
		pointing = "pointing"
	}
	for range d.resolvers {
		result := <-results
		verified = verified && result.verified
		if result.pointing == "mismatch" || (result.pointing == "unresolved" && pointing != "mismatch") {
			pointing = result.pointing
		}
	}
	return verified, pointing
}

func (s *Server) checkDomain(ctx context.Context, domain repository.Domain) (repository.Domain, error) {
	now := time.Now()
	stamp := now.Unix()
	repo := s.store.Domains()
	token := domain.VerificationToken
	if token == "" {
		token = newDomainToken()
	}
	if err := repo.ClaimCheck(ctx, domain.ID, stamp, now.Add(-domainCheckInterval).Unix(), now.Add(domainClaimTTL).Unix(), token); err != nil {
		return domain, err
	}
	domain, err := repo.ByID(ctx, domain.ID)
	if err != nil {
		return domain, err
	}
	status := domain.VerificationStatus
	checkOwnership := status == "verified" || ((status == "pending" || status == "failed") && stamp < domain.ClaimExpiresAt)
	site, err := s.store.Sites().ByID(ctx, domain.SiteID)
	if err != nil {
		return domain, err
	}
	match, pointing := s.domainDNS.checkIPs(ctx, domain.Hostname, domain.VerificationToken, checkOwnership, s.tenantPublicIPs(ctx, site.TenantID))
	link, err := s.store.WordPress().Staging(ctx, site.TenantID, site.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return domain, err
	}
	if link.SiteID == site.ID && link.DomainID == domain.ID {
		match = false
		proof, err := jobs.StagingProof(ctx, s.store, link, domain.Hostname)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return domain, err
		}
		if checkOwnership && err == nil {
			if proof.VerificationToken != "" {
				match, _ = s.domainDNS.check(ctx, proof.Hostname, proof.VerificationToken, true)
			}
			if !match {
				match, err = s.checkDomainApex(ctx, proof)
				if err != nil {
					return domain, err
				}
			}
		}
	} else if checkOwnership && !match {
		match, err = s.checkDomainApex(ctx, domain)
		if err != nil {
			return domain, err
		}
	}
	switch {
	case match:
		status = "verified"
	case status == "verified" && domain.ProofMissingSince != 0 &&
		stamp-domain.ProofMissingSince >= int64(s.cfg.DomainProofGrace/time.Second):
		status = "revoking"
	case status == "pending" && !checkOwnership:
		status = "failed"
	}
	err = repo.FinishCheck(ctx, domain.ID, stamp, domain.VerificationStatus, status, pointing, match)
	if errors.Is(err, repository.ErrDomainClaimConflict) {
		err = repo.FinishCheck(ctx, domain.ID, stamp, domain.VerificationStatus, "failed", pointing, false)
	}

	if err != nil {
		return domain, err
	}
	return repo.ByID(ctx, domain.ID)
}

func (s *Server) RunDomainChecks(ctx context.Context) {
	ticker := time.NewTicker(domainCheckInterval)
	defer ticker.Stop()
	for {
		s.recheckDueDomains(ctx)
		s.retryDomainRouting(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) checkDomainApex(ctx context.Context, domain repository.Domain) (bool, error) {
	apex, err := publicsuffix.EffectiveTLDPlusOne(domain.Hostname)
	if err != nil || apex == domain.Hostname {
		return false, nil
	}
	token, err := s.store.Domains().VerifiedApexToken(ctx, domain.SiteID, apex)
	if err != nil || token == "" {
		return false, err
	}
	match, _ := s.domainDNS.check(ctx, apex, token, true)
	return match, nil
}

func (s *Server) recheckDueDomains(ctx context.Context) {
	now := time.Now()
	domains, err := s.store.Domains().DueChecks(ctx, now.Add(-domainCheckInterval).Unix(),
		now.Add(-domainRecheckInterval).Unix(), now.Add(-s.cfg.DomainProofGrace).Unix())
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list due domain checks", "error", err)
		}
		return
	}
	// Run checks in bounded batches to prevent a single DNS timeout
	// from stalling the whole pass.
	for i := 0; i < len(domains) && ctx.Err() == nil; i += 8 {
		batch := domains[i:min(i+8, len(domains))]
		done := make(chan struct{}, len(batch))
		for _, domain := range batch {
			go func() {
				defer func() { done <- struct{}{} }()
				_, err := s.checkDomain(ctx, domain)
				if err != nil && !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
					slog.Error("check website domain", "domain_id", domain.ID, "error", err)
				}
			}()
		}
		for range batch {
			<-done
		}
	}
}

func (s *Server) handleMeDomain(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/me/domains/"), "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	user := principalFromContext(r.Context()).User
	ctx := r.Context()
	domain, err := s.store.Domains().ByID(ctx, id)
	if err != nil || !domain.Active {
		http.NotFound(w, r)
		return
	}
	site, err := s.store.Sites().ByID(ctx, domain.SiteID)
	if err != nil || user.TenantID == nil || site.TenantID != *user.TenantID {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.Method == http.MethodGet && parts[1] == "dns-status":
		writeJSON(w, http.StatusOK, map[string]any{"domain_id": id, "hostname": domain.Hostname, "dns_status": domain.DNSStatus, "warning_only": true})
	case r.Method == http.MethodPost && parts[1] == "check":
		saved, err := s.checkDomain(ctx, domain)
		if errors.Is(err, sql.ErrNoRows) {
			w.Header().Set("Retry-After", "60")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "wait one minute between checks"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "domain check failed"})
			return
		}
		if saved.VerificationStatus != domain.VerificationStatus && (saved.VerificationStatus == "verified" || saved.VerificationStatus == "revoking") {
			jobID, _, err := s.enqueueDomainRoutingRefresh(ctx, user, site.TenantID, site.ID)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "enqueue routing update failed"})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"item": saved, "job_id": jobID})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"item": saved})
	case r.Method == http.MethodPatch && parts[1] == "routing":
		s.updateDomainSettings(w, r, user, site, domain)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// A persisted routing revision survives failed job creation and exhausted
// retries. Claiming a retry slot keeps concurrent API instances from flooding
// the queue with repair jobs.
func (s *Server) retryDomainRouting(ctx context.Context) {
	now := time.Now()
	sites, err := s.store.Sites().DueRouting(ctx, now.Unix())
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("list pending website routes", "error", err)
		}
		return
	}
	for _, site := range sites {
		if err := s.store.Sites().ClaimRouting(ctx, site.ID, now.Unix(), now.Add(5*time.Minute).Unix()); err != nil {
			continue
		}
		users, err := s.store.Users().ListByTenantID(ctx, site.TenantID)
		if err != nil || len(users) == 0 {
			slog.Warn("website route retry has no available tenant actor", "site_id", site.ID)
			continue
		}
		if _, _, err := s.enqueueDomainRoutingRefresh(ctx, users[0], site.TenantID, site.ID); err != nil {
			slog.Error("enqueue website route retry", "site_id", site.ID, "error", err)
		}
	}
}

func (s *Server) tenantPublicIPs(ctx context.Context, tenantID int64) map[netip.Addr]bool {
	targets, err := placement.PublicIPsForTenant(ctx, s.store, tenantID, s.domainDNS.publicIPs)
	if err != nil || len(targets.AddressSet) == 0 {
		return s.domainDNS.publicIPs
	}
	out := make(map[netip.Addr]bool, len(s.domainDNS.publicIPs)+len(targets.AddressSet))
	for ip := range s.domainDNS.publicIPs {
		out[ip] = true
	}
	for ip := range targets.AddressSet {
		out[ip] = true
	}
	return out
}

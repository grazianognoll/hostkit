package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) runTenantMonitoring(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		if err := s.collectTenants(ctx, time.Now().UTC()); err != nil && ctx.Err() == nil {
			slog.Warn("tenant monitoring collection failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) collectTenants(ctx context.Context, now time.Time) error {
	tenants, err := s.store.Tenants().List(ctx)
	if err != nil {
		return err
	}
	m := s.operations
	p := &operationSnapshot{at: now}
	over := map[string]int{"disk": 0, "db": 0, "mail": 0}
	var mu sync.Mutex
	var wg sync.WaitGroup
	input := make(chan repository.Tenant)
	for range min(8, len(tenants)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tenant := range input {
				tctx, cancel := context.WithTimeout(ctx, 90*time.Second)
				part := &operationSnapshot{}
				counts := s.collectTenant(tctx, part, tenant, now)
				cancel()
				mu.Lock()
				p.samples = append(p.samples, part.samples...)
				p.alerts = append(p.alerts, part.alerts...)
				for kind, value := range counts {
					over[kind] += value
				}
				mu.Unlock()
			}
		}()
	}
	for _, tenant := range tenants {
		if ctx.Err() != nil {
			break
		}
		if tenant.Status == "active" || tenant.Status == "suspended" {
			input <- tenant
		}
	}
	close(input)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	for kind, count := range over {
		m.sample(p, "tenants_over_quota", float64(count), kind)
		p.alert("TenantOverQuota", kind, count > 0)
	}
	m.tenants.Store(p)
	return nil
}

func (s *Server) collectTenant(ctx context.Context, p *operationSnapshot, tenant repository.Tenant, now time.Time) map[string]int {
	m := s.operations
	if s.cfg.BackupsEnabled {
		last, err := s.store.Backups().LastSuccessful(ctx, tenant.ID)
		backup, policyErr := jobs.BackupPolicyFor(ctx, s.store, tenant.ID)
		policy := time.Duration(backup.IntervalDays) * 24 * time.Hour
		if (err == nil || errors.Is(err, sql.ErrNoRows)) && policyErr == nil {
			stamp := float64(0)
			if !last.IsZero() {
				stamp = float64(last.Unix())
			}
			m.sample(p, "backup_last_success_timestamp_seconds", stamp, tenant.SystemID)
			m.sample(p, "backup_expected_interval_seconds", policy.Seconds(), tenant.SystemID)
			m.sample(p, "backup_monitoring_since_timestamp_seconds", float64(tenant.CreatedAt.Unix()), tenant.SystemID)
			if last.IsZero() {
				last = tenant.CreatedAt
			}
			p.alert("BackupMissing", tenant.SystemID, now.Sub(last) > policy+2*time.Hour)
		}
		if failures, err := m.repo.BackupFailures(ctx, tenant.ID, now.Add(-24*time.Hour)); err == nil {
			m.sample(p, "backup_failures_last_day", float64(failures), tenant.SystemID)
			p.alert("BackupFailures", tenant.SystemID, failures > 0)
		}
	}
	counts := s.quotaObservations(ctx, tenant, now)
	sites, err := s.store.Sites().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return counts
	}
	for _, site := range sites {
		domains, err := s.store.Domains().ListBySiteID(ctx, site.ID)
		if err != nil {
			continue
		}
		for _, domain := range domains {
			if !domain.Active || !domain.Verified || ctx.Err() != nil {
				continue
			}
			id := strconv.FormatInt(domain.ID, 10)
			probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			expiry, err := certificateExpiry(probeCtx, domain.Hostname, alerting.PublicDial, nil)
			cancel()
			m.sample(p, "cert_probe_success", metricBool(err == nil), id)
			p.alert("CertificateProbeFailing", id, err != nil)
			if err == nil {
				m.sample(p, "cert_expiry_timestamp_seconds", float64(expiry.Unix()), id)
				expiring := expiry.Sub(now) <= 14*24*time.Hour
				p.alert("CertificateExpiring", id, expiring)
				if err := s.cfg.Notifications.Observe(ctx, tenant.ID, id, notify.Certificate, expiring,
					notify.Params{Resource: domain.Hostname, Date: expiry.UTC().Format("2006-01-02")}, now); err != nil {
					slog.Warn("certificate notification enqueue failed", "domain_id", domain.ID)
				}
			}
		}
	}
	return counts
}

func certificateExpiry(ctx context.Context, host string, dial func(context.Context, string, string) (net.Conn, error), roots *x509.CertPool) (time.Time, error) {
	host, err := normalizeHostname(host)
	if err != nil {
		return time.Time{}, err
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return time.Time{}, errors.New("certificate probe requires a DNS hostname")
	}
	conn, err := dial(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close()
	// This observation checks hostname and expiry separately so an expired
	// leaf remains visible. No HTTP requests or credentials cross this connection.
	client := tls.Client(conn, &tls.Config{
		ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: roots,
		InsecureSkipVerify: true, // handshake must complete so expired leaves can be read
		VerifyConnection: func(state tls.ConnectionState) error {
			return verifyObservedCertificate(host, roots, state)
		},
	})
	if err := client.HandshakeContext(ctx); err != nil {
		return time.Time{}, err
	}
	return client.ConnectionState().PeerCertificates[0].NotAfter, nil
}

func verifyObservedCertificate(host string, roots *x509.CertPool, state tls.ConnectionState) error {
	if len(state.PeerCertificates) == 0 {
		return errors.New("missing peer certificate")
	}
	leaf := state.PeerCertificates[0]
	if err := leaf.VerifyHostname(host); err != nil {
		return err
	}
	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	// Verify the chain as it stood just before expiry so expired-but-trusted
	// certificates remain visible, while untrusted issuers are rejected.
	_, err := leaf.Verify(x509.VerifyOptions{
		DNSName: host, Intermediates: intermediates, Roots: roots, CurrentTime: leaf.NotAfter.Add(-time.Second),
	})
	return err
}

func (s *Server) observeQuota(ctx context.Context, tenant int64, key, name string, used, limit int64, now time.Time) {
	if s.cfg.Notifications == nil || limit <= 0 {
		return
	}
	for _, threshold := range []int{80, 100} {
		// ceil(80% of limit), without multiplying an unbounded byte count.
		minimum := limit
		if threshold == 80 {
			minimum = limit - limit/5
		}
		if err := s.cfg.Notifications.Observe(ctx, tenant, fmt.Sprintf("%s:%d", key, threshold), notify.Quota, used >= minimum,
			notify.Params{Resource: name, Threshold: threshold}, now); err != nil {
			slog.Warn("quota notification enqueue failed", "tenant_id", tenant)
		}
	}
}

func (s *Server) quotaObservations(ctx context.Context, tenant repository.Tenant, now time.Time) map[string]int {
	over := map[string]int{}
	if usage, err := s.measureTenantUsage(ctx, tenant.ID); err == nil {
		if usage.DiskBytes > usage.DiskLimitBytes {
			over["disk"] = 1
		}
		s.observeQuota(ctx, tenant.ID, "disk", "Disk storage", usage.DiskBytes, usage.DiskLimitBytes, now)
	}
	limits, limitErr := repository.EffectiveLimits(ctx, s.store, tenant.ID)
	if limitErr != nil {
		return over
	}
	if databases, err := s.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID); err == nil {
		for _, db := range databases {
			limit := min(int64(db.SizeLimitMB), limits["max_database_size_mb"]) * 1024 * 1024
			if db.Status == "active" || db.Status == "over_quota" {
				s.observeQuota(ctx, tenant.ID, fmt.Sprintf("db:%d", db.ID), "Database "+db.DBName, db.UsageBytes, limit, now)
			}
			if db.Status == "over_quota" || (db.Status == "active" && db.SizeLimitMB > 0 && db.UsageBytes > limit) {
				over["db"] = 1
			}
		}
	}
	if s.readiness.mail && s.mailOverQuota(ctx, tenant, limits, now) {
		over["mail"] = 1
	}
	return over
}

func (s *Server) mailOverQuota(ctx context.Context, tenant repository.Tenant, limits repository.Limits, now time.Time) bool {
	domains, err := s.store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
	if err != nil || len(domains) == 0 {
		return false
	}
	boxes, err := s.store.MailcowMailboxes().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return false
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		return false
	}
	over := false
	for _, domain := range domains {
		if !domain.MailcowActive {
			continue
		}
		domainQuota, mailboxQuota, _, _ := repository.MailDomainLimits(domain, limits)
		var domainBoxes []repository.MailcowMailbox
		for _, box := range boxes {
			if box.MailcowDomainID == domain.ID {
				domainBoxes = append(domainBoxes, box)
			}
		}
		quotas := repository.PlanMailboxQuotas(domainBoxes, domainQuota, mailboxQuota)
		var total int64
		complete := true
		for _, box := range domainBoxes {
			if !box.Active {
				continue
			}
			if ctx.Err() != nil {
				complete = false
				break
			}
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			bytes, err := readMailboxUsage(probeCtx, client, tenant, domain, box)
			cancel()
			if err != nil {
				complete = false
				continue
			}
			limit := int64(quotas[box.ID]) * 1024 * 1024
			s.observeQuota(ctx, tenant.ID, fmt.Sprintf("mailbox:%d", box.ID), "Mailbox "+box.LocalPart+"@"+domain.DomainName, bytes, limit, now)
			if limit > 0 && bytes > limit {
				over = true
			}
			// Both persisted quota fields and practical mailbox sizes are much
			// smaller than this cap. Keep the sum bounded for faulty replies.
			total = min(total+min(bytes, int64(1<<50)), int64(1<<60))
		}
		domainLimit := int64(domainQuota) * 1024 * 1024
		if complete || total >= domainLimit {
			s.observeQuota(ctx, tenant.ID, fmt.Sprintf("mail-domain:%d", domain.ID), "Mail domain "+domain.DomainName, total, domainLimit, now)
		}
		if total > domainLimit {
			over = true
		}
	}
	return over
}

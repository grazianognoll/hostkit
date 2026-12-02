package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/miekg/dns"
)

var (
	dkimSelector = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)
	mtaPolicyID  = regexp.MustCompile(`^[a-zA-Z0-9]{1,32}$`)
)

func expectedMailRecords(domain, host, selector, key string) ([]dnsprovider.Record, error) {
	if !dkimSelector.MatchString(selector) || !strings.HasPrefix(key, "v=DKIM1;") || strings.ContainsAny(key, "\r\n") {
		return nil, fmt.Errorf("invalid DKIM data from Mailcow")
	}
	spf := os.Getenv("HOSTKIT_MAIL_SPF")
	if spf == "" {
		spf = "v=spf1 mx a:" + host + " -all"
	}
	if !strings.HasPrefix(spf, "v=spf1 ") || strings.ContainsAny(spf, "\r\n") {
		return nil, fmt.Errorf("invalid HOSTKIT_MAIL_SPF")
	}
	reportURI := func(env string) (string, error) {
		value := os.Getenv(env)
		if value == "" {
			return "", nil
		}
		address, err := mail.ParseAddress(value)
		if err != nil || address.Address != value || strings.ContainsAny(value, ";, \r\n") {
			return "", fmt.Errorf("invalid %s report address", env)
		}
		return "; rua=mailto:" + value, nil
	}
	rua, err := reportURI("HOSTKIT_MAIL_DMARC_RUA")
	if err != nil {
		return nil, err
	}
	records := []dnsprovider.Record{
		{Type: "MX", Name: domain, Content: host, Priority: 10},
		{Type: "TXT", Name: domain, Content: spf},
		{Type: "TXT", Name: strings.ToLower(selector) + "._domainkey." + domain, Content: key},
		{Type: "TXT", Name: "_dmarc." + domain, Content: "v=DMARC1; p=quarantine" + rua},
		{Type: "CNAME", Name: "autoconfig." + domain, Content: host},
		{Type: "CNAME", Name: "autodiscover." + domain, Content: host},
	}
	if id := os.Getenv("HOSTKIT_MAIL_MTA_STS_ID"); id != "" {
		if !mtaPolicyID.MatchString(id) {
			return nil, fmt.Errorf("invalid HOSTKIT_MAIL_MTA_STS_ID")
		}
		records = append(records, dnsprovider.Record{Type: "TXT", Name: "_mta-sts." + domain, Content: "v=STSv1; id=" + id})
	}
	rua, err = reportURI("HOSTKIT_MAIL_TLS_RPT_RUA")
	if err != nil {
		return nil, err
	}
	if rua != "" {
		records = append(records, dnsprovider.Record{Type: "TXT", Name: "_smtp._tls." + domain, Content: "v=TLSRPTv1" + rua})
	}
	for _, record := range records {
		if len(record.Name) > 253 {
			return nil, fmt.Errorf("mail DNS name exceeds 253 bytes")
		}
	}
	return records, nil
}

type mailRecordCheck struct {
	dnsprovider.Record
	Status string   `json:"status"`
	Actual []string `json:"actual"`
	Error  string   `json:"error,omitempty"`
}

type mailHostResolver interface {
	LookupMailHost(context.Context, string, string) ([]string, error)
}

func (r upstreamDomainResolver) LookupMailHost(ctx context.Context, name, typ string) ([]string, error) {
	records, err := r.lookup(ctx, name, dns.StringToType[typ])
	if err != nil {
		return nil, err
	}
	var result []string
	for _, rr := range records {
		switch record := rr.(type) {
		case *dns.MX:
			result = append(result, fmt.Sprintf("%d %s", record.Preference, dnsprovider.CanonicalContent("MX", record.Mx)))
		case *dns.CNAME:
			result = append(result, dnsprovider.CanonicalContent("CNAME", record.Target))
		}
	}
	return result, nil
}

func checkMailRecord(ctx context.Context, resolvers []domainResolver, record dnsprovider.Record) mailRecordCheck {
	check := mailRecordCheck{Record: record, Status: "missing", Actual: []string{}}
	want := dnsprovider.CanonicalContent(record.Type, record.Content)
	if record.Type == "MX" {
		want = fmt.Sprintf("%d %s", record.Priority, want)
	}
	if len(resolvers) == 0 {
		check.Error = "no configured DNS resolvers"
		check.Status = "mismatch"
		return check
	}
	matches := 0
	hasRelevant := false
	for _, resolver := range resolvers {
		var actual []string
		var err error
		switch {
		case record.Type == "TXT":
			actual, err = resolver.LookupTXT(ctx, record.Name)
		default:
			if host, ok := resolver.(mailHostResolver); ok {
				actual, err = host.LookupMailHost(ctx, record.Name, record.Type)
			} else {
				err = fmt.Errorf("resolver lacks %s support", record.Type)
			}
		}
		if errors.Is(err, errDNSNameMissing) {
			continue
		}
		if err != nil {
			check.Error = err.Error()
			continue
		}
		for _, value := range actual {
			if !slices.Contains(check.Actual, value) {
				check.Actual = append(check.Actual, value)
			}
		}
		if record.Type == "TXT" {
			actual = slices.DeleteFunc(slices.Clone(actual), func(value string) bool {
				return dnsprovider.TXTVersion(value) != dnsprovider.TXTVersion(want)
			})
		}
		hasRelevant = hasRelevant || len(actual) != 0
		if len(actual) == 1 && actual[0] == want {
			matches++
		}
	}
	slices.Sort(check.Actual)
	if matches == len(resolvers) {
		check.Status = "ok"
	} else if hasRelevant || check.Error != "" {
		check.Status = "mismatch"
	}
	return check
}

func (s *Server) handleMailDNS(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.requireMailcowFeature(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, err := mailQueryID(r, "domain_id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	var req struct{ Publish bool }
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	domain, err := s.store.MailcowDomains().ByID(r.Context(), id)
	if err != nil || domain.TenantID != *tenantID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mail domain not found"})
		return
	}
	if !domain.MailcowActive {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "mail domain provisioning is pending"})
		return
	}
	if req.Publish && domain.DNSProvider != "cloudflare" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "publish records at your DNS provider"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 26*time.Second)
	defer cancel()
	if err := s.requireMailOwnership(ctx, domain, false); writeQuotaError(w, err, "cannot check domain ownership") {
		return
	}

	host, err := normalizeHostname(os.Getenv("HOSTKIT_MAIL_HOST"))
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "invalid HOSTKIT_MAIL_HOST"})
		return
	}
	client, tenant, err := s.tenantMailAgent(ctx, domain.TenantID)
	var dkim struct {
		Selector string `json:"dkim_selector"`
		TXT      string `json:"dkim_txt"`
	}
	if err == nil {
		err = callMailAgent(ctx, client, tenant.SystemID, "mailcow_dkim", map[string]any{"domain": domain.DomainName, "domain_id": domain.ID}, &dkim)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "DKIM unavailable: " + err.Error()})
		return
	}
	expected, err := expectedMailRecords(domain.DomainName, host, dkim.Selector, dkim.TXT)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	var publishErrors []string
	if req.Publish {
		publishCtx, cancelPublish := context.WithTimeout(ctx, 18*time.Second)
		err := s.store.WithDatabaseTransaction(publishCtx, domain.TenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, domain.TenantID); err != nil {
				return err
			}
			current, err := s.store.MailcowDomains().ByDomainName(ctx, domain.DomainName)
			if err != nil {
				return err
			}
			if current.ID != domain.ID || current.TenantID != domain.TenantID || current.DNSProvider != "cloudflare" || !current.MailcowActive {
				return sql.ErrNoRows
			}
			if err := s.requireMailOwnership(ctx, current, false); err != nil {
				return err
			}
			publishErrors = s.publishMailRecords(ctx, current, expected)
			return nil
		})
		cancelPublish()
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "The customer or DNS settings changed. Review before publishing."})
			return
		}
	}
	manual := dnsprovider.Manual{Records: expected}
	expected, _ = manual.ListRecords(ctx, domain.DomainName)
	status := make([]mailRecordCheck, len(expected))
	done := make(chan struct{}, len(expected))
	for i, record := range expected {
		go func() { status[i] = checkMailRecord(ctx, s.domainDNS.resolvers, record); done <- struct{}{} }()
	}
	for range expected {
		<-done
	}
	writeJSON(w, http.StatusOK, map[string]any{"records": status, "publish_errors": publishErrors})
}

func (s *Server) publishMailRecords(ctx context.Context, domain repository.MailcowDomain, records []dnsprovider.Record) []string {
	token := os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN")
	if domain.DNSToken != "" {
		plaintext, err := s.cfg.JobSecrets.Open(domain.DNSToken, mailTokenAAD(domain))
		if err != nil {
			return []string{"could not decrypt domain DNS token"}
		}
		token = string(plaintext)
	}
	if token == "" {
		return []string{"Cloudflare API token is missing"}
	}
	var provider dnsprovider.Provider = dnsprovider.NewCloudflare(token)
	results := make(chan string, len(records))
	for _, record := range records {
		go func() {
			if err := provider.UpsertRecord(ctx, domain.DomainName, record); err != nil {
				results <- fmt.Sprintf("%s %s: %v", record.Type, record.Name, err)
				return
			}
			results <- ""
		}()
	}
	var failures []string
	for range records {
		if failure := <-results; failure != "" {
			failures = append(failures, failure)
		}
	}
	slices.Sort(failures)
	return failures
}

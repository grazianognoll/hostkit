package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/miekg/dns"
)

var dnsRecordLabel = regexp.MustCompile(`^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?$`)
var dnsCAATag = regexp.MustCompile(`^[a-zA-Z0-9]{1,15}$`)

func mutableDNSName(zone string, record dnsprovider.Record) bool {
	switch record.Type {
	case "A", "AAAA", "CNAME", "TXT", "MX", "SRV", "CAA":
	default:
		return false
	}
	name := strings.ToLower(strings.TrimSuffix(record.Name, "."))
	if len(name) > 253 || (name != zone && !strings.HasSuffix(name, "."+zone)) || dnsprovider.MailManaged(record) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !dnsRecordLabel.MatchString(label) || strings.HasPrefix(label, "_hostkit-challenge") {
			return false
		}
		switch label {
		case "_domainkey", "_dmarc", "_mta-sts", "_smtp", "autoconfig", "autodiscover":
			return false
		}
	}
	return record.Type != "TXT" || dnsprovider.TXTVersion(dnsprovider.CanonicalContent("TXT", record.Content)) != "v=spf1"
}

func validateZoneRecord(zone string, record *dnsprovider.Record) bool {
	record.Name = strings.ToLower(strings.TrimSuffix(record.Name, "."))
	if record.Name == "@" {
		record.Name = zone
	}
	if !mutableDNSName(zone, *record) || record.TTL < 60 || record.TTL > 86400 ||
		record.Content == "" || len(record.Content) > 2048 || strings.IndexFunc(record.Content, unicode.IsControl) >= 0 ||
		(record.Priority != 0 && record.Type != "MX") {
		return false
	}
	switch record.Type {
	case "A", "AAAA":
		ip, err := netip.ParseAddr(record.Content)
		if err != nil || ip.Zone() != "" || ip.Is4In6() || (record.Type == "A") != ip.Is4() {
			return false
		}
		record.Content = ip.String()
	case "CNAME", "MX":
		hostname, err := normalizeHostname(strings.TrimSuffix(record.Content, "."))
		if err != nil || record.Content != strings.TrimSpace(record.Content) || (record.Type == "CNAME" && record.Name == hostname) {
			return false
		}
		record.Content = hostname
	case "TXT":
		return len(record.Content) <= 255
	case "SRV", "CAA":
		rr, err := dns.NewRR(fmt.Sprintf("%s %d IN %s %s", record.Name, record.TTL, record.Type, record.Content))
		if err != nil || rr == nil {
			return false
		}
		switch value := rr.(type) {
		case *dns.SRV:
			target, err := normalizeHostname(strings.TrimSuffix(value.Target, "."))
			if err != nil {
				return false
			}
			record.Data = map[string]any{"priority": value.Priority, "weight": value.Weight, "port": value.Port, "target": target}
			record.Content = fmt.Sprintf("%d %d %d %s", value.Priority, value.Weight, value.Port, target)
		case *dns.CAA:
			if !dnsCAATag.MatchString(value.Tag) || value.Value == "" || len(value.Value) > 255 || strings.IndexFunc(value.Value, unicode.IsControl) >= 0 {
				return false
			}
			record.Data = map[string]any{"flags": value.Flag, "tag": value.Tag, "value": value.Value}
			record.Content = fmt.Sprintf("%d %s %s", value.Flag, value.Tag, strconv.Quote(value.Value))
		default:
			return false
		}
	}
	return true
}

func (s *Server) zoneRecordAllowed(ctx context.Context, zone string, record dnsprovider.Record) error {
	if !mutableDNSName(zone, record) {
		return dnsprovider.ErrRecordNotFound
	}
	if record.Type == "MX" {
		_, err := s.store.MailcowDomains().ByDomainName(ctx, strings.ToLower(strings.TrimSuffix(record.Name, ".")))
		if err == nil {
			return dnsprovider.ErrRecordNotFound
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	return nil
}

func (s *Server) handleDNSZoneRecords(w http.ResponseWriter, r *http.Request) {
	zone, err := normalizeHostname(r.PathValue("domain"))
	id := r.PathValue("record")
	if err != nil || (id != "" && !dnsprovider.ValidRecordID(id)) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	tenantID := v1Tenant(r)
	repo := s.store.DNSZones()
	claim, err := repo.VerifiedClaim(ctx, tenantID, zone)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		w.WriteHeader(500)
		return
	}
	domain, err := s.store.MailcowDomains().ByDomainName(ctx, zone)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(500)
		return
	}
	var editor dnsprovider.ZoneEditor
	if err == nil {
		if domain.TenantID != tenantID {
			http.NotFound(w, r)
			return
		}
		if domain.DNSProvider == "cloudflare" {
			token, err := s.cfg.JobSecrets.Open(domain.DNSToken, mailTokenAAD(domain))
			if err != nil || len(token) == 0 {
				w.WriteHeader(503)
				return
			}
			editor = dnsprovider.NewCloudflare(string(token))
		}
	}
	check := func(record dnsprovider.Record) error { return s.zoneRecordAllowed(ctx, zone, record) }
	if r.Method == http.MethodGet {
		var records []dnsprovider.Record
		if editor == nil {
			records, err = s.manualDNSRecords(ctx, tenantID, claim)
		} else {
			records, err = editor.ListRecords(ctx, zone)
		}
		if err != nil {
			w.WriteHeader(502)
			return
		}
		visible := make([]dnsprovider.Record, 0, len(records))
		for _, record := range records {
			if err := check(record); errors.Is(err, dnsprovider.ErrRecordNotFound) {
				continue
			} else if err != nil {
				w.WriteHeader(500)
				return
			}
			record.Comment = ""
			visible = append(visible, record)
		}
		writeJSON(w, 200, map[string]any{"id": zone, "manual": editor == nil, "records": visible})
		return
	}
	var want *dnsprovider.Record
	if r.Method != http.MethodDelete {
		want = new(dnsprovider.Record)
		if decodeJSON(r, s.cfg.MaxBodyBytes, want) != nil || !validateZoneRecord(zone, want) {
			writeJSON(w, 400, map[string]string{"error": "invalid or protected DNS record"})
			return
		}
		if err := check(*want); err != nil {
			if errors.Is(err, dnsprovider.ErrRecordNotFound) {
				w.WriteHeader(400)
			} else {
				w.WriteHeader(500)
			}
			return
		}
	}

	var record dnsprovider.Record
	var previous *dnsprovider.Record
	if editor != nil {
		err = s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenantID); err != nil {
				return err
			}
			current, err := repo.VerifiedClaim(ctx, tenantID, zone)
			if err != nil {
				return err
			}
			if current != claim {
				return sql.ErrNoRows
			}
			settings, err := s.store.MailcowDomains().ByDomainName(ctx, zone)
			if err != nil {
				return err
			}
			if settings.TenantID != tenantID || settings.DNSProvider != "cloudflare" || settings.DNSToken != domain.DNSToken {
				return sql.ErrNoRows
			}
			record, err = editor.ChangeRecord(ctx, zone, id, want, func(record dnsprovider.Record) error {
				return s.zoneRecordAllowed(ctx, zone, record)
			})
			return err
		})
	} else {
		err = s.store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, tenantID); err != nil {
				return err
			}
			var err error
			record, err = s.changeManualDNS(ctx, tenantID, claim, id, want, func(existing dnsprovider.Record) error {
				previous = &existing
				return s.zoneRecordAllowed(ctx, zone, existing)
			})
			return err
		})
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, dnsprovider.ErrRecordNotFound) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, repository.ErrTenantDeletionConflict) {
		w.WriteHeader(409)
		return
	}
	if writeV1QuotaViolation(w, err) {
		return
	}
	if err != nil {
		if editor == nil {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(502)
		}
		return
	}
	record.Comment = ""
	output := map[string]any{"id": record.ID, "manual": editor == nil, "record": record}
	if editor == nil {
		if r.Method == http.MethodPatch {
			output["previous"] = previous
		}
		output["instruction"] = map[string]string{http.MethodPost: "publish", http.MethodPatch: "replace", http.MethodDelete: "remove"}[r.Method]
	}
	writeJSON(w, 200, output)
}

func (s *Server) manualDNSRecords(ctx context.Context, tenantID, claim int64) ([]dnsprovider.Record, error) {
	raw, err := s.store.DNSZones().ManualRecords(ctx, tenantID, claim)
	if err != nil {
		return nil, err
	}
	records := make([]dnsprovider.Record, 0, len(raw))
	for _, entry := range raw {
		var record dnsprovider.Record
		if json.Unmarshal(entry, &record) != nil {
			return nil, fmt.Errorf("invalid stored DNS record")
		}
		records = append(records, record)
	}
	return records, nil
}

func (s *Server) changeManualDNS(ctx context.Context, tenantID, claim int64, id string, want *dnsprovider.Record, check func(dnsprovider.Record) error) (dnsprovider.Record, error) {
	var current dnsprovider.Record
	repo := s.store.DNSZones()
	records, err := s.manualDNSRecords(ctx, tenantID, claim)
	if err != nil {
		return current, err
	}
	if id == "" {
		if len(records) >= 500 {
			return current, withQuota(409, "manual DNS record limit reached", 500, int64(len(records)))
		}
		var rawID [16]byte
		if _, err := rand.Read(rawID[:]); err != nil {
			return current, err
		}
		want.ID = hex.EncodeToString(rawID[:])
		raw, err := json.Marshal(want)
		if err != nil {
			return current, err
		}
		return *want, repo.CreateManualRecord(ctx, tenantID, claim, want.ID, raw)
	}
	for _, record := range records {
		if record.ID == id {
			current = record
			break
		}
	}
	if current.ID == "" {
		return current, dnsprovider.ErrRecordNotFound
	}
	if err := check(current); err != nil {
		return current, err
	}
	if want == nil {
		return current, repo.DeleteManualRecord(ctx, tenantID, claim, id)
	}
	want.ID = id
	raw, err := json.Marshal(want)
	if err != nil {
		return current, err
	}
	return *want, repo.UpdateManualRecord(ctx, tenantID, claim, id, raw)
}

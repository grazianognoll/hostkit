package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var (
	errCutoverScope    = errors.New("a completed import and verified HostKit hostname are required")
	errCutoverChanged  = errors.New("DNS changed since preview; review an updated diff")
	errCutoverProvider = errors.New("Cloudflare DNS is unavailable for this zone")
	errCutoverIPs      = errors.New("configure HOSTKIT_PUBLIC_IPS before cutover")
)

type CPanelDNSPreview struct {
	Zone           string                     `json:"zone"`
	Provider       string                     `json:"provider"`
	Current        []dnsprovider.Record       `json:"current"`
	Target         []dnsprovider.Record       `json:"target"`
	Changes        dnsprovider.CutoverChanges `json:"changes"`
	Conflicts      []dnsprovider.Record       `json:"conflicts"`
	Revision       string                     `json:"revision"`
	Warning        string                     `json:"warning,omitempty"`
	SnapshotStatus string                     `json:"snapshot_status,omitempty"`
}

type cutoverDNSProvider interface {
	ListRecords(context.Context, string) ([]dnsprovider.Record, error)
	ApplyCutover(context.Context, string, dnsprovider.CutoverChanges) error
}

type cutoverScope struct {
	tenant  int64
	claim   int64
	archive cpanel.Zone
	web     []string
	mail    repository.MailcowDomain
}

func (s *Server) loadCutoverScope(ctx context.Context, id, zone string) (cutoverScope, error) {
	var scope cutoverScope
	if normalized, err := normalizeHostname(zone); err != nil || normalized != zone || !cpanel.ValidID(id) {
		return scope, errCutoverScope
	}
	item, err := s.store.CPanelImports().ByID(ctx, id)
	if err != nil {
		return scope, err
	}
	if item.TenantID == nil || item.JobID == nil {
		return scope, errCutoverScope
	}
	job, err := s.store.Jobs().ByID(ctx, *item.JobID)
	if err != nil {
		return scope, err
	}
	if job.Status != repository.JobSucceeded || job.TenantID == nil || *job.TenantID != *item.TenantID {
		return scope, errCutoverScope
	}

	var plan cpanel.Plan
	if err := json.Unmarshal(item.Plan, &plan); err != nil {
		return scope, err
	}
	for _, archived := range plan.Zones {
		if archived.Name == zone {
			scope.archive = archived
			break
		}
	}
	if scope.archive.Name == "" {
		return scope, errCutoverScope
	}
	scope.tenant = *item.TenantID
	scope.claim, err = s.store.DNSZones().VerifiedClaim(ctx, scope.tenant, zone)
	if err != nil {
		return scope, err
	}

	// Only touch imported names that are still registered and verified for this tenant.
	scope.web = []string{zone}
	for _, domain := range plan.Domains {
		if domain.Name == zone || !strings.HasSuffix(domain.Name, "."+zone) {
			continue
		}
		if _, err := s.store.DNSZones().VerifiedClaim(ctx, scope.tenant, domain.Name); err != nil {
			return scope, err
		}
		scope.web = append(scope.web, domain.Name)
	}
	slices.Sort(scope.web)
	scope.web = slices.Compact(scope.web)
	scope.mail, err = s.store.MailcowDomains().ByDomainName(ctx, zone)
	if err == nil && scope.mail.TenantID != scope.tenant {
		return scope, errCutoverScope
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return scope, err
	}
	return scope, nil
}

func (s *Server) cutoverProvider(scope cutoverScope) (cutoverDNSProvider, error) {
	if scope.mail.DNSProvider != "cloudflare" {
		return nil, nil
	}
	token := os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN")
	if scope.mail.DNSToken != "" {
		raw, err := s.cfg.JobSecrets.Open(scope.mail.DNSToken, mailTokenAAD(scope.mail))
		if err != nil || len(raw) == 0 {
			return nil, errCutoverProvider
		}
		token = string(raw)
	}
	if token == "" {
		return nil, errCutoverProvider
	}
	return dnsprovider.NewCloudflare(token), nil
}

func (s *Server) cutoverMail(ctx context.Context, scope cutoverScope) ([]dnsprovider.Record, error) {
	if !scope.mail.MailcowActive {
		return nil, nil
	}
	if err := s.requireMailOwnership(ctx, scope.mail, false); err != nil {
		return nil, err
	}
	host, err := normalizeHostname(os.Getenv("HOSTKIT_MAIL_HOST"))
	if err != nil {
		return nil, errors.New("configure HOSTKIT_MAIL_HOST before mail cutover")
	}
	client, tenant, err := s.tenantMailAgent(ctx, scope.tenant)
	if err != nil {
		return nil, errors.New("mail agent unavailable")
	}
	var dkim struct {
		Selector string `json:"dkim_selector"`
		TXT      string `json:"dkim_txt"`
	}
	if err := callMailAgent(ctx, client, tenant.SystemID, "mailcow_dkim", map[string]any{"domain": scope.mail.DomainName, "domain_id": scope.mail.ID}, &dkim); err != nil {
		return nil, errors.New("could not get the current Mailcow DKIM record")
	}
	return expectedMailRecords(scope.mail.DomainName, host, dkim.Selector, dkim.TXT)
}

func targetCPanelDNS(archive cpanel.Zone, web []string, ips map[netip.Addr]bool, mail, current []dnsprovider.Record) []dnsprovider.Record {
	protected := make(map[string]bool)
	var target []dnsprovider.Record
	for _, record := range mail {
		protected[record.Name] = true
		record.TTL = 300
		target = append(target, record)
	}
	for _, name := range web {
		if !mutableDNSName(archive.Name, dnsprovider.Record{Name: name, Type: "A"}) || (name != archive.Name && (protected[name] || strings.EqualFold(name, os.Getenv("HOSTKIT_MAIL_HOST")))) {
			continue
		}
		for _, existing := range current {
			if name != archive.Name && existing.Type == "CNAME" && !existing.Proxied && existing.Name == name &&
				dnsprovider.CanonicalContent("CNAME", existing.Content) == archive.Name {
				target = append(target, dnsprovider.Record{Name: name, Type: "CNAME", Content: archive.Name, TTL: 300})
				protected[name] = true
				goto nextWebsite
			}
		}
		for ip := range ips {
			typ := "A"
			if ip.Is6() {
				typ = "AAAA"
			}
			target = append(target, dnsprovider.Record{Name: name, Type: typ, Content: ip.String(), TTL: 300})
		}
	nextWebsite:
	}
	for _, record := range archive.ManualRecords {
		if record.Type != "TXT" || (protected[record.Name] && record.Name != archive.Name) {
			continue
		}
		if record.TTL < 60 || record.TTL > 86400 {
			record.TTL = 300
		}
		if validateZoneRecord(archive.Name, &record) {
			switch dnsprovider.TXTVersion(record.Content) {
			case "v=dkim1", "v=dmarc1", "v=stsv1", "v=tlsrptv1":
				continue
			}
			target = append(target, dnsprovider.Record{Name: record.Name, Type: record.Type, Content: record.Content, TTL: record.TTL})
		}
	}
	sortDNSRecords(target)
	return slices.CompactFunc(target, func(a, b dnsprovider.Record) bool { return sameDNSValue(a, b) })
}

func dnsSortKey(record dnsprovider.Record) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%05d\x00%06d\x00%s", record.Name, record.Type, record.Content, record.Priority, record.TTL, record.ID)
}

func sortDNSRecords(records []dnsprovider.Record) {
	slices.SortFunc(records, func(a, b dnsprovider.Record) int { return strings.Compare(dnsSortKey(a), dnsSortKey(b)) })
}

func sameDNSValue(a, b dnsprovider.Record) bool {
	return a.Name == b.Name && a.Type == b.Type && a.Proxied == b.Proxied && a.Priority == b.Priority &&
		dnsprovider.CanonicalContent(a.Type, a.Content) == dnsprovider.CanonicalContent(b.Type, b.Content)
}

func diffCPanelDNS(current, target []dnsprovider.Record) (dnsprovider.CutoverChanges, []dnsprovider.Record) {
	changes := dnsprovider.CutoverChanges{Expected: current}
	var conflicts []dnsprovider.Record
	slots := make(map[string]bool)
	names := make(map[string]bool)
	for _, record := range target {
		slots[dnsprovider.CutoverSlot(record)] = true
		names[record.Name] = names[record.Name] || record.Type == "CNAME"
		if !slices.ContainsFunc(current, func(existing dnsprovider.Record) bool { return sameDNSValue(existing, record) }) {
			changes.Create = append(changes.Create, record)
		}
	}
	for _, record := range current {
		alias, desiredName := names[record.Name]
		if !slots[dnsprovider.CutoverSlot(record)] {
			if desiredName && (alias || record.Type == "CNAME") {
				conflicts = append(conflicts, record)
			}
			continue
		}
		if slices.ContainsFunc(target, func(want dnsprovider.Record) bool { return sameDNSValue(record, want) }) {
			changes.Keep = append(changes.Keep, record)
			continue
		}
		if !dnsprovider.MailManaged(record) {
			conflicts = append(conflicts, record)
			continue
		}
		changes.Delete = append(changes.Delete, record)
	}
	return changes, conflicts
}

func (s *Server) PreviewCPanelDNS(ctx context.Context, id, zone string) (CPanelDNSPreview, error) {
	scope, err := s.loadCutoverScope(ctx, id, zone)
	if err != nil {
		return CPanelDNSPreview{}, err
	}
	editor, err := s.cutoverProvider(scope)
	if err != nil {
		return CPanelDNSPreview{}, err
	}
	return s.previewCPanelDNS(ctx, id, scope, editor)
}

func (s *Server) previewCPanelDNS(ctx context.Context, id string, scope cutoverScope, editor cutoverDNSProvider) (CPanelDNSPreview, error) {
	zone := scope.archive.Name
	preview := CPanelDNSPreview{Zone: zone, Provider: "manual"}
	if editor != nil {
		preview.Provider = "cloudflare"
	}
	var err error
	preview.SnapshotStatus, _, err = s.store.CPanelImports().DNSCutover(ctx, id, zone)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return preview, err
	}
	unavailable := func(err error) (CPanelDNSPreview, error) {
		if preview.SnapshotStatus == "pending" || preview.SnapshotStatus == "published" {
			preview.Warning = "The cutover target is unavailable. The saved rollback snapshot can still be used."
			return preview, nil
		}
		return preview, err
	}
	if len(s.domainDNS.publicIPs) == 0 {
		return unavailable(errCutoverIPs)
	}

	if editor == nil {
		preview.Current, err = s.manualDNSRecords(ctx, scope.tenant, scope.claim)
	} else {
		preview.Current, err = editor.ListRecords(ctx, zone)
	}
	if err != nil {
		return preview, errCutoverProvider
	}
	for i := range preview.Current {
		preview.Current[i].Name = strings.ToLower(strings.TrimSuffix(preview.Current[i].Name, "."))
	}
	mail, err := s.cutoverMail(ctx, scope)
	if err != nil {
		return unavailable(err)
	}
	sortDNSRecords(preview.Current)
	preview.Target = targetCPanelDNS(scope.archive, scope.web, s.domainDNS.publicIPs, mail, preview.Current)
	check := s.cutoverDNSNameCheck(ctx, scope, preview.Current)
	filtered := preview.Target[:0]
	for _, record := range preview.Target {
		safe, err := check(record.Name)
		if err != nil {
			return preview, err
		}
		if !safe {
			if record.Type == "TXT" && mutableDNSName(zone, record) {
				continue
			}
			return preview, errCutoverScope
		}
		filtered = append(filtered, record)
	}
	preview.Target = filtered
	preview.Changes, preview.Conflicts = diffCPanelDNS(preview.Current, preview.Target)
	raw, err := json.Marshal(preview)
	if err != nil {
		return preview, err
	}
	digest := sha256.Sum256(raw)
	preview.Revision = hex.EncodeToString(digest[:])
	return preview, nil
}

func (s *Server) cutoverDNSNameCheck(ctx context.Context, scope cutoverScope, current []dnsprovider.Record) func(string) (bool, error) {
	zone := scope.archive.Name
	cache := make(map[string]bool)
	for _, record := range current {
		if record.Name != zone && record.Type == "NS" {
			cache[record.Name] = false
		}
	}
	return func(name string) (bool, error) {
		if name != zone && !strings.HasSuffix(name, "."+zone) {
			return false, nil
		}
		for name != zone {
			safe, checked := cache[name]
			if !checked {
				foreign, err := s.store.CPanelImports().ForeignDNSName(ctx, scope.tenant, name)
				if err != nil {
					return false, err
				}
				safe = !foreign
				cache[name] = safe
			}
			if !safe {
				return false, nil
			}
			_, name, _ = strings.Cut(name, ".")
		}
		return true, nil
	}
}

type cutoverSnapshot struct {
	Operation string               `json:"operation"`
	Before    []dnsprovider.Record `json:"before"`
	After     []dnsprovider.Record `json:"after"`
	Retained  []dnsprovider.Record `json:"retained"`
}

func (snapshot cutoverSnapshot) slots() map[string]bool {
	slots := make(map[string]bool)
	for _, records := range [][]dnsprovider.Record{snapshot.Before, snapshot.After} {
		for _, record := range records {
			slots[dnsprovider.CutoverSlot(record)] = true
		}
	}
	return slots
}

func snapshotChanges(preview CPanelDNSPreview) cutoverSnapshot {
	snapshot := cutoverSnapshot{Operation: rand.Text(), Before: preview.Changes.Delete, After: preview.Changes.Create}
	slots := snapshot.slots()
	for _, record := range preview.Current {
		if slots[dnsprovider.CutoverSlot(record)] && !slices.ContainsFunc(snapshot.Before, func(before dnsprovider.Record) bool { return before.ID == record.ID }) {
			snapshot.Retained = append(snapshot.Retained, record)
		}
	}
	return snapshot
}

func rollbackChanges(current []dnsprovider.Record, snapshot cutoverSnapshot) (dnsprovider.CutoverChanges, error) {
	changes := dnsprovider.CutoverChanges{Expected: current, Keep: snapshot.Retained}
	slots := snapshot.slots()
	exact := func(a, b dnsprovider.Record) bool { return sameDNSValue(a, b) && a.TTL == b.TTL }
	for _, record := range current {
		if !slots[dnsprovider.CutoverSlot(record)] {
			continue
		}
		if slices.ContainsFunc(snapshot.Retained, func(before dnsprovider.Record) bool { return sameDNSRecord(before, record) }) {
			continue
		}
		if !dnsprovider.MailManaged(record) {
			return changes, errCutoverChanged
		}
		if slices.ContainsFunc(snapshot.Before, func(before dnsprovider.Record) bool { return exact(before, record) }) {
			continue
		}
		if !slices.ContainsFunc(snapshot.After, func(after dnsprovider.Record) bool { return exact(after, record) }) ||
			(snapshot.Operation != "" && !slices.Contains(record.Tags, cutoverTag(snapshot.Operation))) {
			return changes, errCutoverChanged
		}
		changes.Delete = append(changes.Delete, record)
	}
	for _, before := range snapshot.Before {
		if !slices.ContainsFunc(current, func(record dnsprovider.Record) bool { return exact(before, record) && dnsprovider.MailManaged(record) }) {
			changes.Create = append(changes.Create, before)
		}
	}
	return changes, nil
}

func sameCutoverScope(a, b cutoverScope) bool {
	return a.tenant == b.tenant && a.claim == b.claim && slices.Equal(a.web, b.web) &&
		a.mail.ID == b.mail.ID && a.mail.MailcowActive == b.mail.MailcowActive &&
		a.mail.DNSProvider == b.mail.DNSProvider && a.mail.DNSToken == b.mail.DNSToken
}

func (s *Server) handleCPanelDNS(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && !recentCPanelAdmin(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	id, zone := r.PathValue("import"), r.PathValue("zone")
	if r.Method == http.MethodGet {
		preview, err := s.PreviewCPanelDNS(ctx, id, zone)
		if err != nil {
			writeCutoverError(w, err)
			return
		}
		writeJSON(w, 200, preview)
		return
	}
	p := principalFromContext(ctx)
	var input struct {
		Publish  bool   `json:"confirm_publish_dns"`
		Rollback bool   `json:"confirm_rollback_dns"`
		LowerTTL int    `json:"lower_ttl"`
		Revision string `json:"revision"`
	}
	if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil ||
		(input.Publish && input.Rollback) || (input.LowerTTL != 0 && (input.Publish || input.Rollback || input.LowerTTL < 60 || input.LowerTTL > 300)) ||
		(!input.Publish && !input.Rollback && input.LowerTTL == 0) {
		writeJSON(w, 400, map[string]string{"error": "choose exactly one confirmed DNS operation"})
		return
	}
	scope, err := s.loadCutoverScope(ctx, id, zone)
	if err != nil {
		writeCutoverError(w, err)
		return
	}
	setAuditTenant(ctx, &scope.tenant)
	editor, err := s.cutoverProvider(scope)
	if err != nil || editor == nil {
		writeCutoverError(w, errCutoverProvider)
		return
	}

	var preview CPanelDNSPreview
	if !input.Rollback {
		preview, err = s.previewCPanelDNS(ctx, id, scope, editor)
		if err != nil {
			writeCutoverError(w, err)
			return
		}
		if preview.Revision == "" || preview.Revision != input.Revision {
			writeCutoverError(w, errCutoverChanged)
			return
		}
	}
	var reserved cutoverSnapshot
	if input.Publish {
		if len(preview.Conflicts) > 0 {
			writeCutoverError(w, dnsprovider.ErrUnmanagedConflict)
			return
		}
		if len(preview.Changes.Create)+len(preview.Changes.Delete) == 0 {
			writeJSON(w, 409, map[string]string{"error": "the target records are already present"})
			return
		}
		reserved = snapshotChanges(preview)
		data, err := json.Marshal(reserved)
		if err != nil {
			writeCutoverError(w, err)
			return
		}
		// Commit the snapshot before any provider writes. It survives a lost
		// provider response or API restart.
		err = s.store.WithDatabaseTransaction(ctx, scope.tenant, func(ctx context.Context) error {
			latest, err := s.loadCutoverScope(ctx, id, zone)
			if err != nil {
				return err
			}
			if !sameCutoverScope(latest, scope) {
				return errCutoverChanged
			}
			if err := s.store.CPanelImports().ReserveDNSCutover(ctx, id, zone, data); err != nil {
				return err
			}
			return s.audit(ctx, &p.User, "admin.cpanel.dns.snapshot", zone, "success", "{}")
		})
		if err != nil {
			writeCutoverError(w, err)
			return
		}
	}

	applied := dnsprovider.CutoverChanges{}
	err = s.store.WithDatabaseTransaction(ctx, scope.tenant, func(ctx context.Context) error {
		if err := s.requireTenantMutation(ctx, scope.tenant); err != nil {
			return errCutoverScope
		}
		latest, err := s.loadCutoverScope(ctx, id, zone)
		if err != nil {
			return err
		}
		if !sameCutoverScope(latest, scope) {
			return errCutoverChanged
		}
		status, raw, err := s.store.CPanelImports().DNSCutover(ctx, id, zone)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		action := "lower_ttl"
		nextStatus := ""
		switch {
		case input.Publish:
			var pending cutoverSnapshot
			if status != "pending" || json.Unmarshal(raw, &pending) != nil || pending.Operation != reserved.Operation {
				return errCutoverChanged
			}
			check := s.cutoverDNSNameCheck(ctx, latest, preview.Current)
			if err := checkCutoverRecords(check, preview.Changes.Create, preview.Changes.Delete); err != nil {
				return err
			}
			applied = preview.Changes
			for i := range applied.Create {
				applied.Create[i].Tags = []string{cutoverTag(reserved.Operation)}
			}
			action, nextStatus = "publish", "published"
		case input.Rollback:
			if status != "pending" && status != "published" {
				return errCutoverChanged
			}
			var snapshot cutoverSnapshot
			if json.Unmarshal(raw, &snapshot) != nil {
				return errCutoverChanged
			}
			current, err := editor.ListRecords(ctx, zone)
			if err != nil {
				return errCutoverProvider
			}
			check := s.cutoverDNSNameCheck(ctx, latest, current)
			if err := checkCutoverRecords(check, snapshot.Before, snapshot.After); err != nil {
				return err
			}
			applied, err = rollbackChanges(current, snapshot)
			if err != nil {
				return err
			}
			action, nextStatus = "rollback", "rolled_back"
		default:
			if status != preview.SnapshotStatus || status == "pending" {
				return errCutoverChanged
			}
			check := s.cutoverDNSNameCheck(ctx, latest, preview.Current)
			if err := checkCutoverRecords(check, preview.Changes.Delete); err != nil {
				return err
			}
			applied.Expected = preview.Current
			for _, record := range preview.Changes.Delete {
				if !record.Proxied && record.TTL > input.LowerTTL {
					applied.TTL = append(applied.TTL, dnsprovider.CutoverTTL{Before: record, TTL: input.LowerTTL})
				}
			}
		}
		if err := editor.ApplyCutover(ctx, zone, applied); err != nil {
			if errors.Is(err, dnsprovider.ErrUnmanagedConflict) {
				return err
			}
			return errCutoverProvider
		}
		if nextStatus != "" {
			if err := s.store.CPanelImports().FinishDNSCutover(ctx, id, zone, status, nextStatus); err != nil {
				return err
			}
		}
		return s.audit(ctx, &p.User, "admin.cpanel.dns."+action, zone, "success", "{}")
	})
	if err != nil {
		writeCutoverError(w, err)
		return
	}
	wait := 0
	for _, record := range applied.TTL {
		wait = max(wait, record.Before.TTL)
	}
	writeJSON(w, 200, map[string]any{"changes": applied, "wait_seconds": wait})
}

func checkCutoverRecords(check func(string) (bool, error), groups ...[]dnsprovider.Record) error {
	for _, records := range groups {
		for _, record := range records {
			safe, err := check(record.Name)
			if err != nil {
				return err
			}
			if !safe {
				return errCutoverScope
			}
		}
	}
	return nil
}

func cutoverTag(operation string) string { return "hostkit-cutover:" + strings.ToLower(operation) }

func sameDNSRecord(a, b dnsprovider.Record) bool {
	return sameDNSValue(a, b) && a.ID == b.ID && a.TTL == b.TTL && a.Comment == b.Comment && slices.Equal(a.Tags, b.Tags)
}

func writeCutoverError(w http.ResponseWriter, err error) {
	status, message := 409, "could not complete DNS cutover; refresh the preview"
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, errCutoverScope):
		status, message = 404, errCutoverScope.Error()
	case errors.Is(err, errCutoverIPs), errors.Is(err, errCutoverProvider):
		status, message = 503, err.Error()
	case errors.Is(err, errCutoverChanged), errors.Is(err, dnsprovider.ErrUnmanagedConflict):
		message = err.Error()
	}
	writeJSON(w, status, map[string]string{"error": message})
}

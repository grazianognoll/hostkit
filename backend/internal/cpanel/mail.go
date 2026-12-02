package cpanel

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var ErrMailLimits = errors.New("cPanel mail inventory exceeds the selected HostKit plan limits")

// MailDomains returns the deterministic restore order for mail reservations.
func (p Plan) MailDomains() []string {
	domains := make(map[string]bool)
	for _, box := range p.Mailboxes {
		_, domain, _ := strings.Cut(box.Address, "@")
		domains[domain] = true
	}
	for _, rule := range p.Forwarders {
		_, domain, _ := strings.Cut(rule.Source, "@")
		domains[domain] = true
	}
	return slices.Sorted(maps.Keys(domains))
}

func (p Plan) RestoreSteps() int {
	steps := 0
	if p.RestoreMySQL {
		steps += len(p.Databases) + len(p.DatabaseUsers)
	}
	if p.RestoreMail {
		steps += len(p.Mailboxes) + 2*len(p.MailDomains())
	}
	if p.RestoreCron {
		steps++
	}
	return steps + len(p.TLSCandidates())
}

func (p Plan) forwardRules(domain string) map[string][]string {
	rules := make(map[string][]string)
	for _, box := range p.Mailboxes {
		if _, host, _ := strings.Cut(box.Address, "@"); host == domain {
			// Keep mail addressed to the old local part deliverable after
			// migrating the login to its tenant-scoped address.
			rules[box.Address] = []string{p.MailboxMapping[box.Address]}
		}
	}
	for _, rule := range p.Forwarders {
		if _, host, _ := strings.Cut(rule.Source, "@"); host != domain {
			continue
		}
		target := rule.Destination
		if mapped := p.MailboxMapping[target]; mapped != "" {
			target = mapped
		}
		if target != rule.Source && !slices.Contains(rules[rule.Source], target) {
			rules[rule.Source] = append(rules[rule.Source], target)
		}
	}
	return rules
}

func reserveMail(ctx context.Context, store repository.Store, tenant repository.Tenant, plan Plan, limits repository.Limits) error {
	if len(plan.Mailboxes) > limits.Get("max_mailboxes") {
		return ErrMailLimits
	}
	for _, domain := range plan.MailDomains() {
		if hostname(domain) != domain || domain == "" {
			return ErrConflict
		}
		rules := plan.forwardRules(domain)
		boxes := make([]Mailbox, 0)
		localNames := make(map[string]bool)
		for _, box := range plan.Mailboxes {
			_, host, _ := strings.Cut(box.Address, "@")
			if host != domain {
				continue
			}
			localNames[plan.MailboxMapping[box.Address]] = true
			boxes = append(boxes, box)
		}
		maxBoxes, maxAliases := limits.Get("mailcow_mailboxes"), limits.Get("mailcow_aliases")
		quota, maxBoxQuota := limits.Get("mailcow_quota_mb"), limits.Get("mailcow_mailbox_quota_mb")
		if maxBoxes < 1 || maxBoxQuota < 1 || quota < max(1, len(boxes)) || len(boxes) > maxBoxes || len(rules) > maxAliases {
			return ErrMailLimits
		}
		row, err := store.MailcowDomains().Create(ctx, repository.MailcowDomain{
			TenantID: tenant.ID, DomainName: domain, DNSProvider: "manual", OwnershipOverride: true,
			MaxMailboxes: maxBoxes, MaxAliases: maxAliases, QuotaMB: quota,
		})
		if err != nil {
			return err
		}
		for _, box := range boxes {
			local, _, _ := strings.Cut(plan.MailboxMapping[box.Address], "@")
			if _, err := store.MailcowMailboxes().Create(ctx, repository.MailcowMailbox{
				TenantID: tenant.ID, MailcowDomainID: row.ID, LocalPart: local, Active: true,
				QuotaMB: min(256, maxBoxQuota, quota/len(boxes)),
			}); err != nil {
				return err
			}
		}
		for _, source := range slices.Sorted(maps.Keys(rules)) {
			local, host, _ := strings.Cut(source, "@")
			targets := rules[source]
			if address(local, host) != source || strings.HasPrefix(local, "-") || localNames[source] || len(targets) > 50 {
				return fmt.Errorf("%w: invalid or conflicting mail forwarding rule", ErrConflict)
			}
			if _, err := store.EmailForwardRules().Create(ctx, repository.EmailForwardRule{
				TenantID: tenant.ID, Source: source, Destination: strings.Join(targets, ","), Enabled: true,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func maildirAddress(parts []string) string {
	if len(parts) < 5 || len(parts) > 7 || parts[0] != "homedir" || parts[1] != "mail" {
		return ""
	}
	candidate := parts[4:]
	if strings.HasPrefix(candidate[0], ".") {
		candidate = candidate[1:]
	}
	if len(candidate) < 1 || len(candidate) > 2 || candidate[0] != "cur" && candidate[0] != "new" {
		return ""
	}
	return address(parts[3], parts[2])
}

// mailDelivery identifies message files and shadow metadata without accepting
// Dovecot control state or a source symlink.
func mailDelivery(name string, mailboxes map[string]bool, domains map[string]bool) (string, bool) {
	parts := strings.Split(name, "/")
	if len(parts) == 4 && parts[0] == "homedir" && parts[1] == "etc" && parts[3] == "shadow" && domains[hostname(parts[2])] {
		return "mail/shadow/" + hostname(parts[2]), true
	}
	if len(parts) < 6 || len(parts) > 7 || parts[0] != "homedir" || parts[1] != "mail" {
		return "", false
	}
	addr := maildirAddress(parts)
	if addr == "" || !mailboxes[addr] {
		return "", false
	}
	if len(parts) == 7 && (!strings.HasPrefix(parts[4], ".") || len(parts[4]) < 2 || len(parts[4]) > 255) {
		return "", false
	}
	if kind := parts[len(parts)-2]; kind != "cur" && kind != "new" {
		return "", false
	}
	if file := parts[len(parts)-1]; strings.HasPrefix(file, ".") || len(file) > 255 {
		return "", false
	}
	local, domain, _ := strings.Cut(addr, "@")
	return strings.Join(append([]string{"mail", "messages", domain, local}, parts[4:]...), "/"), true
}

// ReadMailShadow returns the archived value for a single mailbox from the
// private delivery. Only a recognized compatible hash can cross to the agent.
func ReadMailShadow(tenant, id, address string) (string, error) {
	local, domain, ok := strings.Cut(address, "@")
	if !ok || !safeLocal.MatchString(local) || hostname(domain) != domain || domain == "" ||
		!validTenantID(tenant) || !ValidID(id) {
		return "", ErrStage
	}
	data, err := readRestoreMetadata(tenant, id, filepath.Join("mail/shadow", domain))
	if err != nil {
		return "", err
	}
	var hash string
	found := false
	for line := range strings.Lines(string(data)) {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) < 2 || strings.ToLower(fields[0]) != local {
			continue
		}
		if found && fields[1] != hash {
			return "", nil
		}
		hash, found = fields[1], true
	}
	switch passwordScheme(hash) {
	case "SHA512-CRYPT", "MD5-CRYPT", "BLF-CRYPT":
		return hash, nil
	default:
		return "", nil
	}
}

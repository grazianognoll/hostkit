package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

type MailBackend interface {
	AddDomain(context.Context, mailcow.AddDomainRequest) error
	GetDomain(context.Context, string) (map[string]any, error)
	EditDomain(context.Context, mailcow.EditDomainRequest) error
	DeleteDomain(context.Context, string) error
	AddMailbox(context.Context, mailcow.AddMailboxRequest) error
	EditMailbox(context.Context, mailcow.EditMailboxRequest) error
	DeleteMailbox(context.Context, string) error
	GetAliases(context.Context, string) ([]mailcow.Alias, error)
	AddAlias(context.Context, mailcow.AddAliasRequest) (int, error)
	EditAlias(context.Context, mailcow.EditAliasRequest) error
	DeleteAlias(context.Context, []string) error
	Health(context.Context, string) mailcow.Health
	EnsureDKIM(context.Context, string) (mailcow.DKIM, error)
	MailboxUsage(context.Context, string) (mailcow.MailboxUsage, error)
}

func (e *Executor) executeMail(ctx context.Context, action, tenant string, payload json.RawMessage) (string, error) {
	switch action {
	case ActionMailcowAddMailbox, ActionMailcowEditMailbox, ActionMailcowDeleteMailbox, ActionMailcowSyncAliases, ActionMailcowDKIM:
		var target struct {
			Domain   string            `json:"domain"`
			DomainID int64             `json:"domain_id"`
			Aliases  []json.RawMessage `json:"aliases"`
		}
		if err := json.Unmarshal(payload, &target); err != nil {
			return "", err
		}
		if action == ActionMailcowSyncAliases && target.Domain == "none" && len(target.Aliases) == 0 {
			return `{"managed_aliases":{}}`, nil
		}
		if _, err := e.ownedMailDomain(ctx, tenant, target.Domain, target.DomainID, false); err != nil {
			return "", err
		}

	}
	switch action {
	case ActionMailcowApplyPlanQuota:
		return e.mailcowApplyPlanQuota(ctx, tenant, payload)
	case ActionMailcowAddDomain:
		return e.mailcowAddDomain(ctx, tenant, payload)
	case ActionMailcowDeleteDomain:
		return e.mailcowDeleteDomain(ctx, tenant, payload)
	case ActionMailcowAddMailbox:
		return e.mailcowAddMailbox(ctx, payload)
	case ActionMailcowEditMailbox:
		return e.mailcowEditMailbox(ctx, payload)
	case ActionMailcowDeleteMailbox:
		return e.mailcowDeleteMailbox(ctx, payload)
	case ActionMailcowSyncAliases:
		return e.mailcowSyncAliases(ctx, payload)
	default:
		return e.inspectMail(ctx, action, tenant, payload)
	}
}

func (e *Executor) inspectMail(ctx context.Context, action, tenant string, payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		if action == ActionMailcowHealth {
			raw, _ := json.Marshal(mailcow.Health{Backend: mailBackendName(), Checks: map[string]string{"configuration": err.Error()}})
			return string(raw), nil
		}
		return "", err
	}
	var input struct {
		Domain   string `json:"domain"`
		Mailbox  string `json:"mailbox"`
		DomainID string `json:"domain_id"`
	}
	var result any
	var err error
	switch action {
	case ActionMailcowHealth:
		host := os.Getenv("HOSTKIT_MAIL_HOST")
		if validateHostname(host) != nil {
			raw, _ := json.Marshal(mailcow.Health{Backend: mailBackendName(), Checks: map[string]string{"configuration": "invalid HOSTKIT_MAIL_HOST"}})
			return string(raw), nil
		}
		result = e.mailcow.Health(ctx, host)
	case ActionMailcowDKIM:
		var target struct {
			Domain string `json:"domain"`
		}
		if err := json.Unmarshal(payload, &target); err != nil {
			return "", err
		}
		result, err = e.mailcow.EnsureDKIM(ctx, target.Domain)
		if err != nil {
			return "", err
		}
	case ActionMailcowUsage:
		if err := json.Unmarshal(payload, &input); err != nil {
			return "", err
		}
		if err := validateMailboxAddress(input.Mailbox); err != nil {
			return "", err
		}
		id, err := strconv.ParseInt(input.DomainID, 10, 64)
		if err != nil || id <= 0 {
			return "", fmt.Errorf("%w: mail usage requires a domain reservation", ErrScope)
		}
		if _, err := e.ownedMailDomain(ctx, tenant, input.Domain, id, false); err != nil {
			return "", err
		}

		usage, err := e.mailcow.MailboxUsage(ctx, input.Mailbox)
		if err != nil {
			return "", err
		}
		result = usage
	}
	if err != nil {
		return "", err
	}
	output, err := json.Marshal(result)
	return string(output), err
}

func (e *Executor) requireMailcow() error {
	if e.mailcow == nil {
		return fmt.Errorf("mail backend %q is unavailable or misconfigured", mailBackendName())
	}
	return nil
}

func (e *Executor) mailcowAddDomain(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Domain         string `json:"domain"`
		MaxMailboxes   int    `json:"max_mailboxes"`
		MaxAliases     int    `json:"max_aliases"`
		QuotaMB        int    `json:"quota_mb"`
		MailboxQuotaMB int    `json:"mailbox_quota_mb"`
		DomainID       int64  `json:"domain_id"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateHostname(req.Domain); err != nil {
		return "", err
	}
	if req.DomainID <= 0 || req.MaxMailboxes <= 0 || req.MaxAliases < 0 || req.QuotaMB <= 0 ||
		req.MailboxQuotaMB <= 0 || req.MailboxQuotaMB > req.QuotaMB {
		return "", fmt.Errorf("invalid domain reservation or quota")
	}
	description := inventoryDomainMarker(tenant, req.DomainID)
	existing, err := e.mailcow.GetDomain(ctx, req.Domain)
	if err != nil {
		return "", err
	}
	if existing == nil {
		return "", fmt.Errorf("invalid Mailcow domain response")
	}
	if len(existing) != 0 {
		if existing["description"] == description && existing["domain_name"] == req.Domain {
			return "mail domain already provisioned", nil
		}
		return "", fmt.Errorf("domain already exists in Mailcow")
	}
	err = e.mailcow.AddDomain(ctx, mailcow.AddDomainRequest{
		Domain: req.Domain, Description: description, MaxMailboxes: req.MaxMailboxes, MaxAliases: req.MaxAliases,
		DefQuota: min(256, req.MailboxQuotaMB), MaxQuota: req.MailboxQuotaMB, Quota: req.QuotaMB, Active: 1,
	})
	if err != nil {
		return "", fmt.Errorf("mailcow add domain: %w", err)
	}
	return fmt.Sprintf("mail domain %s added", req.Domain), nil
}

func (e *Executor) ownedMailDomain(ctx context.Context, tenant, domain string, id int64, allowMissing bool) (map[string]any, error) {
	if err := e.requireMailcow(); err != nil {
		return nil, err
	}
	if id <= 0 || validateHostname(domain) != nil {
		return nil, fmt.Errorf("%w: invalid mail domain reservation", ErrScope)
	}
	remote, err := e.mailcow.GetDomain(ctx, domain)
	if err != nil {
		return nil, err
	}
	if allowMissing && remote != nil && len(remote) == 0 {
		return remote, nil
	}
	if remote["domain_name"] != domain || remote["description"] != inventoryDomainMarker(tenant, id) {
		return nil, fmt.Errorf("%w: mail domain is outside the tenant reservation", ErrScope)
	}
	return remote, nil
}

func (e *Executor) mailcowDeleteDomain(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var req struct {
		Domain           string         `json:"domain"`
		DomainID         int64          `json:"domain_id"`
		ManagedAliases   map[string]int `json:"managed_aliases"`
		ManagedMailboxes []string       `json:"managed_mailboxes"`
		Force            bool           `json:"force"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	remote, err := e.ownedMailDomain(ctx, tenant, req.Domain, req.DomainID, true)
	if err != nil {
		return "", err
	}
	if len(remote) == 0 {
		return "mail domain already removed", nil
	}
	boxes, err := e.mailDomainDeletionInventory(ctx, req.Domain, remote, req.ManagedMailboxes, req.ManagedAliases, req.Force)
	if err != nil {
		return "", err
	}
	// Mailcow rejects deleting domains with existing mailboxes. Validate the
	// complete inventory before the first deletion. A retry lists live boxes again.
	for _, address := range boxes {
		if _, err := e.ownedMailDomain(ctx, tenant, req.Domain, req.DomainID, false); err != nil {
			return "", err
		}
		if err := e.mailcow.DeleteMailbox(ctx, address); err != nil {
			return "", fmt.Errorf("mailcow delete mailbox during domain removal: %w", err)
		}
	}
	if _, err := e.ownedMailDomain(ctx, tenant, req.Domain, req.DomainID, false); err != nil {
		return "", err
	}

	if err := e.mailcow.DeleteDomain(ctx, req.Domain); err != nil {
		return "", fmt.Errorf("mailcow delete domain: %w", err)
	}
	return fmt.Sprintf("mail domain %s deleted", req.Domain), nil
}

type mailDomainInventory interface {
	MailboxAddresses(context.Context, string) ([]string, error)
	HasAliasDomains(context.Context, string) (bool, error)
}

func (e *Executor) mailDomainDeletionInventory(ctx context.Context, domain string, remote map[string]any, managedMailboxes []string, managedAliases map[string]int, force bool) ([]string, error) {
	reader, ok := e.mailcow.(mailDomainInventory)
	if !ok {
		return nil, fmt.Errorf("Mailcow domain inventory unsupported")
	}
	boxes, err := reader.MailboxAddresses(ctx, domain)
	if err != nil {
		return nil, err
	}
	count, err := mailcowCount(remote["mboxes_in_domain"])
	if err != nil || len(boxes) != count {
		return nil, fmt.Errorf("Mailcow mailbox inventory does not match domain count")
	}
	owned := make(map[string]bool, len(managedMailboxes))
	for _, address := range managedMailboxes {
		owned[strings.ToLower(address)] = true
	}
	seen := make(map[string]bool, len(boxes))
	for i, address := range boxes {
		key := strings.ToLower(address)
		if validateMailboxAddress(key) != nil || !addressInDomain(key, domain, false) || seen[key] {
			return nil, fmt.Errorf("invalid Mailcow mailbox inventory")
		}
		if !force && !owned[key] {
			return nil, fmt.Errorf("mail domain has mailboxes managed outside HostKit")
		}
		seen[key] = true
		boxes[i] = key
	}
	if force {
		return boxes, nil
	}
	aliases, err := e.mailcow.GetAliases(ctx, domain)
	if err != nil {
		return nil, err
	}
	for _, alias := range aliases {
		if !addressInDomain(alias.Address, domain, true) || alias.ID <= 0 || managedAliases[strings.ToLower(alias.Address)] != alias.ID {
			return nil, fmt.Errorf("mail domain has aliases managed outside HostKit")
		}
	}
	hasAliases, err := reader.HasAliasDomains(ctx, domain)
	if err != nil {
		return nil, err
	}
	if hasAliases {
		return nil, fmt.Errorf("mail domain has alias domains managed outside HostKit")
	}
	count, err = mailcowCount(remote["aliases_in_domain"])
	if err != nil || len(aliases) != count {
		return nil, fmt.Errorf("Mailcow alias inventory does not match domain count")
	}
	return boxes, nil
}

func (e *Executor) mailcowAddMailbox(ctx context.Context, payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		RecreateOnly bool   `json:"recreate_only"`
		LocalPart    string `json:"local_part"`
		Domain       string `json:"domain"`
		Name         string `json:"name"`
		Password     string `json:"password"`
		QuotaMB      int    `json:"quota_mb"`
		Active       *bool  `json:"active"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if validateMailboxAddress(req.LocalPart+"@"+req.Domain) != nil || req.Password == "" || req.QuotaMB <= 0 {
		return "", fmt.Errorf("valid local part, password and quota are required")
	}
	active := 1
	if req.Active != nil && !*req.Active {
		active = 0
	}
	if req.RecreateOnly {
		reader, ok := e.mailcow.(mailInventoryReader)
		if !ok {
			return "", fmt.Errorf("mailbox inventory unavailable")
		}
		existing, err := reader.MailboxState(ctx, req.LocalPart+"@"+req.Domain)
		if err != nil || existing.Exists {
			return "", fmt.Errorf("mailbox absence could not be confirmed")
		}
	}
	if err := e.mailcow.AddMailbox(ctx, mailcow.AddMailboxRequest{
		LocalPart: req.LocalPart, Domain: req.Domain, Name: req.Name, Password: req.Password, Quota: req.QuotaMB, Active: active,
	}); err != nil {
		return "", fmt.Errorf("mailbox creation failed")
	}
	return fmt.Sprintf("mailbox %s@%s created", req.LocalPart, req.Domain), nil
}

func (e *Executor) mailcowEditMailbox(ctx context.Context, payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Password string `json:"password"`
		Mailbox  string `json:"mailbox"`
		Name     string `json:"name"`
		QuotaMB  *int   `json:"quota_mb"`
		Active   *bool  `json:"active"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateMailboxAddress(req.Mailbox); err != nil {
		return "", err
	}
	attr := map[string]any{}
	if req.Password != "" {
		if len(req.Password) < 8 || len(req.Password) > 1024 || strings.ContainsRune(req.Password, 0) {
			return "", fmt.Errorf("invalid mailbox password")
		}
		attr["password"], attr["password2"] = req.Password, req.Password
	}
	if req.Name != "" {
		attr["name"] = req.Name
	}
	if req.QuotaMB != nil {
		if *req.QuotaMB <= 0 {
			return "", fmt.Errorf("invalid mailbox quota")
		}
		attr["quota"] = *req.QuotaMB
	}
	if req.Active != nil {
		attr["active"] = 0
		if *req.Active {
			attr["active"] = 1
		}
	}
	if len(attr) == 0 {
		return "no changes", nil
	}
	if err := e.mailcow.EditMailbox(ctx, mailcow.EditMailboxRequest{Items: []string{req.Mailbox}, Attr: attr}); err != nil {
		if req.Password != "" {
			return "", fmt.Errorf("mailbox password reset failed")
		}
		return "", fmt.Errorf("mailcow edit mailbox: %w", err)
	}
	return fmt.Sprintf("mailbox %s updated", req.Mailbox), nil
}

func (e *Executor) mailcowDeleteMailbox(ctx context.Context, payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Mailbox string `json:"mailbox"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := validateMailboxAddress(req.Mailbox); err != nil {
		return "", err
	}
	if err := e.mailcow.DeleteMailbox(ctx, req.Mailbox); err != nil {
		return "", fmt.Errorf("mailcow delete mailbox: %w", err)
	}
	return fmt.Sprintf("mailbox %s deleted", req.Mailbox), nil
}

func (e *Executor) mailcowSyncAliases(ctx context.Context, payload json.RawMessage) (string, error) {
	var req struct {
		RecreateOnly   bool           `json:"recreate_only"`
		RecreateSource string         `json:"recreate_source"`
		Domain         string         `json:"domain"`
		Managed        map[string]int `json:"managed_aliases"`
		Aliases        []struct {
			Source      string `json:"source"`
			Destination string `json:"destination"`
			Active      bool   `json:"active"`
		} `json:"aliases"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	desired := make(map[string]mailcow.AddAliasRequest)
	for _, alias := range req.Aliases {
		for _, destination := range strings.Split(alias.Destination, ",") {
			if err := validateMailHostname(destination); err != nil {
				return "", err
			}
		}
		active := 0
		if alias.Active {
			active = 1
		}
		source := strings.ToLower(alias.Source)
		if _, duplicate := desired[source]; duplicate {
			return "", fmt.Errorf("duplicate alias source")
		}
		desired[source] = mailcow.AddAliasRequest{Address: source, GoTo: alias.Destination, Active: active}
	}
	ctx = context.WithValue(ctx, dmsAliasDomainKey{}, req.Domain)
	current, err := e.mailcow.GetAliases(ctx, req.Domain)
	if err != nil {
		return "", err
	}
	if req.RecreateOnly {
		want, ok := desired[req.RecreateSource]
		if !ok || req.Managed[req.RecreateSource] <= 0 || !addressInDomain(req.RecreateSource, req.Domain, true) {
			return "", fmt.Errorf("alias is outside the managed reservation")
		}
		for _, alias := range current {
			if strings.EqualFold(alias.Address, req.RecreateSource) {
				return "", fmt.Errorf("alias already exists")
			}
		}
		id, err := e.mailcow.AddAlias(ctx, want)
		if err != nil || id <= 0 {
			return "", fmt.Errorf("alias creation could not be confirmed")
		}
		output, err := json.Marshal(map[string]any{"managed_aliases": map[string]int{req.RecreateSource: id}})
		return string(output), err
	}
	_, dmsManaged := e.mailcow.(*dmsBackend)
	existing := make(map[string]mailcow.Alias)
	owned := make(map[string]int)
	var failures []string
	for _, alias := range current {
		if !addressInDomain(alias.Address, req.Domain, true) || alias.ID <= 0 {
			continue
		}
		source := strings.ToLower(alias.Address)
		if other, duplicate := existing[source]; duplicate && other.ID != alias.ID {
			return "", fmt.Errorf("ambiguous alias source in Mailcow")
		}
		existing[source] = alias
		if dmsManaged || req.Managed[source] == alias.ID {
			owned[source] = alias.ID
		}
	}
	for source, id := range owned {
		if _, keep := desired[source]; keep {
			continue
		}
		if err := e.mailcow.DeleteAlias(ctx, []string{strconv.Itoa(id)}); err != nil {
			failures = append(failures, fmt.Sprintf("delete %s: %v", source, err))
		} else {
			delete(owned, source)
		}
	}
	for source, want := range desired {
		if alias, found := existing[source]; found {
			if owned[source] != alias.ID {
				failures = append(failures, "alias already exists outside HostKit: "+source)
				continue
			}
			if alias.GoTo != want.GoTo || alias.Active != want.Active {
				err := e.mailcow.EditAlias(ctx, mailcow.EditAliasRequest{
					Items: []string{strconv.Itoa(alias.ID)},
					Attr:  map[string]any{"goto": want.GoTo, "active": want.Active},
				})
				if err != nil {
					failures = append(failures, fmt.Sprintf("edit %s: %v", source, err))
				}
			}
			continue
		}
		id, err := e.mailcow.AddAlias(ctx, want)
		if err != nil {
			failures = append(failures, fmt.Sprintf("add %s: %v", source, err))
		} else {
			owned[source] = id
		}
	}
	output, err := json.Marshal(map[string]any{"managed_aliases": owned, "errors": failures})
	return string(output), err
}

// Apply only quotas. Suspension and individual mailbox active flags are
// owned by their existing workflows.
func (e *Executor) mailcowApplyPlanQuota(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	if err := e.requireMailcow(); err != nil {
		return "", err
	}
	var req struct {
		Domain       string `json:"domain"`
		DomainID     int64  `json:"domain_id"`
		Mailbox      string `json:"mailbox"`
		Quota        int    `json:"quota_mb"`
		MailboxQuota int    `json:"mailbox_quota_mb"`
		MaxMailboxes int    `json:"max_mailboxes"`
		MaxAliases   int    `json:"max_aliases"`
		Phase        string `json:"phase"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return "", err
	}
	if validateHostname(req.Domain) != nil || req.DomainID < 1 || req.Quota < 1 || req.Quota > 2147483647 {
		return "", fmt.Errorf("invalid Mailcow quota target")
	}
	if req.Mailbox != "" && (!addressInDomain(req.Mailbox, req.Domain, false) || validateMailboxAddress(req.Mailbox) != nil) {
		return "", fmt.Errorf("%w: mailbox outside domain", ErrScope)
	}
	remote, err := e.ownedMailDomain(ctx, tenant, req.Domain, req.DomainID, false)
	if err != nil {
		return "", err
	}

	if req.Mailbox != "" {
		if req.Phase != "lower" && req.Phase != "raise" {
			return "", fmt.Errorf("invalid mailbox quota phase")
		}
		reader, ok := e.mailcow.(mailInventoryReader)
		if !ok {
			return "", fmt.Errorf("Mailcow mailbox inventory unsupported")
		}
		box, err := reader.MailboxState(ctx, req.Mailbox)
		if err != nil {
			return "", err
		}
		if !box.Exists {
			return "", fmt.Errorf("managed mailbox is missing")
		}
		quota := int64(req.Quota) * 1024 * 1024
		lower := box.Quota == 0 || quota < box.Quota
		if box.Quota == quota || (lower && req.Phase != "lower") || (!lower && req.Phase != "raise") {
			return "", nil
		}
		return "", e.mailcow.EditMailbox(ctx, mailcow.EditMailboxRequest{Items: []string{req.Mailbox}, Attr: map[string]any{"quota": req.Quota}})
	}
	if req.MailboxQuota < 1 || req.MailboxQuota > req.Quota || req.MaxMailboxes < 1 || req.MaxAliases < 0 {
		return "", fmt.Errorf("invalid Mailcow domain limits")
	}
	mailboxes, mailboxErr := mailcowCount(remote["mboxes_in_domain"])
	aliases, aliasErr := mailcowCount(remote["aliases_in_domain"])
	if mailboxErr != nil || aliasErr != nil {
		return "", fmt.Errorf("invalid Mailcow domain count")
	}
	return "", e.mailcow.EditDomain(ctx, mailcow.EditDomainRequest{Items: []string{req.Domain}, Attr: map[string]any{
		"quota": req.Quota, "maxquota": req.MailboxQuota, "defquota": min(256, req.MailboxQuota),
		"mailboxes": max(req.MaxMailboxes, mailboxes), "aliases": max(1, req.MaxAliases, aliases),
	}})
}

func mailcowCount(value any) (int, error) {
	n, err := strconv.ParseInt(fmt.Sprint(value), 10, 32)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid Mailcow count")
	}
	return int(n), nil
}

func mailBackendName() string {
	if name := os.Getenv("HOSTKIT_MAIL_BACKEND"); name != "" {
		return name
	}
	return "mailcow"
}

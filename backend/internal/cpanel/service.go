package cpanel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var ErrStore = errors.New("could not save cPanel import plan")

func Ingest(ctx context.Context, store repository.CPanelImports, actor *int64, input io.Reader) (repository.CPanelImport, error) {
	root, limits, err := Config()
	if err != nil {
		return repository.CPanelImport{}, err
	}
	id, plan, err := Stage(ctx, root, limits, input)
	if err != nil {
		return repository.CPanelImport{}, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = RemoveStage(root, id)
		}
	}()
	if err := AddConflicts(ctx, store, &plan); err != nil {
		return repository.CPanelImport{}, err
	}
	data, err := json.Marshal(plan)
	if err != nil || len(data) > 8<<20 {
		return repository.CPanelImport{}, ErrLimit
	}
	item := repository.CPanelImport{ID: id, Plan: data, Status: "planned"}
	if err := store.Create(ctx, item, actor); err != nil {
		return repository.CPanelImport{}, ErrStore
	}
	keep = true
	item, err = store.ByID(ctx, id)
	if err != nil {
		return repository.CPanelImport{}, ErrStore
	}
	return item, nil
}

func AddConflicts(ctx context.Context, store repository.CPanelImports, plan *Plan) error {
	names := make(map[string]bool)
	for _, domain := range plan.Domains {
		if err := checkHostname(ctx, store, plan, names, domain.Name); err != nil {
			return err
		}
	}
	for _, mailbox := range plan.Mailboxes {
		_, domain, _ := strings.Cut(mailbox.Address, "@")
		if err := checkHostname(ctx, store, plan, names, domain); err != nil {
			return err
		}
	}
	for _, rule := range plan.Forwarders {
		_, domain, _ := strings.Cut(rule.Source, "@")
		if err := checkHostname(ctx, store, plan, names, domain); err != nil {
			return err
		}
	}
	for _, group := range []struct {
		names []string
		max   int
	}{{plan.Databases, 46}, {plan.DatabaseUsers, 14}} {
		seen := make(map[string]string)
		for _, name := range group.names {
			mapped := DatabaseSuffix(plan.Account, name, group.max)
			if prior, exists := seen[mapped]; exists && prior != name {
				plan.Conflicts = append(plan.Conflicts, "Database name or user remapping collision: "+prior+" and "+name)
			}
			seen[mapped] = name
		}
	}
	mappedMail := make(map[string]string)
	for _, mailbox := range plan.Mailboxes {
		target := mailboxSuffix(mailbox.Address)
		if prior, exists := mappedMail[target]; exists && prior != mailbox.Address {
			plan.Conflicts = append(plan.Conflicts, "Mailbox remapping collision: "+prior+" and "+mailbox.Address)
		}
		mappedMail[target] = mailbox.Address
	}
	slices.Sort(plan.Conflicts)
	plan.Conflicts = slices.Compact(plan.Conflicts)
	return nil
}

func checkHostname(ctx context.Context, store repository.CPanelImports, plan *Plan, seen map[string]bool, hostname string) error {
	if seen[hostname] {
		return nil
	}
	seen[hostname] = true
	found, err := store.HostnameExists(ctx, hostname)
	if err != nil {
		return ErrStore
	}
	if found {
		plan.Conflicts = append(plan.Conflicts, "Hostname already managed by HostKit: "+hostname)
	}
	return nil
}

// DatabaseSuffix produces the suffix to which HostKit adds its generated tenant prefix.
func DatabaseSuffix(account, name string, maxLength int) string {
	name = strings.ToLower(name)
	if stripped, found := strings.CutPrefix(name, strings.ToLower(account)+"_"); found && stripped != "" {
		name = stripped
	}
	return name[:min(len(name), maxLength)]
}

func mailboxSuffix(address string) string {
	local, domain, _ := strings.Cut(address, "@")
	return strings.TrimSuffix(local[:min(len(local), 46)], ".") + "@" + domain
}

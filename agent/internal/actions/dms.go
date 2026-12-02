package actions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
	"golang.org/x/crypto/bcrypt"
)

var (
	_ MailBackend         = (*dmsBackend)(nil)
	_ mailDomainInventory = (*dmsBackend)(nil)
	_ mailInventoryReader = (*dmsBackend)(nil)
)

func dmsAddress(address string, catchAll bool) (string, error) {
	if len(address) > 254 || strings.HasPrefix(address, "-") {
		return "", fmt.Errorf("invalid DMS address")
	}
	if catchAll && strings.HasPrefix(address, "@") {
		return address[1:], validateHostname(address[1:])
	}
	_, domain, _ := strings.Cut(address, "@")
	return domain, validateMailboxAddress(address)
}

func dmsSingle(items []string) (string, error) {
	if len(items) != 1 {
		return "", fmt.Errorf("DMS requires a single mutation target")
	}
	return items[0], nil
}

func dmsConfiguredDomain(f dmsFiles, domain string) (bool, error) {
	for _, file := range []string{dmsAccounts, dmsAliases, dmsQuotas} {
		lines, err := f.lines(file)
		if err != nil {
			return false, err
		}
		for _, line := range lines {
			if addressInDomain(dmsLineKey(file, line), domain, true) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (d *dmsBackend) AddDomain(ctx context.Context, req mailcow.AddDomainRequest) error {
	if err := validateHostname(req.Domain); err != nil {
		return err
	}
	tenant, _ := ctx.Value(dmsTenantKey{}).(string)
	marker := "HostKit tenant " + tenant + " domain "
	if validateLinuxUser(tenant) != nil || !strings.HasPrefix(req.Description, marker) {
		return ErrScope
	}
	return d.withFiles(func(f dmsFiles) error {
		state, err := d.owned(ctx, f, req.Domain)
		if err != nil {
			return err
		}
		if state != nil {
			if state.Marker == req.Description {
				return nil
			}
			return ErrScope
		}
		exists, err := dmsConfiguredDomain(f, req.Domain)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("DMS domain already contains unmanaged configuration")
		}
		if _, err := os.Lstat(filepath.Join(d.data, req.Domain)); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("DMS domain already contains mail data or is inaccessible")
		}
		return f.save(req.Domain, &dmsDomain{
			Marker: req.Description, Active: req.Active == 1, Quota: req.Quota,
			MaxMailboxes: req.MaxMailboxes, MaxAliases: req.MaxAliases,
			Boxes: map[string]dmsMailbox{}, Aliases: map[string]dmsAlias{},
		})
	})
}

func (d *dmsBackend) GetDomain(ctx context.Context, domain string) (map[string]any, error) {
	out := map[string]any{}
	err := d.withFiles(func(f dmsFiles) error {
		state, err := d.owned(ctx, f, domain)
		if err != nil {
			return err
		}
		if state == nil {
			exists, err := dmsConfiguredDomain(f, domain)
			if exists {
				out["domain_name"] = domain
			}
			return err
		}
		boxes, aliases, err := dmsInventory(f, domain, state)
		if err != nil {
			return err
		}
		out = map[string]any{
			"domain_name": domain, "description": state.Marker, "active": fmt.Sprint(dmsFlag(state.Active)),
			"mboxes_in_domain": len(boxes), "aliases_in_domain": len(aliases),
			"max_num_mboxes_for_domain":  fmt.Sprint(state.MaxMailboxes),
			"max_num_aliases_for_domain": fmt.Sprint(state.MaxAliases),
			"max_quota_for_domain":       fmt.Sprint(int64(state.Quota) * 1024 * 1024),
		}
		return nil
	})
	return out, err
}

func dmsFlag(value bool) int {
	if value {
		return 1
	}
	return 0
}

func (d *dmsBackend) EditDomain(ctx context.Context, req mailcow.EditDomainRequest) error {
	domain, err := dmsSingle(req.Items)
	if err != nil {
		return err
	}
	return d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		var changes []dmsChange
		if flag, ok := req.Attr["active"].(int); ok && state.Active != (flag == 1) {
			active := flag == 1
			for address, box := range state.Boxes {
				changes = append(changes, dmsChange{dmsAccounts, address, dmsAccountLine(address, box, state.Active), dmsAccountLine(address, box, active)})
			}
			for address, alias := range state.Aliases {
				changes = append(changes, dmsChange{dmsAliases, address, dmsAliasLine(address, alias, state.Active), dmsAliasLine(address, alias, active)})
			}
			state.Active = active
		}
		for key, value := range map[string]*int{"quota": &state.Quota, "mailboxes": &state.MaxMailboxes, "aliases": &state.MaxAliases} {
			if limit, ok := req.Attr[key].(int); ok {
				*value = limit
			}
		}
		return d.commit(ctx, f, domain, state, changes...)
	})
}

func (d *dmsBackend) DeleteDomain(ctx context.Context, domain string) error {
	return d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		boxes, aliases, err := dmsInventory(f, domain, state)
		if err != nil {
			return err
		}
		if len(boxes) != 0 {
			return fmt.Errorf("DMS domain still contains mailboxes")
		}
		var changes []dmsChange
		for _, alias := range aliases {
			if alias.ID <= 0 {
				return fmt.Errorf("DMS domain still contains unmanaged aliases")
			}
			changes = append(changes, dmsChange{dmsAliases, alias.Address, dmsAliasLine(alias.Address, state.Aliases[alias.Address], state.Active), ""})
		}
		state.Deleting = true
		return d.commit(ctx, f, domain, state, changes...)
	})
}

func (d *dmsBackend) AddMailbox(ctx context.Context, req mailcow.AddMailboxRequest) error {
	address := req.LocalPart + "@" + req.Domain
	domain, err := dmsAddress(address, false)
	if err != nil {
		return err
	}
	if req.Quota < 1 || req.Quota > 2147483647 || len(req.Password) == 0 || len(req.Password) > 72 || strings.ContainsRune(req.Password, 0) {
		return fmt.Errorf("DMS requires a positive mailbox quota and a password of 1–72 bytes without NUL")
	}
	return d.addMailbox(ctx, req, domain, "")
}

func (d *dmsBackend) addMailbox(ctx context.Context, req mailcow.AddMailboxRequest, domain, hash string) error {
	address := req.LocalPart + "@" + domain
	return d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		if box, ok := state.Boxes[address]; ok {
			if hash != "" && box.Hash != hash || hash == "" &&
				bcrypt.CompareHashAndPassword([]byte(strings.TrimPrefix(box.Hash, "{BLF-CRYPT}")), []byte(req.Password)) != nil {
				return fmt.Errorf("DMS mailbox already exists")
			}
			return f.requireLine(dmsAccounts, address, dmsAccountLine(address, box, state.Active))
		}
		if _, exists := state.Aliases[address]; exists {
			return fmt.Errorf("address already reserved as a DMS alias")
		}
		if err := f.requireLine(dmsAliases, address, ""); err != nil {
			return err
		}
		if err := d.requireEmptyMailboxData(domain, req.LocalPart); err != nil {
			return err
		}
		if hash == "" {
			generated, err := bcrypt.GenerateFromPassword([]byte(req.Password), 12)
			if err != nil {
				return err
			}
			hash = "{BLF-CRYPT}" + string(generated)
		}
		box := dmsMailbox{Hash: hash, Active: req.Active == 1, Quota: req.Quota}
		state.Boxes[address] = box
		// Apply a provisional quota in userdb even if the change detector
		// observes this account before the quota CLI finishes.
		provisional := fmt.Sprintf("%s|%s|userdb_quota_storage_size=%dM", address, dmsLockedPassword, box.Quota)
		return d.commit(ctx, f, domain, state,
			dmsChange{dmsAccounts, address, "", provisional},
			dmsChange{dmsQuotas, address, "", dmsQuotaLine(address, box)},
			dmsChange{dmsAccounts, address, provisional, dmsAccountLine(address, box, state.Active)})
	})
}

func (d *dmsBackend) requireEmptyMailboxData(domain, local string) error {
	for _, path := range []string{filepath.Join(d.data, domain), filepath.Join(d.data, domain, local)} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() || path == filepath.Join(d.data, domain, local) {
			return fmt.Errorf("DMS mailbox data path already exists or is untrusted")
		}
	}
	return nil
}

func (d *dmsBackend) EditMailbox(ctx context.Context, req mailcow.EditMailboxRequest) error {
	address, err := dmsSingle(req.Items)
	if err != nil {
		return err
	}
	domain, err := dmsAddress(address, false)
	if err != nil {
		return err
	}
	return d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		before, exists := state.Boxes[address]
		if !exists {
			return fmt.Errorf("%w: DMS mailbox is unmanaged", ErrScope)
		}
		box := before
		if password, ok := req.Attr["password"].(string); ok {
			if len(password) < 8 || len(password) > 72 || strings.ContainsRune(password, 0) {
				return fmt.Errorf("invalid DMS password")
			}
			hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
			if err != nil {
				return err
			}
			box.Hash = "{BLF-CRYPT}" + string(hash)
		}
		if active, ok := req.Attr["active"].(int); ok {
			box.Active = active == 1
		}
		if quota, ok := req.Attr["quota"].(int); ok {
			if quota < 1 || quota > 2147483647 {
				return fmt.Errorf("invalid DMS mailbox quota")
			}
			box.Quota = quota
		}
		state.Boxes[address] = box
		return d.commit(ctx, f, domain, state,
			dmsChange{dmsAccounts, address, dmsAccountLine(address, before, state.Active), dmsAccountLine(address, box, state.Active)},
			dmsChange{dmsQuotas, address, dmsQuotaLine(address, before), dmsQuotaLine(address, box)})
	})
}

func (d *dmsBackend) DeleteMailbox(ctx context.Context, address string) error {
	domain, err := dmsAddress(address, false)
	if err != nil {
		return err
	}
	return d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		box, exists := state.Boxes[address]
		if !exists {
			return f.requireLine(dmsAccounts, address, "")
		}
		delete(state.Boxes, address)
		return d.commit(ctx, f, domain, state,
			dmsChange{dmsQuotas, address, dmsQuotaLine(address, box), ""},
			dmsChange{dmsAccounts, address, dmsAccountLine(address, box, state.Active), ""})
	})
}

func dmsDomainEntries(f dmsFiles, file, domain string) (map[string]string, error) {
	lines, err := f.lines(file)
	if err != nil {
		return nil, err
	}
	entries := make(map[string]string)
	for _, line := range lines {
		address := strings.ToLower(dmsLineKey(file, line))
		if !addressInDomain(address, domain, file == dmsAliases) {
			continue
		}
		if _, duplicate := entries[address]; duplicate {
			return nil, fmt.Errorf("duplicate DMS %s entry for %s", file, address)
		}
		entries[address] = line
	}
	return entries, nil
}

func dmsInventory(f dmsFiles, domain string, state *dmsDomain) ([]string, []mailcow.Alias, error) {
	accounts, err := dmsDomainEntries(f, dmsAccounts, domain)
	if err != nil {
		return nil, nil, err
	}
	for address, box := range state.Boxes {
		if accounts[address] != dmsAccountLine(address, box, state.Active) {
			return nil, nil, fmt.Errorf("%w: DMS account %s differs from HostKit ownership state", ErrScope, address)
		}
	}
	boxes := make([]string, 0, len(accounts))
	for address := range accounts {
		boxes = append(boxes, address)
	}
	sort.Strings(boxes)

	liveAliases, err := dmsDomainEntries(f, dmsAliases, domain)
	if err != nil {
		return nil, nil, err
	}
	aliases := make([]mailcow.Alias, 0, len(state.Aliases))
	for address, alias := range state.Aliases {
		if liveAliases[address] != dmsAliasLine(address, alias, state.Active) {
			return nil, nil, fmt.Errorf("%w: DMS alias %s differs from HostKit ownership state", ErrScope, address)
		}
		aliases = append(aliases, mailcow.Alias{ID: alias.ID, Address: address, GoTo: alias.To, Active: dmsFlag(alias.Active)})
	}
	for address := range liveAliases {
		if state.Aliases[address].ID == 0 {
			aliases = append(aliases, mailcow.Alias{Address: address})
		}
	}
	return boxes, aliases, nil
}

func (d *dmsBackend) MailboxAddresses(ctx context.Context, domain string) ([]string, error) {
	var boxes []string
	err := d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		var aliases []mailcow.Alias
		var err error
		boxes, aliases, err = dmsInventory(f, domain, state)
		if err != nil {
			return err
		}
		for _, address := range boxes {
			if state.Boxes[address].Hash == "" {
				return fmt.Errorf("%w: DMS domain has unmanaged mailboxes", ErrScope)
			}
		}
		for _, alias := range aliases {
			if alias.ID == 0 {
				return fmt.Errorf("%w: DMS domain has unmanaged aliases", ErrScope)
			}
		}
		return nil
	})
	return boxes, err
}

func (d *dmsBackend) HasAliasDomains(ctx context.Context, domain string) (bool, error) {
	return false, d.withDomain(ctx, domain, func(dmsFiles, *dmsDomain) error { return nil })
}

func (d *dmsBackend) GetAliases(ctx context.Context, domain string) ([]mailcow.Alias, error) {
	var aliases []mailcow.Alias
	err := d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		var err error
		_, aliases, err = dmsInventory(f, domain, state)
		return err
	})
	return aliases, err
}

type dmsAliasDomainKey struct{}

func validateDMSDestinations(destinations string) error {
	for _, address := range strings.Split(destinations, ",") {
		if _, err := dmsAddress(address, false); err != nil {
			return err
		}
	}
	return nil
}

func (d *dmsBackend) AddAlias(ctx context.Context, req mailcow.AddAliasRequest) (int, error) {
	domain, err := dmsAddress(req.Address, true)
	if err != nil {
		return 0, err
	}
	if err := validateDMSDestinations(req.GoTo); err != nil {
		return 0, err
	}
	var id int
	err = d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		if state.Aliases[req.Address].ID != 0 {
			return fmt.Errorf("DMS alias already exists")
		}
		if err := f.requireLine(dmsAccounts, req.Address, ""); err != nil {
			return err
		}
		state.NextAlias++
		id = state.NextAlias
		alias := dmsAlias{ID: id, To: req.GoTo, Active: req.Active == 1}
		state.Aliases[req.Address] = alias
		return d.commit(ctx, f, domain, state, dmsChange{dmsAliases, req.Address, "", dmsAliasLine(req.Address, alias, state.Active)})
	})
	return id, err
}

func (d *dmsBackend) mutateAlias(ctx context.Context, items []string, edit func(dmsAlias) (dmsAlias, error)) error {
	id, err := dmsSingle(items)
	if err != nil {
		return err
	}
	domain, _ := ctx.Value(dmsAliasDomainKey{}).(string)
	return d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		for address, before := range state.Aliases {
			if fmt.Sprint(before.ID) != id {
				continue
			}
			after, err := edit(before)
			if err != nil {
				return err
			}
			if after.ID == 0 {
				delete(state.Aliases, address)
			} else {
				state.Aliases[address] = after
			}
			return d.commit(ctx, f, domain, state, dmsChange{dmsAliases, address, dmsAliasLine(address, before, state.Active), dmsAliasLine(address, after, state.Active)})
		}
		return fmt.Errorf("%w: DMS alias ID is unmanaged", ErrScope)
	})
}

func (d *dmsBackend) EditAlias(ctx context.Context, req mailcow.EditAliasRequest) error {
	return d.mutateAlias(ctx, req.Items, func(alias dmsAlias) (dmsAlias, error) {
		if to, ok := req.Attr["goto"].(string); ok {
			if err := validateDMSDestinations(to); err != nil {
				return alias, err
			}
			alias.To = to
		}
		if active, ok := req.Attr["active"].(int); ok {
			alias.Active = active == 1
		}
		return alias, nil
	})
}

func (d *dmsBackend) DeleteAlias(ctx context.Context, items []string) error {
	return d.mutateAlias(ctx, items, func(dmsAlias) (dmsAlias, error) { return dmsAlias{}, nil })
}

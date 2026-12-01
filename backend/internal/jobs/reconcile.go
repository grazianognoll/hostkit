package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const TenantInventoryAction = "tenant_inventory"
const DatabaseQuotaRepairAction = "tenant_database_quota"

type tenantInventory struct {
	Sections map[string]map[string]string `json:"sections"`
	Errors   map[string]string            `json:"errors"`
}

type inventoryMailDomain struct {
	Name      string         `json:"name"`
	ID        int64          `json:"id"`
	Mailboxes []string       `json:"mailboxes"`
	Aliases   map[string]int `json:"aliases"`
}

type inventoryTarget struct {
	Recreate             map[driftKey]recreateTarget
	Sections             map[string]map[string]string
	Mail                 []inventoryMailDomain
	ActiveSites          map[string]int64
	PostgresDBs          map[string]int64
	PostgresObjectGrants map[string]postgresObjectGrant
}

func EnqueueReconcile(ctx context.Context, store repository.Store, tenant repository.Tenant, actor int64, key string) (repository.Job, error) {
	if tenant.Status != "active" && tenant.Status != "suspended" {
		return repository.Job{}, fmt.Errorf("tenant must be active or suspended")
	}
	if actor == 0 {
		var err error
		actor, err = store.Backups().ScheduleActor(ctx, tenant.ID)
		if err != nil {
			return repository.Job{}, err
		}
	}
	return enqueueReconcileAction(ctx, store, tenant.ID, actor, TenantInventoryAction, map[string]any{}, key, 0)
}

func enqueueReconcileAction(ctx context.Context, store repository.Store, tenantID, actor int64, action string, input map[string]any, key string, driftID int64) (repository.Job, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return repository.Job{}, err
	}
	payload, err := json.Marshal(JobPayload{Action: action, Input: raw, ReconcileDriftID: driftID})
	if err != nil {
		return repository.Job{}, err
	}
	job := repository.Job{Type: "agent_action", ActorID: actor, TenantID: &tenantID, Payload: string(payload), Status: repository.JobPending, MaxAttempts: ActionMaxAttempts(action)}
	if key != "" {
		job.IdempotencyKey = &key
	}
	return store.Jobs().Create(ctx, job)
}

func (w *Worker) RunReconciler(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		start := time.Now()
		tenants, err := w.store.Tenants().List(ctx)
		if err != nil {
			w.logger.Warn("cannot schedule tenant inventory", "error", err)
		}
		tenants = slices.DeleteFunc(tenants, func(t repository.Tenant) bool { return t.Status != "active" && t.Status != "suspended" })
		step := interval / time.Duration(max(1, len(tenants)))
		for index, tenant := range tenants {
			delay := time.Duration(index) * step
			if step > 1 {
				delay += rand.N(step / 2)
			}
			if !waitReconcile(ctx, time.Until(start.Add(delay))) {
				return
			}
			key := fmt.Sprintf("inventory:%d:%d:%d", tenant.ID, interval, start.UnixNano()/int64(interval))
			if _, err := EnqueueReconcile(ctx, w.store, tenant, 0, key); err != nil {
				w.logger.Warn("cannot queue tenant inventory", "tenant_id", tenant.ID, "error", err)
			}
		}
		if !waitReconcile(ctx, time.Until(start.Add(interval))) {
			return
		}
	}
}

func waitReconcile(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (w *Worker) reconcileTenant(ctx context.Context, job repository.Job, tenant repository.Tenant, client *agentclient.Client) error {
	if tenant.Status != "active" && tenant.Status != "suspended" {
		return nil
	}
	snapshot, err := w.desiredInventory(ctx, tenant)
	if err != nil {
		return err
	}
	actual, err := probeInventory(ctx, job, tenant, client, snapshot)
	if err != nil {
		return err
	}
	return w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		current, err := w.store.Tenants().ByID(ctx, tenant.ID)
		if err != nil {
			return err
		}
		if current.Status != tenant.Status || current.ServiceStatusJobID != tenant.ServiceStatusJobID || !current.UpdatedAt.Equal(tenant.UpdatedAt) ||
			!sameAgent(current.AgentID, tenant.AgentID) {
			return fmt.Errorf("tenant changed during inventory")
		}
		desired, err := w.desiredInventory(ctx, current)
		if err != nil {
			return err
		}
		if !slices.EqualFunc(desired.Mail, snapshot.Mail, sameInventoryMailDomain) {
			// Mail scope in the result was derived from the previous snapshot.
			delete(actual.Sections, "mail")
		}
		if !maps.Equal(desired.PostgresDBs, snapshot.PostgresDBs) || !maps.Equal(desired.PostgresObjectGrants, snapshot.PostgresObjectGrants) {
			delete(actual.Sections, postgresObjectInventory)
		}
		if err := w.recordDrift(ctx, job, current, desired, actual); err != nil {
			return err
		}
		return w.finish(ctx, job, repository.JobSucceeded, "tenant inventory recorded")
	})
}

func probeInventory(ctx context.Context, job repository.Job, tenant repository.Tenant, client *agentclient.Client, snapshot inventoryTarget) (tenantInventory, error) {
	databases := make([]string, 0, len(snapshot.PostgresDBs))
	for resource := range snapshot.PostgresDBs {
		databases = append(databases, strings.TrimPrefix(resource, "quota:"))
	}
	slices.Sort(databases)
	input, err := json.Marshal(map[string]any{"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID, "domains": snapshot.Mail, "postgres_databases": databases})
	if err != nil {
		return tenantInventory{}, err
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: TenantInventoryAction, Tenant: tenant.SystemID, JobID: job.ID, Payload: input})
	if err != nil {
		return tenantInventory{}, err
	}
	var actual tenantInventory
	if result.Status != "ok" || json.Unmarshal([]byte(result.Output), &actual) != nil || actual.Sections == nil {
		return tenantInventory{}, fmt.Errorf("invalid tenant inventory")
	}
	return actual, nil
}

func sameAgent(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func sameInventoryMailDomain(a, b inventoryMailDomain) bool {
	if a.ID != b.ID || a.Name != b.Name || !slices.Equal(a.Mailboxes, b.Mailboxes) || len(a.Aliases) != len(b.Aliases) {
		return false
	}
	for name, id := range a.Aliases {
		if b.Aliases[name] != id {
			return false
		}
	}
	return true
}

func (w *Worker) desiredInventory(ctx context.Context, tenant repository.Tenant) (inventoryTarget, error) {
	var d inventoryTarget
	d.Recreate = make(map[driftKey]recreateTarget)
	d.ActiveSites = make(map[string]int64)
	d.PostgresDBs = make(map[string]int64)
	d.PostgresObjectGrants = make(map[string]postgresObjectGrant)
	d.Sections = map[string]map[string]string{
		"unix":       {"account": "present", "primary_group": "present", "group:hostkit-sftp": "present"},
		"suspension": {"services": tenant.Status},
		"containers": {}, "routes": {}, "quota": {}, "mysql": {}, "postgres": {}, "postgres_schema": {}, "mail": {},
	}
	limits, err := repository.TenantResourceLimits(ctx, w.store, tenant.ID)
	if err != nil {
		return d, err
	}
	quota := strconv.FormatInt(limits.DiskMB*1024, 10)
	d.Sections["quota"]["user_kib"], d.Sections["quota"]["project_kib"] = quota, quota
	sites, err := w.store.Sites().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return d, err
	}
	for _, site := range sites {
		if site.DeploymentStatus != "active" && site.DeploymentStatus != "stopped" {
			continue
		}
		web := fmt.Sprintf("site-%d-web", site.ID)
		services := []string{web}
		if site.Runtime == "php" {
			services = append(services, fmt.Sprintf("site-%d-fpm", site.ID))
		}
		for _, service := range services {
			if site.DeploymentStatus == "active" && tenant.Status == "active" {
				d.Sections["containers"][service] = "running"
				d.ActiveSites[service] = site.ID
			} else {
				d.Sections["containers"][service] = "stopped"
			}
		}
		domains, err := w.store.Domains().ListBySiteID(ctx, site.ID)
		if err != nil {
			return d, err
		}
		for _, domain := range domains {
			if domain.Active && domain.Verified && domain.VerificationStatus == "verified" {
				resource := web + ":" + domain.Hostname
				d.Sections["routes"][resource] = "present"
				if site.DeploymentStatus == "active" {
					d.Recreate[driftKey{"routes", resource}] = recreateTarget{action: "update_domain_routing", id: site.ID}
				}
			}
		}
	}
	if err := w.desiredDatabases(ctx, tenant, d); err != nil {
		return d, err
	}
	d.Mail, err = w.desiredMail(ctx, tenant, d.Sections["mail"], d.Recreate)
	return d, err
}

func (w *Worker) desiredDatabases(ctx context.Context, tenant repository.Tenant, target inventoryTarget) error {
	sections := target.Sections
	add := func(engine, resource, kind, operation string, id int64) {
		if target.Recreate != nil {
			target.Recreate[driftKey{engine, resource}] = recreateTarget{action: engine + "_" + operation, database: DatabaseTarget{Kind: kind, ID: id}}
		}
	}
	dbs, err := w.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return err
	}
	users, err := w.store.ManagedDatabaseUsers().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return err
	}
	byID := make(map[int64]repository.ManagedDatabaseUser, len(users))
	mysqlHosts := make(map[int64][]string)
	mysqlResets, err := w.store.Drift().CredentialResets(ctx, tenant.ID, "mysql")
	if err != nil {
		return err
	}
	postgresResets, err := w.store.Drift().CredentialResets(ctx, tenant.ID, "postgres")
	if err != nil {
		return err
	}
	for _, user := range users {
		if user.Status != "active" {
			continue
		}
		section := sections[user.Engine]
		if section == nil {
			continue
		}
		byID[user.ID] = user
		value := "login"
		if tenant.Status == "suspended" {
			value = "locked"
		}
		if user.Engine == "mysql" {
			hosts := []string{"localhost", "internal"}
			for _, source := range strings.Fields(user.RemoteCIDRs) {
				if prefix, err := netip.ParsePrefix(source); err == nil && prefix.Bits() == 32 {
					source = prefix.Addr().String()
				}
				hosts = append(hosts, source)
			}
			mysqlHosts[user.ID] = hosts
			for _, host := range hosts {
				resource := "user:" + user.Username + "@" + host
				section[resource] = value
				if mysqlResets[resource] {
					section[resource] = "locked"
				}
				add(user.Engine, resource, "user", "create_user", user.ID)
			}
		} else {
			resource := "user:" + user.Username
			section[resource] = value
			if postgresResets[resource] {
				section[resource] = "locked"
			}
			add(user.Engine, resource, "user", "create_user", user.ID)
		}
	}
	for _, db := range dbs {
		section := sections[db.Engine]
		if section == nil || (db.Status != "active" && db.Status != "over_quota") {
			continue
		}
		section["db:"+db.DBName] = "present"
		if db.Status == "active" {
			add(db.Engine, "db:"+db.DBName, "database", "create_database", db.ID)
		}
		if db.Engine == "postgres" {
			state := "unlocked"
			if db.Status == "over_quota" {
				state = "locked"
			}
			resource := "quota:" + db.DBName
			section[resource] = state
			target.PostgresDBs[resource] = db.ID
		}

		grants, err := w.store.ManagedDatabaseGrants().ListByDatabaseID(ctx, db.ID)
		if err != nil {
			return err
		}
		for _, grant := range grants {
			user, ok := byID[grant.UserID]
			if !ok || grant.Status != "active" || user.Engine != db.Engine {
				continue
			}
			if db.Engine == "mysql" {
				if db.Status == "over_quota" && grant.Privilege != "ALL" && grant.Privilege != "SELECT" && grant.Privilege != "DELETE" && grant.Privilege != "DROP" {
					continue
				}
				for _, host := range mysqlHosts[user.ID] {
					resource := "grant:" + db.DBName + ":" + user.Username + "@" + host
					section[resource] = "present"
					if db.Status == "active" {
						add(db.Engine, resource, "grant", "grant", grant.ID)
					}
				}
			} else {
				resource := "grant:" + db.DBName + ":" + user.Username
				section[resource] = "CONNECT"
				if db.Status == "over_quota" {
					section[resource] = "blocked"
				}
				schema := "USAGE"
				if grant.Privilege == "ALL" {
					schema = "CREATE,USAGE"
				}
				sections["postgres_schema"][resource] = schema
				if db.Status == "active" {
					add(db.Engine, resource, "grant", "grant", grant.ID)
					if target.Recreate != nil {
						target.Recreate[driftKey{"postgres_schema", resource}] = target.Recreate[driftKey{db.Engine, resource}]
					}
				}
				if target.PostgresObjectGrants != nil {
					target.PostgresObjectGrants[resource] = postgresObjectGrant{ID: grant.ID, Privilege: grant.Privilege}
				}
			}
		}
	}
	return nil
}

func (w *Worker) desiredMail(ctx context.Context, tenant repository.Tenant, section map[string]string, targets map[driftKey]recreateTarget) ([]inventoryMailDomain, error) {
	domains, err := w.store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, err
	}
	boxes, err := w.store.MailcowMailboxes().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, err
	}
	rules, err := w.store.EmailForwardRules().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return nil, err
	}
	limits, err := repository.EffectiveLimits(ctx, w.store, tenant.ID)
	if err != nil {
		return nil, err
	}
	out := make([]inventoryMailDomain, 0, len(domains))
	for _, domain := range domains {
		if !domain.MailcowActive {
			continue
		}
		scope := inventoryMailDomain{ID: domain.ID, Name: domain.DomainName}
		scope.Aliases, err = w.store.MailcowDomains().ManagedAliases(ctx, domain.ID)
		if err != nil {
			return nil, err
		}
		prefix := "domain:" + domain.DomainName
		targets[driftKey{"mail", prefix}] = recreateTarget{action: "mailcow_add_domain", domain: domain.DomainName}
		confirmed, err := w.store.MailcowMailboxes().ConfirmedLocalParts(ctx, tenant.ID, domain.ID)
		if err != nil {
			return nil, err
		}
		section[prefix] = "active"
		if tenant.Status == "suspended" {
			section[prefix] = "inactive"
		}
		domainQuota, mailboxQuota, mailboxes, aliases := repository.MailDomainLimits(domain, limits)
		var domainBoxes []repository.MailcowMailbox
		for _, box := range boxes {
			if box.MailcowDomainID == domain.ID {
				domainBoxes = append(domainBoxes, box)
			}
		}
		quotas := repository.PlanMailboxQuotas(domainBoxes, domainQuota, mailboxQuota)
		section[prefix+":max_mailboxes"] = strconv.Itoa(mailboxes)
		section[prefix+":max_aliases"] = strconv.Itoa(aliases)
		section[prefix+":quota_bytes"] = strconv.FormatInt(int64(max(domainQuota, len(domainBoxes)))*1024*1024, 10)
		for _, box := range domainBoxes {
			address := box.LocalPart + "@" + domain.DomainName
			scope.Mailboxes = append(scope.Mailboxes, address)
			key := "mailbox:" + address
			if slices.Contains(confirmed, box.LocalPart) {
				targets[driftKey{"mail", key}] = recreateTarget{action: "mailcow_add_mailbox", domain: domain.DomainName, id: box.ID}
			}
			section[key] = "inactive"
			if box.Active && tenant.Status != "suspended" {
				section[key] = "active"
			}
			section[key+":quota_bytes"] = strconv.FormatInt(int64(quotas[box.ID])*1024*1024, 10)
		}
		slices.Sort(scope.Mailboxes)
		for _, rule := range rules {
			address := strings.ToLower(strings.TrimSpace(rule.Source))
			if _, host, _ := strings.Cut(address, "@"); host != domain.DomainName {
				continue
			}
			if scope.Aliases[address] > 0 {
				targets[driftKey{"mail", "alias:" + address}] = recreateTarget{action: "mailcow_sync_aliases", domain: domain.DomainName}
			}
			status := "inactive"
			if rule.Enabled {
				status = "active"
			}
			if old := section["alias:"+address]; old != "active" {
				section["alias:"+address] = status
			}
		}
		out = append(out, scope)
	}
	slices.SortFunc(out, func(a, b inventoryMailDomain) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

type driftKey struct{ kind, resource string }

func diffInventory(tenantID int64, desired inventoryTarget, actual tenantInventory) map[driftKey]repository.Drift {
	drifts := make(map[driftKey]repository.Drift)
	add := func(kind, resource, expected, found string) {
		id := driftKey{kind, resource}
		drifts[id] = repository.Drift{TenantID: tenantID, Kind: kind, Resource: resource, Expected: expected, Actual: found}
	}
	for kind, expected := range desired.Sections {
		observed, ok := actual.Sections[kind]
		if !ok || observed == nil {
			continue
		}
		for resource, want := range expected {
			got, exists := observed[resource]
			if !exists {
				if kind == "postgres" && want == "blocked" {
					continue
				}
				if kind == "quota" || (kind == "mail" && strings.Count(resource, ":") >= 2) {
					continue
				}
				got = "absent"
			}
			if inventoryMatches(kind, resource, want, got) {
				continue
			}
			add(kind, resource, want, got)
		}
		for resource, value := range observed {
			if _, ok := expected[resource]; !ok {
				add(kind, resource, "absent", value)
			}
		}
	}
	for resource, found := range actual.Sections[postgresObjectInventory] {
		key, kind, ok := postgresObjectGrantKey(resource)
		if !ok {
			continue
		}
		want := postgresObjectPrivileges(desired.PostgresObjectGrants[key].Privilege, kind)
		if found == "-" {
			found = "absent"
		}
		if want != found {
			add(postgresObjectInventory, resource, want, found)
		}
	}
	for resource, problem := range actual.Errors {
		add("probe", resource, "available", problem)
	}
	return drifts
}

func inventoryMatches(kind, resource, wanted, actual string) bool {
	if wanted == actual {
		return true
	}
	if kind == "containers" && wanted == "stopped" && (actual == "exited" || actual == "dead" || actual == "created") {
		return true
	}
	if kind == "mysql" && strings.HasPrefix(resource, "grant:") &&
		wanted == "present" && actual != "absent" {
		return true
	}
	return false
}

func (w *Worker) recordDrift(ctx context.Context, job repository.Job, tenant repository.Tenant, desired inventoryTarget, actual tenantInventory) error {
	drifts := diffInventory(tenant.ID, desired, actual)
	allDrift := maps.Clone(drifts)
	previous, err := w.store.Drift().Open(ctx, tenant.ID)
	if err != nil {
		return err
	}
	for _, old := range previous {
		key := driftKey{old.Kind, old.Resource}
		d, found := drifts[key]
		if found && d.Expected == old.Expected && d.Actual == old.Actual {
			d = old
			drifts[key] = d
			continue
		}
		if !found && old.Kind != "probe" && actual.Sections[old.Kind] == nil {
			continue
		}
		if !found && old.Kind == "probe" && actual.Sections[old.Resource] == nil {
			continue
		}
		if err := w.store.Drift().Resolve(ctx, tenant.ID, old.ID); err != nil {
			return err
		}
	}
	queuedObjectRepairs := make(map[int64]bool)
	for _, key := range slices.SortedFunc(maps.Keys(drifts), func(a, b driftKey) int {
		if kindOrder := strings.Compare(a.kind, b.kind); kindOrder != 0 {
			return kindOrder
		}
		return strings.Compare(a.resource, b.resource)
	}) {
		d := drifts[key]
		if d.ID == 0 {
			d, err = w.store.Drift().Create(ctx, d)
			if err != nil {
				return err
			}
		}
		if err := w.considerRecreation(ctx, job, tenant, desired, actual, d, allDrift); err != nil {
			return err
		}
		action, input := correctiveAction(tenant, desired, actual, d, allDrift)
		if action == "" {
			continue
		}
		if action == postgresObjectRepairAction {
			grantID := input["grant_id"].(int64)
			if queuedObjectRepairs[grantID] {
				continue
			}
			queuedObjectRepairs[grantID] = true
		}
		keyString := fmt.Sprintf("drift:%d:%d", tenant.ID, d.ID)
		if _, err := enqueueReconcileAction(ctx, w.store, tenant.ID, job.ActorID, action, input, keyString, d.ID); err != nil {
			return err
		}
	}
	return nil
}

func correctiveAction(tenant repository.Tenant, desired inventoryTarget, actual tenantInventory, d repository.Drift, all map[driftKey]repository.Drift) (string, map[string]any) {
	input := map[string]any{}
	if d.Expected == "absent" {
		return "", nil
	}
	unix := actual.Sections["unix"]
	belongs := unix["account"] == "present" && unix["primary_group"] == "present"
	suspension := actual.Sections["suspension"]["services"]
	switch d.Kind {
	case "unix":
		// One provisioning action repairs the account and both required groups.
		for _, resource := range []string{"account", "primary_group", "group:hostkit-sftp"} {
			if issue, ok := all[driftKey{"unix", resource}]; ok && issue.Actual == "absent" {
				if issue.Resource == d.Resource && tenant.Status == "active" && suspension == "active" {
					return "create_linux_user", input
				}
				break
			}
		}
	case "quota":
		// On ext4 both limits are applied together.
		if _, both := all[driftKey{"quota", "user_kib"}]; both && d.Resource != "user_kib" {
			break
		}
		if belongs {
			return "set_disk_quota", input
		}
	case "containers":
		id := desired.ActiveSites[d.Resource]
		if id > 0 && belongs && suspension == "active" && (d.Actual == "absent" || d.Actual == "exited" || d.Actual == "created" || d.Actual == "dead") {
			// Compose can replace prior runtime components for this site.
			// Leave a host with unknown services or routes to its operator.
			if actual.Sections["routes"] == nil || unexpectedHostResource(all) {
				break
			}
			web := fmt.Sprintf("site-%d-web", id)
			if _, present := all[driftKey{"containers", web}]; present && d.Resource != web {
				break
			}
			input["site_id"] = id
			return "site_start", input
		}
	case "postgres":
		resource := d.Resource
		if d.Expected == "blocked" && strings.HasPrefix(resource, "grant:") {
			name, _, _ := strings.Cut(strings.TrimPrefix(resource, "grant:"), ":")
			resource = "quota:" + name
		}
		quotaDrift := d.Actual == "locked" || d.Actual == "unlocked"
		if id := desired.PostgresDBs[resource]; id > 0 && (quotaDrift || d.Expected == "blocked") {
			if _, exists := all[driftKey{"postgres", resource}]; exists && d.Resource != resource {
				break
			}
			name := strings.TrimPrefix(resource, "quota:")
			for _, item := range all {
				if item.Kind == "postgres" && item.Expected == "absent" && strings.HasPrefix(item.Resource, "grant:"+name+":") {
					return "", nil
				}
				if d.Expected == "blocked" && item.Kind == "postgres" && item.Expected == "blocked" &&
					strings.HasPrefix(item.Resource, "grant:"+name+":") && item.Resource < d.Resource {
					return "", nil
				}
			}
			input["database_id"] = id
			return DatabaseQuotaRepairAction, input
		}
	case postgresObjectInventory:
		return postgresObjectRepair(desired, d)
	case "suspension":
		if belongs && actual.Sections["containers"] != nil && !unexpectedHostResource(all) {
			// Restoring replays the agent's saved pre-suspension state.
			// A legacy panel-only suspension has no ownership proof for mail.
			if len(desired.Mail) > 0 {
				break
			}
			input["status"] = tenant.Status
			return "set_tenant_suspension", input
		}
	}
	return "", nil
}

func unexpectedHostResource(items map[driftKey]repository.Drift) bool {
	for _, item := range items {
		if (item.Kind == "containers" || item.Kind == "routes") && item.Expected == "absent" {
			return true
		}
	}
	return false
}

func (w *Worker) validateRepair(ctx context.Context, tenant repository.Tenant, p JobPayload) error {
	if p.ReconcileDriftID == 0 {
		return nil
	}
	d, err := w.store.Drift().ByID(ctx, tenant.ID, p.ReconcileDriftID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && d.ResolvedAt != nil) {
		return errRepairSuperseded
	}
	if err != nil {
		return err
	}
	if tenant.Status != "active" && tenant.Status != "suspended" {
		return errRepairSuperseded
	}
	if p.Action == "set_tenant_suspension" && d.Expected != tenant.Status {
		return errRepairSuperseded
	}
	if (p.Action == "create_linux_user" || p.Action == "site_start") && tenant.Status != "active" {
		return errRepairSuperseded
	}
	if p.Action == "site_start" {
		var input struct {
			SiteID int64 `json:"site_id"`
		}
		if err := json.Unmarshal(p.Input, &input); err != nil {
			return err
		}
		site, err := w.store.Sites().ByID(ctx, input.SiteID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && (site.TenantID != tenant.ID || site.DeploymentStatus != "active")) {
			return errRepairSuperseded
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var errRepairSuperseded = errors.New("repair is no longer current")

func (w *Worker) repairDatabaseQuota(ctx context.Context, tenant repository.Tenant, client *agentclient.Client, p JobPayload) error {
	var input struct {
		DatabaseID int64 `json:"database_id"`
	}
	if p.ReconcileDriftID < 1 || json.Unmarshal(p.Input, &input) != nil || input.DatabaseID < 1 {
		return fmt.Errorf("invalid quota repair")
	}
	db, err := w.store.ManagedDatabases().ByID(ctx, input.DatabaseID)
	if err != nil {
		return err
	}
	drift, err := w.store.Drift().ByID(ctx, tenant.ID, p.ReconcileDriftID)
	if err != nil {
		return err
	}
	if db.TenantID != tenant.ID || db.Engine != "postgres" || drift.Kind != "postgres" || (drift.Resource != "quota:"+db.DBName && !(drift.Expected == "blocked" && strings.HasPrefix(drift.Resource, "grant:"+db.DBName+":"))) {
		return fmt.Errorf("quota repair does not belong to tenant")
	}
	return w.measureDatabase(ctx, client, tenant, db, w.quotaResumePercent)
}

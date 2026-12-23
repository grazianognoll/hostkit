package cpanel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const WebJob = "cpanel_import_web"

var ErrConflict = errors.New("cPanel plan has unresolved conflicts or is unavailable")
var ErrWebsites = errors.New("website inventory is empty or exceeds the selected HostKit plan limits")

// Confirm creates a separate tenant and draft websites. The queue and panel
// records commit together, so an interrupted confirmation can be replayed.
type ConfirmOptions struct {
	MySQL bool
	Mail  bool
	TLS   bool
	Cron  bool
}

func Confirm(ctx context.Context, store repository.Store, actor int64, id string, planID int64, options ConfirmOptions) (repository.CPanelImport, error) {
	item := repository.CPanelImport{}
	if !ValidID(id) || actor <= 0 || planID < 0 {
		return item, ErrConflict
	}
	prior, err := store.CPanelImports().ByID(ctx, id)
	if err != nil {
		return item, err
	}
	if prior.Status == "queued" {
		return prior, nil
	}
	if prior.Status != "planned" {
		return item, ErrConflict
	}
	// A random, discarded password leaves the panel account available for
	// audited impersonation or a HostKit reset without importing cPanel shadow.
	password, err := auth.NewToken(32)
	if err != nil {
		return item, ErrStore
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return item, ErrStore
	}
	err = store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		imports := store.CPanelImports()
		if err := imports.Reserve(ctx, id, actor); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				var loadErr error
				item, loadErr = imports.ByID(ctx, id)
				if loadErr == nil && item.Status == "queued" {
					return nil
				}
				return ErrConflict
			}
			return err
		}
		var err error
		item, err = imports.ByID(ctx, id)
		if err != nil {
			return err
		}
		root, _, err := Config()
		if err != nil {
			return err
		}
		if err := validateSpool(root); err != nil {
			return err
		}
		if entry, err := os.Lstat(filepath.Join(root, id, "archive")); err != nil || !entry.Mode().IsRegular() || !ownedSpool(entry) || entry.Mode().Perm() != 0600 {
			return ErrStage
		}
		var plan Plan
		if json.Unmarshal(item.Plan, &plan) != nil {
			return ErrStore
		}
		tenant, err := store.Tenants().Create(ctx, repository.Tenant{ClientName: plan.TenantSuggestion + " " + strings.ToLower(strings.TrimPrefix(id, "import-")[:10]), Status: "provisioning"})
		if err != nil {
			return err
		}
		if _, err := placement.PlaceTenant(ctx, store, tenant.ID, nil); err != nil {
			return err
		}
		plan.Conflicts = nil
		if err := AddConflicts(ctx, imports, &plan); err != nil {
			return err
		}
		if len(plan.Conflicts) != 0 {
			return ErrConflict
		}
		if planID > 0 {
			selected, err := store.Plans().ByID(ctx, planID)
			if err != nil || !selected.Active {
				return ErrWebsites
			}
			if err := store.Plans().Assign(ctx, tenant.ID, planID); err != nil {
				return err
			}
		}
		limits, err := repository.EffectiveLimits(ctx, store, tenant.ID)
		if err != nil {
			return err
		}
		if len(plan.Domains) > limits.Get("max_domains") {
			return ErrWebsites
		}
		roots := make(map[string]int64)
		websites := make(map[int64]string)
		services := 0
		for _, domain := range plan.Domains {
			if domain.Docroot == "" || blockedWebRoot(domain.Docroot) {
				continue
			}
			key := domain.Docroot + "\x00" + domain.Runtime + "\x00" + domain.Version
			siteID, exists := roots[key]
			if !exists {
				services += repository.RuntimeServices(domain.Runtime)
				if len(websites) >= min(256, limits.Get("max_sites")) || !limits.FitsSiteServices(services) {
					return ErrWebsites
				}
				site, err := store.Sites().Create(ctx, repository.Site{TenantID: tenant.ID, Name: domain.Name, Runtime: domain.Runtime, RuntimeVersion: domain.Version})
				if err != nil {
					return err
				}
				siteID = site.ID
				roots[key], websites[siteID] = siteID, domain.Docroot
			}
			_, err := store.Domains().Create(ctx, repository.Domain{SiteID: siteID, Hostname: domain.Name, DNSStatus: "unchecked", Active: true, VerificationToken: rand.Text(), ClaimExpiresAt: time.Now().Add(7 * 24 * time.Hour).Unix()})
			if err != nil {
				return err
			}
		}
		if len(websites) == 0 {
			return ErrWebsites
		}
		plan.RestoreMySQL = options.MySQL && (len(plan.Databases) > 0 || len(plan.DatabaseUsers) > 0)
		if plan.RestoreMySQL && (len(plan.Databases) > limits.Get("max_databases") || len(plan.DatabaseUsers) > limits.Get("max_database_users")) {
			return repository.ErrDatabaseLimit
		}
		plan.DatabaseMapping = remapDatabaseNames(tenant.SystemID, plan.Account, plan.Databases, 46)
		plan.DatabaseUserMapping = remapDatabaseNames(tenant.SystemID, plan.Account, plan.DatabaseUsers, 14)
		if len(plan.Mailboxes) > 0 {
			plan.MailboxMapping = make(map[string]string)
			for _, mailbox := range plan.Mailboxes {
				plan.MailboxMapping[mailbox.Address] = tenant.SystemID + "_" + mailboxSuffix(mailbox.Address)
			}
		}
		plan.RestoreTLS = options.TLS
		plan.RestoreCron = options.Cron && plan.Cron
		plan.RestoreMail = options.Mail && len(plan.MailDomains()) > 0
		if plan.RestoreMail {
			if err := reserveMail(ctx, store, tenant, plan, limits); err != nil {
				return err
			}
		}
		finalPlan, err := json.Marshal(plan)
		if err != nil || len(finalPlan) > 8<<20 {
			return ErrLimit
		}
		web, err := json.Marshal(websites)
		if err != nil {
			return err
		}
		payload, err := json.Marshal(map[string]any{"action": WebJob, "input": map[string]string{"import_id": id}})
		if err != nil {
			return err
		}
		job, err := store.Jobs().Create(ctx, repository.Job{Type: WebJob, ActorID: actor, TenantID: &tenant.ID, Payload: string(payload), MaxAttempts: 3, Status: repository.JobPending})
		if err != nil {
			return err
		}
		user, err := store.Users().Create(ctx, repository.User{TenantID: &tenant.ID, Role: repository.RoleClient,
			Username: tenant.SystemID, PasswordHash: hash, Status: "active"})
		if err != nil {
			return err
		}
		if err := imports.Queue(ctx, id, tenant.ID, user.ID, job.ID, string(web), string(finalPlan)); err != nil {
			return err
		}
		_, err = store.AuditLogs().Create(ctx, repository.AuditLog{ActorID: actor, ActorRole: repository.RoleAdmin,
			TenantID: &tenant.ID, Action: "admin.tenant.create", Target: fmt.Sprintf("tenant:%d", tenant.ID),
			Result: "success", Metadata: fmt.Sprintf(`{"job_id":%d,"user_id":%d}`, job.ID, user.ID)})
		if err != nil {
			return err
		}
		item, err = imports.ByID(ctx, id)
		return err
	})
	return item, err
}

func ValidID(id string) bool { return stageID.MatchString(id) }

func remapDatabaseNames(tenant, account string, names []string, maxLength int) map[string]string {
	if len(names) == 0 {
		return nil
	}
	result := make(map[string]string, len(names))
	for _, name := range names {
		result[name] = tenant + "_" + DatabaseSuffix(account, name, maxLength)
	}
	return result
}

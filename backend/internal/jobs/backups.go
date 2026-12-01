package jobs

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"regexp"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var ErrBackupBusy = errors.New("a backup or restore is already queued")
var ErrBackupRate = errors.New("wait one hour between backup requests")
var ErrBackupSelection = errors.New("invalid backup or restore selection")

var snapshotID = regexp.MustCompile(`^[a-f0-9]{64}$`)

type BackupSelection struct {
	Kind          string `json:"kind"`
	ResourceID    int64  `json:"resource_id"`
	Target        string `json:"target"`
	Snapshot      string `json:"snapshot"`
	Mode          string `json:"mode"`
	Confirm       bool   `json:"confirm"`
	DestinationID int64  `json:"destination_id,omitempty"`
	MailboxID     int64  `json:"mailbox_id,omitempty"`
}

func (s BackupSelection) Valid() bool {
	if !s.Confirm || s.ResourceID <= 0 || (s.Target != "local" && s.Target != "s3") || !snapshotID.MatchString(s.Snapshot) ||
		s.MailboxID < 0 || s.DestinationID < 0 {
		return false
	}
	switch s.Kind {
	case "web":
		return (s.Mode == "export" || s.Mode == "replace") && s.MailboxID == 0 && s.DestinationID == 0
	case "mysql", "postgres":
		return s.MailboxID == 0 && ((s.Mode == "export" && s.DestinationID == 0) || (s.Mode == "import" && s.DestinationID > 0 && s.DestinationID != s.ResourceID))
	case "mail":
		return (s.Mode == "export" || s.Mode == "import") && s.DestinationID == 0
	}
	return false
}

type BackupPolicy struct {
	IntervalDays, StartMinute, WindowMinutes int
	KeepDaily, KeepWeekly, KeepMonthly       int
}

func BackupPolicyFor(ctx context.Context, store repository.Store, tenantID int64) (BackupPolicy, error) {
	limits, err := repository.EffectiveLimits(ctx, store, tenantID)
	if err != nil {
		return BackupPolicy{}, err
	}
	policy := BackupPolicy{
		IntervalDays:  int(limits["backup_interval_days"]),
		StartMinute:   int(limits["backup_start_minute_utc"]),
		WindowMinutes: int(limits["backup_window_minutes"]),
		KeepDaily:     int(limits["backup_keep_daily"]),
		KeepWeekly:    int(limits["backup_keep_weekly"]),
		KeepMonthly:   int(limits["backup_keep_monthly"]),
	}
	return policy, nil
}

func (p BackupPolicy) due(systemID string, now time.Time, latest *time.Time) bool {
	now = now.UTC()
	jitter := int(crc32.ChecksumIEEE([]byte(systemID)) % uint32(p.WindowMinutes))
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(time.Duration(p.StartMinute+jitter) * time.Minute)
	end := start.Add(time.Duration(p.WindowMinutes-jitter) * time.Minute)
	if now.Before(start) || !now.Before(end) {
		return false
	}
	// Compare UTC dates so a small delay in a previous run does not skip a day.
	return latest == nil || latest.UTC().Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-p.IntervalDays))
}

func EnqueueBackup(ctx context.Context, store repository.Store, tenant repository.Tenant, actor int64, selection *BackupSelection, scheduled bool, now time.Time) (repository.Job, error) {
	var queued repository.Job
	err := store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		var policy BackupPolicy
		if scheduled {
			var err error
			policy, err = BackupPolicyFor(ctx, store, tenant.ID)
			if err != nil || !policy.due(tenant.SystemID, now, nil) {
				return err
			}
		}
		busy, err := store.Backups().Active(ctx, tenant.ID)
		if err != nil {
			return err
		}
		if busy {
			return ErrBackupBusy
		}
		var latest *time.Time
		if selection == nil {
			created, err := store.Backups().LastRequested(ctx, tenant.ID)
			if err == nil {
				latest = &created
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		action := repository.BackupRunJob
		var input any = struct{}{}
		if selection != nil {
			if !selection.Valid() {
				return ErrBackupSelection
			}
			action, input = repository.BackupRestoreJob, selection
		} else if scheduled {
			if !policy.due(tenant.SystemID, now, latest) {
				return nil
			}
			if actor == 0 {
				actor, err = store.Backups().ScheduleActor(ctx, tenant.ID)
				if err != nil {
					return err
				}
			}
		} else if latest != nil && now.Sub(*latest) < time.Hour {
			return ErrBackupRate
		}
		raw, err := json.Marshal(input)
		if err != nil {
			return err
		}
		payload, err := json.Marshal(JobPayload{Action: action, Input: raw})
		if err != nil {
			return err
		}
		queued, err = store.Jobs().Create(ctx, repository.Job{Type: action, Status: repository.JobPending, TenantID: &tenant.ID, ActorID: actor, MaxAttempts: 1, Payload: string(payload)})
		return err
	})
	return queued, err
}

func (w *Worker) RunBackupScheduler(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		tenants, err := w.store.Tenants().List(ctx)
		if err != nil {
			w.logger.Error("list backup tenants", "error", err)
		}
		for _, tenant := range tenants {
			if tenant.Status != "active" && tenant.Status != "suspended" {
				continue
			}
			if _, err := EnqueueBackup(ctx, w.store, tenant, 0, nil, true, time.Now()); err != nil && !errors.Is(err, ErrBackupBusy) {
				w.logger.Error("schedule backup", "tenant_id", tenant.ID, "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) RunBackupWorker(ctx context.Context, enabled bool) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			job, err := w.store.Jobs().ClaimBackup(ctx)
			if err == nil {
				jobCtx, stop := w.heartbeat(ctx, job)
				// An interrupted restore has an ambiguous result. Record its
				// expiry instead of replaying a live filesystem exchange.
				if !enabled {
					err = w.finish(jobCtx, job, repository.JobFailed, `{"error":"tenant backups were disabled"}`)
				} else if job.Type == repository.BackupRestoreJob && job.Attempts > 1 {
					err = w.finish(jobCtx, job, repository.JobFailed, `{"error":"restore interrupted; verify the destination"}`)
				} else if job.Attempts > job.MaxAttempts {
					err = w.finish(jobCtx, job, repository.JobDead, "backup worker lease expired on the final attempt")
				} else {
					var notification *jobNotification
					notification, err = w.processBackup(jobCtx, job)
					if err == nil && notification != nil {
						w.fireWebhooks(ctx, job, notification.event, notification.detail)
					}
				}
				stop()
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
				w.logger.Error("backup worker error", "error", err)
			}
		}
	}
}

func backupPassword(ctx context.Context, store repository.Store, box *secretbox.Box, tenant repository.Tenant, create bool) (string, error) {
	repo := store.Backups()
	aad := []byte("hostkit-restic:" + tenant.SystemID)
	envelope, err := repo.Password(ctx, tenant.ID)
	if errors.Is(err, sql.ErrNoRows) && create {
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			return "", err
		}
		value, sealErr := box.Seal([]byte(hex.EncodeToString(random[:])), aad)
		if sealErr != nil {
			return "", sealErr
		}
		if err := repo.SavePassword(ctx, tenant.ID, value); err != nil {
			return "", err
		}
		envelope, err = repo.Password(ctx, tenant.ID)
	}
	if err != nil {
		return "", err
	}
	password, err := box.Open(envelope, aad)
	if err != nil {
		return "", fmt.Errorf("repository password could not be decrypted")
	}
	return string(password), nil
}

type BackupAsset struct {
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	ID            int64  `json:"resource_id"`
	Label         string `json:"label,omitempty"`
	ImportBlocked bool   `json:"import_blocked,omitempty"`
	AllowEmpty    bool   `json:"allow_empty,omitempty"`
}

type backupInventory struct {
	Tenant    string            `json:"tenant"`
	Client    string            `json:"client"`
	Assets    []BackupAsset     `json:"assets"`
	Sites     []siteBackupState `json:"sites"`
	Mailboxes []BackupMailbox   `json:"mailboxes"`
	Plan      repository.Limits `json:"plan"`
}
type siteBackupState struct {
	ID      int64    `json:"id"`
	Name    string   `json:"name"`
	Runtime string   `json:"runtime"`
	Version string   `json:"version"`
	Domains []string `json:"domains"`
}

func loadBackupInventory(ctx context.Context, store repository.Store, tenant repository.Tenant) (backupInventory, error) {
	inventory := backupInventory{Tenant: tenant.SystemID, Client: tenant.ClientName, Assets: []BackupAsset{}}
	sites, err := store.Sites().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return inventory, err
	}
	for _, site := range sites {
		if site.TenantID != tenant.ID || site.DeploymentStatus == "draft" {
			continue
		}
		domains, err := store.Domains().ListBySiteID(ctx, site.ID)
		if err != nil {
			return inventory, err
		}
		entry := siteBackupState{ID: site.ID, Name: site.Name, Runtime: site.Runtime, Version: site.RuntimeVersion}
		for _, domain := range domains {
			if domain.SiteID == site.ID {
				entry.Domains = append(entry.Domains, domain.Hostname)
			}
		}
		inventory.Sites = append(inventory.Sites, entry)
		inventory.Assets = append(inventory.Assets, BackupAsset{Kind: "web", Name: strconv.FormatInt(site.ID, 10), ID: site.ID, Label: site.Name})
	}
	dbs, err := store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return inventory, err
	}
	for _, db := range dbs {
		if db.TenantID == tenant.ID && (db.Status == "active" || db.Status == "over_quota") {
			inventory.Assets = append(inventory.Assets, BackupAsset{Kind: db.Engine, Name: db.DBName, ID: db.ID, ImportBlocked: db.Status == "over_quota"})
		}
	}
	domains, err := store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
	if err != nil {
		return inventory, err
	}
	inventory.Mailboxes, err = BackupMailboxes(ctx, store, tenant.ID)
	if err != nil {
		return inventory, err
	}
	activeMail := make(map[int64]bool)
	for _, mailbox := range inventory.Mailboxes {
		activeMail[mailbox.DomainID] = true
	}
	for _, domain := range domains {
		if domain.TenantID == tenant.ID && domain.MailcowActive {
			inventory.Assets = append(inventory.Assets, BackupAsset{Kind: "mail", Name: domain.DomainName, ID: domain.ID, AllowEmpty: !activeMail[domain.ID]})
		}
	}

	inventory.Plan, err = repository.EffectiveLimits(ctx, store, tenant.ID)
	if err != nil {
		return inventory, err
	}
	return inventory, nil
}

func BackupAssets(ctx context.Context, store repository.Store, tenant repository.Tenant) ([]BackupAsset, error) {
	inventory, err := loadBackupInventory(ctx, store, tenant)
	return inventory.Assets, err
}

func SelectBackupAsset(assets []BackupAsset, selection BackupSelection) (BackupAsset, error) {
	for _, asset := range assets {
		if asset.ID == selection.ResourceID && asset.Kind == selection.Kind {
			return asset, nil
		}
	}
	return BackupAsset{}, ErrBackupSelection
}

type BackupMailbox struct {
	ID        int64  `json:"id"`
	DomainID  int64  `json:"domain_id"`
	LocalPart string `json:"local_part"`
}

func BackupMailboxes(ctx context.Context, store repository.Store, tenantID int64) ([]BackupMailbox, error) {
	rows, err := store.MailcowMailboxes().ListByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	result := make([]BackupMailbox, 0, len(rows))
	for _, row := range rows {
		if row.TenantID == tenantID && row.Active {
			result = append(result, BackupMailbox{row.ID, row.MailcowDomainID, row.LocalPart})
		}
	}
	return result, nil
}

type BackupRestoreResources struct {
	Asset       BackupAsset
	Destination BackupAsset
	Mailboxes   []string
	MailboxIDs  map[string]int64
}

func ResolveBackupRestore(ctx context.Context, store repository.Store, tenantID int64, assets []BackupAsset, selection BackupSelection) (BackupRestoreResources, error) {
	var resolved BackupRestoreResources
	var err error
	if !selection.Valid() {
		return resolved, ErrBackupSelection
	}
	resolved.Asset, err = SelectBackupAsset(assets, selection)
	if err != nil {
		return resolved, err
	}
	if selection.DestinationID != 0 {
		resolved.Destination, err = SelectBackupAsset(assets, BackupSelection{Kind: selection.Kind, ResourceID: selection.DestinationID})
		if err != nil || resolved.Destination.ImportBlocked {
			return resolved, ErrBackupSelection
		}
	}
	if selection.Kind == "mail" && (selection.MailboxID != 0 || selection.Mode == "import") {
		mailboxes, err := BackupMailboxes(ctx, store, tenantID)
		if err != nil {
			return resolved, err
		}
		resolved.MailboxIDs = make(map[string]int64)
		for _, mailbox := range mailboxes {
			if mailbox.DomainID == selection.ResourceID && (selection.MailboxID == 0 || mailbox.ID == selection.MailboxID) {
				resolved.Mailboxes = append(resolved.Mailboxes, mailbox.LocalPart)
				resolved.MailboxIDs[mailbox.LocalPart] = mailbox.ID
			}
		}
		if len(resolved.Mailboxes) == 0 {
			return resolved, ErrBackupSelection
		}
	}
	return resolved, nil
}

func ExportBackupPassword(ctx context.Context, store repository.Store, box *secretbox.Box, tenant repository.Tenant) (string, error) {
	return backupPassword(ctx, store, box, tenant, false)
}

type BackupTargetResult struct {
	Target          string `json:"target"`
	Snapshot        string `json:"snapshot"`
	SizeBytes       int64  `json:"size_bytes"`
	RepositoryBytes int64  `json:"repository_bytes"`
}

type BackupMailboxResult struct {
	Address string `json:"address"`
	Status  string `json:"status"`
}

type BackupCutover struct {
	Engine   string `json:"engine"`
	Original string `json:"original"`
	Staging  string `json:"staging"`
}

type BackupResult struct {
	Cutover     *BackupCutover        `json:"cutover,omitempty"`
	Mailboxes   []BackupMailboxResult `json:"mailboxes,omitempty"`
	Targets     []BackupTargetResult  `json:"targets,omitempty"`
	Error       string                `json:"error,omitempty"`
	Destination string                `json:"destination,omitempty"`
	Message     string                `json:"message,omitempty"`
}

func (w *Worker) processBackup(ctx context.Context, job repository.Job) (*jobNotification, error) {
	var result BackupResult
	var err error
	if job.TenantID == nil {
		err = ErrBackupSelection
	} else {
		callCtx, cancel := context.WithTimeout(ctx, 122*time.Minute)
		defer cancel()
		result, err = w.executeBackup(callCtx, job)
	}
	if err != nil {
		result.Error = err.Error()
	}
	status, event := repository.JobSucceeded, "job.succeeded"
	if result.Error != "" {
		status, event = repository.JobFailed, "job.failed"
	}
	detail, _ := json.Marshal(result)
	if err := w.finish(ctx, job, status, string(detail)); err != nil {
		return nil, err
	}
	return &jobNotification{event, result.Error}, nil
}

func (w *Worker) executeBackup(ctx context.Context, job repository.Job) (BackupResult, error) {
	var result BackupResult
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil {
		return result, err
	}
	inventory, err := loadBackupInventory(ctx, w.store, tenant)
	if err != nil {
		return result, err
	}
	input := map[string]any{"unix_uid": tenant.UnixUID}
	var webSite string
	var restore BackupRestoreResources
	var mode string
	switch job.Type {
	case repository.BackupRunJob:
		policy, err := BackupPolicyFor(ctx, w.store, tenant.ID)
		if err != nil {
			return result, err
		}
		input["assets"], input["manifest"] = inventory.Assets, inventory
		input["keep_daily"], input["keep_weekly"], input["keep_monthly"] = policy.KeepDaily, policy.KeepWeekly, policy.KeepMonthly
		input["check"] = true
	case repository.BackupRestoreJob:
		var payload JobPayload
		var selection BackupSelection
		if json.Unmarshal([]byte(job.Payload), &payload) != nil || json.Unmarshal(payload.Input, &selection) != nil || !selection.Valid() {
			return result, ErrBackupSelection
		}
		resolved, err := ResolveBackupRestore(ctx, w.store, tenant.ID, inventory.Assets, selection)
		if err != nil {
			return result, err
		}
		restore, mode = resolved, selection.Mode
		input["asset"], input["destination"], input["mailboxes"] = resolved.Asset, resolved.Destination, resolved.Mailboxes
		input["mailbox_ids"] = resolved.MailboxIDs
		input["mode"], input["snapshot"], input["target"] = selection.Mode, selection.Snapshot, selection.Target
		if selection.Mode == "replace" {
			webSite = resolved.Asset.Name
		}

	default:
		return result, ErrBackupSelection
	}
	password, err := backupPassword(ctx, w.store, w.secrets, tenant, job.Type == repository.BackupRunJob)
	if err != nil {
		return result, err
	}
	input["repository_password"] = password
	out, err := runBackupAgent(ctx, w.store, w.defaultAgent, tenant, job.Type, job.ID, input)
	if err != nil {
		return result, err
	}
	if job.Type == repository.BackupRestoreJob {
		if mode == "import" {
			if restore.Asset.Kind == "mail" {
				if json.Unmarshal([]byte(out), &result) != nil || len(result.Mailboxes) != len(restore.Mailboxes) {
					return BackupResult{}, fmt.Errorf("invalid agent mail import result")
				}
			} else {
				if out != restore.Destination.Name {
					return BackupResult{}, fmt.Errorf("invalid agent database staging result")
				}
				result.Destination = out
				result.Cutover = &BackupCutover{Engine: restore.Asset.Kind, Original: restore.Asset.Name, Staging: out}
				result.Message = "Staging database restored. Verify it with your application before cutover."
			}
		} else if webSite != "" {
			expected := "sites/" + webSite + "/public"
			if out == expected {
				result.Destination = out
				result.Message = "On this agent version, restart a running site to load the restored files."
			} else if json.Unmarshal([]byte(out), &result) != nil || result.Destination != expected || result.Message == "" {
				return BackupResult{}, fmt.Errorf("invalid agent web restore result")
			}
		} else {
			result.Destination = out
		}
	} else if json.Unmarshal([]byte(out), &result) != nil || (len(result.Targets) == 0 && result.Error == "") {
		return BackupResult{}, fmt.Errorf("invalid agent backup result")
	}
	return result, nil
}

func ListBackupSnapshots(ctx context.Context, store repository.Store, box *secretbox.Box, agent *agentclient.Client, tenant repository.Tenant, target string) (json.RawMessage, error) {
	if target != "local" && target != "s3" {
		return nil, ErrBackupSelection
	}
	password, err := backupPassword(ctx, store, box, tenant, false)
	if errors.Is(err, sql.ErrNoRows) {
		return json.RawMessage("[]"), nil
	}
	if err != nil {
		return nil, err
	}
	out, err := runBackupAgent(ctx, store, agent, tenant, "backup_list", 0, map[string]any{"repository_password": password, "target": target})
	if err != nil {
		return nil, err
	}
	if !json.Valid([]byte(out)) {
		return nil, fmt.Errorf("invalid agent snapshot listing")
	}
	return json.RawMessage(out), nil
}

func MeasureBackupStorage(ctx context.Context, store repository.Store, box *secretbox.Box, agent *agentclient.Client, tenant repository.Tenant) (*int64, error) {
	password, err := backupPassword(ctx, store, box, tenant, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out, err := runBackupAgent(ctx, store, agent, tenant, "backup_usage", 0, map[string]any{"repository_password": password})
	if err != nil {
		return nil, err
	}
	var usage struct {
		Bytes *int64 `json:"backup_bytes"`
	}
	if json.Unmarshal([]byte(out), &usage) != nil || usage.Bytes == nil || *usage.Bytes < 0 {
		return nil, fmt.Errorf("invalid backup storage usage")
	}
	return usage.Bytes, nil
}

func runBackupAgent(ctx context.Context, store repository.Store, agent *agentclient.Client, tenant repository.Tenant, action string, id int64, input map[string]any) (string, error) {
	client, err := agentclient.ForTenant(ctx, store, agent, tenant)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: tenant.SystemID, JobID: id, Payload: raw})
	if err != nil {
		return "", err
	}
	if result.Status != "ok" {
		slog.Warn("agent did not confirm backup action", "action", action, "tenant_id", tenant.ID)
		return "", fmt.Errorf("agent did not confirm backup action")
	}
	return result.Output, nil
}

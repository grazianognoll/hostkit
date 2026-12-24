package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/placement"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const agentCallTimeout = 3 * time.Minute

type Worker struct {
	deletionCooldown    time.Duration
	deletionBilling     SubscriptionCanceler
	deletionAtPeriodEnd bool

	notifications      *notify.Service
	recreation         RecreationConfig
	recreationNotifier *alerting.Notifier
	store              repository.Store
	defaultAgent       *agentclient.Client
	logger             *slog.Logger
	secrets            *secretbox.Box
	quotaResumePercent int
	webhookClient      *http.Client
	webhookDevelopment bool
}

type routeConfirmation struct{ id, revision int64 }

type JobPayload struct {
	routing          []routeConfirmation
	ReconcileDriftID int64           `json:"reconcile_drift_id,omitempty"`
	Database         *DatabaseTarget `json:"managed_database,omitempty"`
	Action           string          `json:"action"`
	Input            json.RawMessage `json:"input"`
	SealedSecrets    bool            `json:"encrypted_fields,omitempty"`
}

func (w *Worker) ConfigureNotifications(notifications *notify.Service) {
	w.notifications = notifications
}

func NewWorker(store repository.Store, defaultAgent *agentclient.Client, logger *slog.Logger, secrets *secretbox.Box) *Worker {
	development := alerting.TenantWebhooksDevelopment()
	return &Worker{
		webhookClient:      alerting.NewTenantWebhookClient(development),
		webhookDevelopment: development,
		store:              store,
		defaultAgent:       defaultAgent,
		logger:             logger,
		secrets:            secrets,
		quotaResumePercent: 90,
	}
}

// ConfigureQuotaResume sets the same hysteresis for queued repairs and the usage loop.
func (w *Worker) ConfigureQuotaResume(percent int) { w.quotaResumePercent = percent }

func (w *Worker) Start(ctx context.Context, interval time.Duration) {
	w.loop(ctx, interval, w.ProcessOnce)
}

func (w *Worker) StartTenantDeletion(ctx context.Context, interval time.Duration) {
	w.loop(ctx, interval, w.ProcessTenantDeletionOnce)
}

func (w *Worker) StartCPanelImports(ctx context.Context, interval time.Duration) {
	w.loop(ctx, interval, w.ProcessCPanelImportOnce)
}

func (w *Worker) StartCPanelPulls(ctx context.Context, interval time.Duration) {
	w.loop(ctx, interval, w.ProcessCPanelPullOnce)
}

func (w *Worker) loop(ctx context.Context, interval time.Duration, process func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := process(ctx); err != nil && err != sql.ErrNoRows && ctx.Err() == nil {
			w.logger.Error("job worker error", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (w *Worker) ProcessOnce(ctx context.Context) error {
	return w.processNext(ctx, w.store.Jobs().ClaimNextPending)
}

func (w *Worker) ProcessTenantDeletionOnce(ctx context.Context) error {
	return w.processNext(ctx, w.store.Jobs().ClaimTenantDeletion)
}

func (w *Worker) ProcessCPanelImportOnce(ctx context.Context) error {
	return w.processNext(ctx, w.store.Jobs().ClaimCPanelImport)
}

func (w *Worker) ProcessCPanelPullOnce(ctx context.Context) error {
	return w.processNext(ctx, w.store.Jobs().ClaimCPanelPull)
}

func (w *Worker) processNext(ctx context.Context, claim func(context.Context) (repository.Job, error)) error {
	job, err := claim(ctx)
	if err != nil {
		return err
	}
	ctx, stop := w.heartbeat(ctx, job)
	defer stop()
	if job.TenantID != nil {
		if err := placement.FenceJob(ctx, w.store, job); err != nil {
			return w.finish(ctx, job, repository.JobFailed, err.Error())
		}
	}
	if job.Type == repository.TenantBackupExpiryJob {
		return w.expireTenantBackups(ctx, job)
	}
	if job.Type == repository.TenantDeletionJob {
		return w.deleteTenant(ctx, job)
	}
	var payload JobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return w.finish(ctx, job, repository.JobFailed, "invalid job payload")
	}
	if job.Type == WordPressStagingAction && payload.Action == WordPressStagingAction {
		return w.stageWordPress(ctx, job, payload)
	}
	if job.Type == WordPressUpdateAction && payload.Action == WordPressUpdateAction {
		return w.updateWordPress(ctx, job, payload)
	}
	if job.Attempts > min(job.MaxAttempts, ActionMaxAttempts(payload.Action)) {
		detail := "worker lease expired on the final attempt"
		if job.Error != nil {
			detail = *job.Error
		}
		return w.finish(ctx, job, repository.JobDead, detail)
	}

	if job.Type == WordPressInstallAction && payload.Action == WordPressInstallAction {
		return w.installWordPress(ctx, job, payload)
	}
	if payload.Action == DeployReleaseAction || payload.Action == RollbackReleaseAction {
		return w.deployRelease(ctx, job, payload)
	}
	if job.Type == cpanel.SourcePullJob && payload.Action == cpanel.SourcePullJob {
		return w.pullCPanelSource(ctx, job)
	}
	if payload.Action == cpanel.WebJob {
		return w.importCPanelWeb(ctx, job, payload)
	}

	switch payload.Action {
	case RecreateMissingAction, "mysql_set_password", "postgres_set_password", PlanMailQuotaAction, "mailcow_add_domain", "mailcow_delete_domain", "mailcow_sync_aliases", "mailcow_add_mailbox", "mailcow_edit_mailbox", "mailcow_delete_mailbox", "mysql_grant", "mysql_revoke", "mysql_set_remote", "postgres_grant", "postgres_revoke":
		if job.TenantID == nil {
			break
		}
		if payload.Action == RecreateMissingAction {
			reserved, err := w.reserveRecreation(ctx, job, payload)
			if err != nil || !reserved {
				return err
			}
		}
		var notification *jobNotification
		err := w.store.WithDatabaseTransaction(ctx, *job.TenantID, func(ctx context.Context) error {
			var err error
			notification, err = w.process(ctx, job, payload)
			return err
		})
		if err == nil && payload.Action == RecreateMissingAction {
			w.recreationAlerts(ctx, job, payload, notification)
		}
		if err == nil && notification != nil {
			w.fireWebhooks(ctx, job, notification.event, notification.detail)
		}
		return err
	}
	notification, err := w.process(ctx, job, payload)
	if err == nil && notification != nil {
		w.fireWebhooks(ctx, job, notification.event, notification.detail)
	}
	return err
}

type jobNotification struct{ event, detail string }

func (w *Worker) process(ctx context.Context, job repository.Job, payload JobPayload) (*jobNotification, error) {
	callCtx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()

	tenant, identity, err := w.scopeJob(callCtx, job, &payload)
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
	}
	if err := w.validateRepair(callCtx, tenant, payload); err != nil {
		if err == errRepairSuperseded {
			return nil, w.finish(ctx, job, repository.JobCanceled, err.Error())
		}
		return w.handleFailure(ctx, job, err.Error())
	}

	if isTenantMigrationAction(payload.Action) {
		return nil, w.runTenantMigration(ctx, job, tenant, payload)
	}
	client, err := agentclient.ForJob(callCtx, w.store, w.defaultAgent, tenant, job)
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
	}
	if payload.Action == RecreateMissingAction {
		return w.recreateMissing(ctx, job, tenant, client, payload)
	}
	if payload.Action == TenantInventoryAction {
		if err := w.reconcileTenant(callCtx, job, tenant, client); err != nil {
			return w.handleFailure(ctx, job, "tenant inventory failed")
		}
		w.recreationAlerts(ctx, job, payload, nil)
		return nil, nil
	}

	if payload.Action == DatabaseQuotaRepairAction {
		if err := w.repairDatabaseQuota(callCtx, tenant, client, payload); err != nil {
			return w.handleFailure(ctx, job, "database quota repair failed")
		}
		return nil, w.finish(ctx, job, repository.JobSucceeded, "database quota checked")
	}

	if payload.Action == postgresObjectRepairAction {
		if err := w.repairPostgresObjects(callCtx, tenant, client, payload); err != nil {
			if errors.Is(err, errRepairSuperseded) {
				return nil, w.finish(ctx, job, repository.JobCanceled, err.Error())
			}
			return w.handleFailure(ctx, job, "PostgreSQL object grant repair failed")
		}
		return nil, w.finish(ctx, job, repository.JobSucceeded, "PostgreSQL object grants reapplied")
	}

	switch payload.Action {
	case PlanDatabaseQuotaAction:
		if tenant.Status == "suspended" {
			var input struct {
				ID int64 `json:"database_id"`
			}
			if json.Unmarshal(payload.Input, &input) != nil || input.ID < 1 {
				return w.handleFailure(ctx, job, "invalid plan database target")
			}
			db, err := w.store.ManagedDatabases().ByID(callCtx, input.ID)
			if err == nil && db.TenantID == tenant.ID && db.Engine == "mysql" {
				return nil, w.deferPlanJob(ctx, job, tenant)
			}
		}
		if err := w.applyPlanDatabaseQuota(callCtx, tenant, client, payload); err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
		return nil, w.finish(ctx, job, repository.JobSucceeded, "database plan quota checked")
	case PlanMailQuotaAction:
		if err := w.applyPlanMailQuota(callCtx, tenant, client, payload); err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
		return nil, w.finish(ctx, job, repository.JobSucceeded, "mail plan quota applied")
	}

	if payload.Action == "set_container_limits" && tenant.Status == "suspended" {
		var input struct {
			Plan bool `json:"plan_reapply"`
		}
		if json.Unmarshal(payload.Input, &input) == nil && input.Plan {
			return nil, w.deferPlanJob(ctx, job, tenant)
		}
	}

	input, sensitive, err := payload.openSecrets(w.secrets, job.TenantID)
	if err != nil {
		return nil, w.finish(ctx, job, repository.JobFailed, "unable to decrypt job payload")
	}
	if payload.Action == "mailcow_add_domain" {
		var domainInput struct {
			Domain string `json:"domain"`
		}
		if json.Unmarshal(input, &domainInput) == nil {
			domain, loadErr := w.store.MailcowDomains().ByDomainName(callCtx, domainInput.Domain)
			if loadErr == nil && domain.TenantID == tenant.ID && domain.MailcowActive {
				return nil, w.finish(ctx, job, repository.JobSucceeded, "mail domain already provisioned")
			}
		}
	}
	if usesSiteEnvironment(payload.Action) {
		var private bool
		input, private, err = w.attachSiteEnvironment(callCtx, tenant.ID, input)
		if err != nil {
			return w.handleFailure(ctx, job, "could not load site environment")
		}
		sensitive = sensitive || private
	}
	var serviceStatus string
	var billingSuspension bool
	if payload.Action == "set_tenant_suspension" {
		if tenant.ServiceStatusJobID > job.ID {
			return nil, w.finish(ctx, job, repository.JobFailed, "tenant service status job superseded")
		}
		var request suspensionRequest
		if err := json.Unmarshal(input, &request); err != nil {
			return w.handleFailure(ctx, job, "invalid suspension request")
		}
		if request.Reason == "billing" {
			state, err := w.store.Billing().StripeState(callCtx, tenant.ID)
			if err != nil {
				return w.handleFailure(ctx, job, "load tenant billing state failed")
			}
			if state.PendingJob != job.ID || state.DesiredServiceStatus(tenant, time.Now().Unix()) != request.Status {
				return nil, w.finish(ctx, job, repository.JobCanceled, "billing transition no longer applies")
			}
			billingSuspension = true
		}
		input, serviceStatus, err = w.suspensionInput(callCtx, tenant, job.ID, request)
		if err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
	} else if tenant.Status == "suspended" && !allowedDuringSuspension(tenant, payload.Action) {
		return w.handleFailure(ctx, job, "tenant services are suspended")
	}
	result, err := client.Execute(callCtx, agentclient.ExecuteRequest{
		Action:  payload.Action,
		Tenant:  identity,
		JobID:   job.ID,
		Payload: input,
	})
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
	}
	if result.Status != "ok" {
		return w.handleFailure(ctx, job, "agent did not confirm the operation")
	}
	output := result.Output
	if sensitive {
		output = redacted
	}
	outputRaw, _ := json.Marshal(map[string]string{"result": output})

	// Commit panel confirmations and the fenced terminal state together. If
	// the lease was reclaimed, none of the panel confirmations can commit.
	var confirmationErr error
	err = w.store.WithDatabaseTransaction(ctx, tenant.ID, func(ctx context.Context) error {
		confirmationErr = w.confirmOperation(ctx, tenant, job, payload, input, serviceStatus, billingSuspension, result.Output)
		if confirmationErr != nil {
			return confirmationErr
		}
		return w.finish(ctx, job, repository.JobSucceeded, string(outputRaw))
	})
	if confirmationErr != nil {
		return w.handleFailure(ctx, job, confirmationErr.Error())
	}
	if err != nil {
		return nil, err
	}
	return &jobNotification{"job.succeeded", output}, nil
}

func (w *Worker) confirmOperation(ctx context.Context, tenant repository.Tenant, job repository.Job, payload JobPayload, input json.RawMessage, serviceStatus string, billingSuspension bool, output string) error {
	switch payload.Action {
	case "create_linux_user":
		return w.store.Tenants().ActivateProvisioned(ctx, tenant.ID)
	case "site_deploy", "site_start", "site_stop", "site_delete", "deploy_tenant_stack", "update_domain_routing":
		return w.confirmSiteOperation(ctx, tenant.ID, payload)
	case "mailcow_add_domain", "mailcow_delete_domain", "mailcow_sync_aliases", "mailcow_add_mailbox", "mailcow_edit_mailbox", "mailcow_delete_mailbox":
		return w.confirmMailOperation(ctx, tenant.ID, payload, output)
	case "collect_resource_usage":
		var measured struct {
			DiskBytes      *int64 `json:"disk_bytes"`
			ContainerCount int    `json:"container_count"`
		}
		var requested struct {
			DiskLimitMB int64 `json:"disk_limit_mb"`
		}
		if json.Unmarshal([]byte(output), &measured) != nil ||
			measured.DiskBytes == nil || *measured.DiskBytes < 0 || measured.ContainerCount < 0 ||
			json.Unmarshal(input, &requested) != nil {
			return fmt.Errorf("invalid agent resource usage")
		}
		_, err := w.store.ResourceUsages().Create(ctx, repository.ResourceUsage{
			TenantID: tenant.ID, DiskBytes: *measured.DiskBytes, DiskLimitBytes: requested.DiskLimitMB * 1024 * 1024,
			ContainerCount: measured.ContainerCount, MeasuredAt: time.Now().UTC(),
		})
		return err
	case "set_tenant_suspension":
		current, err := w.store.Tenants().ByID(ctx, tenant.ID)
		if err != nil {
			return err
		}
		if current.ServiceStatusJobID > job.ID {
			return fmt.Errorf("tenant service status job superseded")
		}
		if err := w.store.Tenants().ConfirmServiceStatus(ctx, tenant.ID, job.ID, serviceStatus); err != nil {
			return err
		}
		if billingSuspension || payload.ReconcileDriftID != 0 {
			if err := w.confirmBillingSuspension(ctx, tenant, job, serviceStatus, billingSuspension); err != nil {
				return err
			}
		}
		var template string
		if current.Status != "suspended" && serviceStatus == "suspended" {
			template = notify.Suspended
		} else if current.Status == "suspended" && serviceStatus != "suspended" {
			template = notify.Restored
		}
		if template != "" {
			if err := w.notifications.EnqueueTenant(ctx, fmt.Sprintf("job:%d", job.ID), template, tenant.ID, notify.Params{}); err != nil {
				return err
			}
		}
		if serviceStatus == "active" && tenant.Status == "suspended" {
			return w.enqueueDeferredPlan(ctx, tenant, job.ActorID)
		}
		return nil
	default:
		return nil
	}
}

func allowedDuringSuspension(tenant repository.Tenant, action string) bool {
	switch action {
	case "set_disk_quota", "collect_resource_usage", "collect_access_stats", "mysql_drop_database", "mysql_drop_user", "postgres_drop_database", "postgres_drop_user", "mailcow_delete_mailbox", "mailcow_delete_domain":
		return true
	case "create_linux_user":
		// Legacy panel-only suspension has no confirmed host transition. Allow
		// account provisioning so the operator can enforce it on the new host.
		return tenant.ServiceStatusJobID == 0
	default:
		return false
	}
}

func jobAction(job repository.Job) string {
	var payload JobPayload
	_ = json.Unmarshal([]byte(job.Payload), &payload)
	return payload.Action
}

func (w *Worker) handleFailure(ctx context.Context, job repository.Job, errMsg string) (*jobNotification, error) {
	if job.Attempts >= min(job.MaxAttempts, ActionMaxAttempts(jobAction(job))) {
		if err := w.finish(ctx, job, repository.JobDead, errMsg); err != nil {
			return nil, err
		}
		return &jobNotification{"job.failed", errMsg}, nil
	}
	return nil, w.store.Jobs().MarkRetry(ctx, job.ID, job.Attempts, retryDelay(job.Attempts), &errMsg)
}

func retryDelay(attempt int) time.Duration {
	ceiling := min(5*time.Minute, 5*time.Second<<min(max(attempt-1, 0), 6))
	return ceiling/2 + rand.N(ceiling/2)
}

func (w *Worker) heartbeat(ctx context.Context, job repository.Job) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(repository.WithJobOwner(ctx, job))
	go func() {
		ticker := time.NewTicker(repository.JobLease / 5)
		defer ticker.Stop()
		expires := *job.LeaseUntil
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				renewCtx, stop := context.WithTimeout(ctx, repository.JobLease/10)
				err := w.store.Jobs().Heartbeat(renewCtx, job)
				stop()
				switch {
				case err == nil:
					expires = now.Add(repository.JobLease)
				case err == repository.ErrJobChanged || !time.Now().Before(expires):
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

func (w *Worker) finish(ctx context.Context, job repository.Job, status repository.JobStatus, detail string) error {
	payload, _, _ := redactPayload(job.Payload)
	var metadata JobPayload
	_ = json.Unmarshal([]byte(job.Payload), &metadata)
	if metadata.SealedSecrets && status == repository.JobDead &&
		(job.Type == WordPressInstallAction && metadata.Action == WordPressInstallAction ||
			job.Type == WordPressStagingAction && metadata.Action == WordPressStagingAction) {
		// Keep encrypted input available to resume the same operation. API
		// reads still redact it and successful completion scrubs it.
		payload = job.Payload
	}
	finish := func(ctx context.Context) error {
		var err error
		if metadata.Database != nil {
			err = w.finishDatabase(ctx, job, *metadata.Database, metadata.Action, status, detail, payload)
		} else {
			err = w.store.Jobs().Finish(ctx, job.ID, status, payload, &detail)
		}
		if err != nil {
			return err
		}
		if metadata.Action == RecreateMissingAction && status == repository.JobDead && job.TenantID != nil {
			d, loadErr := w.store.Drift().ByID(ctx, *job.TenantID, metadata.ReconcileDriftID)
			if loadErr == nil && (d.RecreateStatus == "queued" || d.RecreateStatus == "attempting") {
				if err := w.store.Drift().SetRecreation(ctx, *job.TenantID, d.ID, "failed", false); err != nil {
					return err
				}
			}
		}
		finished, err := w.store.Jobs().ByID(ctx, job.ID)
		if err != nil {
			return err
		}
		_, err = w.store.AuditLogs().Create(ctx, repository.AuditLog{
			ActorID: job.ActorID, ActorRole: "worker", TenantID: job.TenantID,
			Action: "jobs.outcome", Target: fmt.Sprintf("job:%d", job.ID),
			Result: string(finished.Status), Metadata: "{}",
		})
		if err != nil {
			return err
		}
		if finished.Type == placement.TenantMigrationJob {
			return placement.OnMigrationJob(ctx, w.store, finished)
		}
		return nil
	}
	if job.TenantID != nil {
		err := w.store.WithDatabaseTransaction(ctx, *job.TenantID, finish)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, lookupErr := w.store.Tenants().ByID(ctx, *job.TenantID); !errors.Is(lookupErr, sql.ErrNoRows) {
			return errors.Join(err, lookupErr)
		}
		metadata.Database = nil
		status = repository.JobFailed
		detail = "job tenant no longer exists"
	}
	return finish(ctx)
}

func (w *Worker) fireWebhooks(ctx context.Context, job repository.Job, event, detail string) {
	if job.TenantID == nil {
		return
	}
	webhooks, err := w.store.Webhooks().ListByEvent(ctx, event)
	if err != nil {
		w.logger.Error("load webhooks failed", "error", err)
		return
	}
	for _, wh := range webhooks {
		if wh.TenantID != *job.TenantID {
			continue
		}
		if !eventMatches(wh.Events, event) {
			continue
		}
		go w.deliverWebhook(wh, job, event, detail)
	}
}

func (w *Worker) deliverWebhook(wh repository.Webhook, job repository.Job, event, detail string) {
	if err := alerting.ValidateTenantWebhook(wh.URL, w.webhookDevelopment); err != nil {
		w.logger.Warn("webhook delivery failed", "webhook_id", wh.ID, "error_class", "invalid_destination")
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"event": event, "job_id": job.ID, "type": job.Type,
		"detail": detail, "sent_at": time.Now().UTC().Format(time.RFC3339),
	})
	mac := hmac.New(sha256.New, []byte(wh.Secret))
	mac.Write(payload)
	sig := hex.EncodeToString(mac.Sum(nil))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh.URL, bytes.NewReader(payload))
	if err != nil {
		w.logger.Error("webhook request build failed", "webhook_id", wh.ID, "error_class", "invalid_request")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Signature", sig)
	req.Header.Set("X-Webhook-Event", event)
	resp, err := w.webhookClient.Do(req)
	if err != nil {
		w.logger.Warn("webhook delivery failed", "webhook_id", wh.ID, "error_class", "transport")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		w.logger.Warn("webhook endpoint returned error", "webhook_id", wh.ID, "status", resp.StatusCode, "error_class", "http_status")
	}
}

// eventMatches checks if event is in the comma-separated events list using exact matching.
func eventMatches(events, event string) bool {
	for _, e := range strings.Split(events, ",") {
		if strings.TrimSpace(e) == event {
			return true
		}
	}
	return false
}

// ManualJobAction permits overrides only for operations whose retry does not
// bypass the resource-specific state machine or replay destructive changes.
func ManualJobAction(action string) bool {
	switch action {
	case "collect_resource_usage", "collect_access_stats", "site_status", "set_disk_quota":
		return true
	default:
		return false
	}
}

// ActionMaxAttempts allows automatic replay only for inspected operations
// that converge on the same result or read tenant state.
func ActionMaxAttempts(action string) int {
	switch action {
	case "collect_resource_usage", "collect_access_stats", "site_status", TenantInventoryAction, DatabaseQuotaRepairAction, postgresObjectRepairAction, PlanDatabaseQuotaAction, PlanMailQuotaAction:
		return 5
	case WordPressInstallAction, WordPressUpdateAction, WordPressStagingAction, cpanel.SourcePullJob, cpanel.WebJob, "create_linux_user", "rotate_sftp_password", "set_sftp_password_auth", "sync_authorized_keys",
		"set_disk_quota", "set_container_limits", "set_tenant_suspension", "site_start", "site_stop", "site_deploy", SiteApplyEnvironment, SiteApplyRuntime,
		"mysql_create_database", "mysql_drop_database", "mysql_create_user", "mysql_set_password", "postgres_set_password", "mysql_drop_user", "mysql_grant", "mysql_revoke",
		"postgres_create_database", "postgres_drop_database", "postgres_create_user", "postgres_drop_user", "postgres_grant", "postgres_revoke",
		"mailcow_add_domain", "mailcow_edit_mailbox", "mailcow_delete_mailbox",
		"tenant_migration_stage", "tenant_migration_sync", "tenant_migration_verify", "tenant_migration_cutover", "tenant_migration_cleanup", "tenant_migration_rollback":
		return 3
	default:
		return 1
	}
}

package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const agentCallTimeout = 3 * time.Minute

type Worker struct {
	store        repository.Store
	defaultAgent *agentclient.Client
	logger       *slog.Logger
	secrets      *secretbox.Box
}

type routeConfirmation struct{ id, revision int64 }

type JobPayload struct {
	routing       []routeConfirmation
	Database      *DatabaseTarget `json:"managed_database,omitempty"`
	Action        string          `json:"action"`
	Input         json.RawMessage `json:"input"`
	SealedSecrets bool            `json:"encrypted_fields,omitempty"`
}

func NewWorker(store repository.Store, defaultAgent *agentclient.Client, logger *slog.Logger, secrets *secretbox.Box) *Worker {
	return &Worker{
		store:        store,
		defaultAgent: defaultAgent,
		logger:       logger,
		secrets:      secrets,
	}
}

func (w *Worker) Start(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := w.ProcessOnce(ctx); err != nil && err != sql.ErrNoRows {
				w.logger.Error("job worker error", "error", err)
			}
		}
	}
}

func (w *Worker) ProcessOnce(ctx context.Context) error {
	job, err := w.store.Jobs().ClaimNextPending(ctx)
	if err != nil {
		return err
	}
	var payload JobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return w.finish(ctx, job, repository.JobFailed, "invalid job payload")
	}

	switch payload.Action {
	case "mailcow_add_domain", "mailcow_delete_domain", "mailcow_sync_aliases", "mailcow_add_mailbox", "mailcow_edit_mailbox", "mailcow_delete_mailbox", "mysql_grant", "mysql_revoke", "mysql_set_remote", "postgres_grant", "postgres_revoke":
		if job.TenantID == nil {
			break
		}
		var notification *jobNotification
		err := w.store.WithDatabaseTransaction(ctx, *job.TenantID, func(ctx context.Context) error {
			var err error
			notification, err = w.process(ctx, job, payload)
			return err
		})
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
	client, err := agentclient.ForTenant(callCtx, w.store, w.defaultAgent, tenant)
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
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
	var serviceStatus string
	if payload.Action == "set_tenant_suspension" {
		if tenant.ServiceStatusJobID > job.ID {
			return nil, w.finish(ctx, job, repository.JobFailed, "tenant service status job superseded")
		}
		input, serviceStatus, err = w.suspensionInput(callCtx, tenant, job.ID, input)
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
	if payload.Database != nil && result.Status != "ok" {
		return w.handleFailure(ctx, job, "agent did not confirm the database operation")
	}
	switch payload.Action {
	case "site_deploy", "site_start", "site_stop", "site_delete", "deploy_tenant_stack", "update_domain_routing":
		if result.Status != "ok" {
			return w.handleFailure(ctx, job, "agent did not confirm the site operation")
		}
		if err := w.confirmSiteOperation(ctx, tenant.ID, payload); err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
	}
	switch payload.Action {
	case "mailcow_add_domain", "mailcow_delete_domain", "mailcow_sync_aliases", "mailcow_delete_mailbox":
		if result.Status != "ok" {
			return w.handleFailure(ctx, job, "agent did not confirm the mail operation")
		}
		if err := w.confirmMailOperation(ctx, tenant.ID, payload, result.Output); err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
	}
	if payload.Action == "collect_resource_usage" {
		var measured struct {
			DiskBytes      *int64 `json:"disk_bytes"`
			ContainerCount int    `json:"container_count"`
		}
		var requested struct {
			DiskLimitMB int64 `json:"disk_limit_mb"`
		}
		if result.Status != "ok" || json.Unmarshal([]byte(result.Output), &measured) != nil ||
			measured.DiskBytes == nil || *measured.DiskBytes < 0 || measured.ContainerCount < 0 ||
			json.Unmarshal(input, &requested) != nil {
			return w.handleFailure(ctx, job, "invalid agent resource usage")
		}
		if _, err := w.store.ResourceUsages().Create(ctx, repository.ResourceUsage{
			TenantID: tenant.ID, DiskBytes: *measured.DiskBytes, DiskLimitBytes: requested.DiskLimitMB * 1024 * 1024,
			ContainerCount: measured.ContainerCount, MeasuredAt: time.Now().UTC(),
		}); err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
	}
	if serviceStatus != "" {
		if result.Status != "ok" {
			return w.handleFailure(ctx, job, "agent did not confirm tenant service status")
		}
		if err := w.store.Tenants().ConfirmServiceStatus(ctx, tenant.ID, job.ID, serviceStatus); err != nil {
			return w.handleFailure(ctx, job, err.Error())
		}
	}
	if sensitive {
		result.Output = redacted
	}

	outputRaw, _ := json.Marshal(map[string]string{"result": result.Output})
	output := string(outputRaw)
	if err := w.finish(ctx, job, repository.JobSucceeded, output); err != nil {
		return nil, err
	}
	return &jobNotification{"job.succeeded", result.Output}, nil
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

func (w *Worker) handleFailure(ctx context.Context, job repository.Job, errMsg string) (*jobNotification, error) {
	nextAttempt := job.Attempts + 1
	maxAttempts := job.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	if nextAttempt >= maxAttempts {
		if err := w.finish(ctx, job, repository.JobFailed, errMsg); err != nil {
			return nil, err
		}
		return &jobNotification{"job.failed", errMsg}, nil
	}
	delay := time.Duration(nextAttempt*5) * time.Second
	return nil, w.store.Jobs().MarkRetry(ctx, job.ID, nextAttempt, delay, &errMsg)
}

func (w *Worker) finish(ctx context.Context, job repository.Job, status repository.JobStatus, detail string) error {
	payload, _, _ := redactPayload(job.Payload)
	var metadata JobPayload
	if json.Unmarshal([]byte(job.Payload), &metadata) == nil && metadata.Database != nil {
		return w.finishDatabase(ctx, job, *metadata.Database, metadata.Action, status, detail, payload)
	}
	return w.store.Jobs().Finish(ctx, job.ID, status, payload, &detail)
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
		w.logger.Error("webhook request build failed", "webhook_id", wh.ID, "error", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Webhook-Signature", sig)
	req.Header.Set("X-Webhook-Event", event)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.logger.Warn("webhook delivery failed", "webhook_id", wh.ID, "url", wh.URL, "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		w.logger.Warn("webhook endpoint returned error", "webhook_id", wh.ID, "status", resp.StatusCode)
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

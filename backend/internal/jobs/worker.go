package jobs

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const agentCallTimeout = 60 * time.Second

type Worker struct {
	store        repository.Store
	defaultAgent *agentclient.Client
	logger       *slog.Logger
	secrets      *secretbox.Box
}

type JobPayload struct {
	Action             string          `json:"action"`
	Input              json.RawMessage `json:"input"`
	SealedSecrets      bool            `json:"encrypted_fields,omitempty"`
	MailDomainToDelete string          `json:"mail_domain_to_delete,omitempty"`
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

func (w *Worker) agentForTenant(ctx context.Context, tenant repository.Tenant) (*agentclient.Client, error) {
	if tenant.AgentID == nil {
		return w.defaultAgent, nil
	}
	agent, err := w.store.Agents().ByID(ctx, *tenant.AgentID)
	if err != nil || agent.Status != "active" {
		return nil, fmt.Errorf("assigned tenant agent unavailable")
	}
	return agentclient.New(agent.URL, agent.Token), nil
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

	callCtx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()

	tenant, identity, err := w.scopeJob(callCtx, job, &payload)
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
	}
	client, err := w.agentForTenant(callCtx, tenant)
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
	}
	input, sensitive, err := payload.openSecrets(w.secrets, job.TenantID)
	if err != nil {
		return w.finish(ctx, job, repository.JobFailed, "unable to decrypt job payload")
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
	if sensitive {
		result.Output = redacted
	}

	outputRaw, _ := json.Marshal(map[string]string{"result": result.Output})
	output := string(outputRaw)
	if err := w.finish(ctx, job, repository.JobSucceeded, output); err != nil {
		return err
	}
	w.fireWebhooks(ctx, job, "job.succeeded", result.Output)
	return nil
}

func (w *Worker) handleFailure(ctx context.Context, job repository.Job, errMsg string) error {
	nextAttempt := job.Attempts + 1
	maxAttempts := job.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	if nextAttempt >= maxAttempts {
		if err := w.finish(ctx, job, repository.JobFailed, errMsg); err != nil {
			return err
		}
		w.fireWebhooks(ctx, job, "job.failed", errMsg)
		return nil
	}
	delay := time.Duration(nextAttempt*5) * time.Second
	return w.store.Jobs().MarkRetry(ctx, job.ID, nextAttempt, delay, &errMsg)
}

func (w *Worker) finish(ctx context.Context, job repository.Job, status repository.JobStatus, detail string) error {
	payload, _, _ := redactPayload(job.Payload)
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

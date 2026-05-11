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
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const agentCallTimeout = 60 * time.Second

type Worker struct {
	store        repository.Store
	defaultAgent *agentclient.Client
	logger       *slog.Logger
}

type JobPayload struct {
	Action string          `json:"action"`
	Input  json.RawMessage `json:"input"`
}

func NewWorker(store repository.Store, defaultAgent *agentclient.Client, logger *slog.Logger) *Worker {
	return &Worker{
		store:        store,
		defaultAgent: defaultAgent,
		logger:       logger,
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

// agentForJob resolves the correct agent client for a job based on the tenant's agent assignment.
func (w *Worker) agentForJob(ctx context.Context, job repository.Job) *agentclient.Client {
	if job.TenantID == nil {
		return w.defaultAgent
	}
	tenant, err := w.store.Tenants().ByID(ctx, *job.TenantID)
	if err != nil || tenant.AgentID == nil {
		return w.defaultAgent
	}
	agent, err := w.store.Agents().ByID(ctx, *tenant.AgentID)
	if err != nil || agent.Status != "active" {
		w.logger.Warn("tenant agent unavailable, using default", "tenant_id", *job.TenantID, "agent_id", *tenant.AgentID)
		return w.defaultAgent
	}
	return agentclient.New(agent.URL, agent.Token)
}

func (w *Worker) ProcessOnce(ctx context.Context) error {
	job, err := w.store.Jobs().ClaimNextPending(ctx)
	if err != nil {
		return err
	}
	var payload JobPayload
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		msg := "invalid job payload"
		if statusErr := w.store.Jobs().UpdateStatus(ctx, job.ID, repository.JobFailed, &msg); statusErr != nil {
			w.logger.Error("failed to mark job as failed", "job_id", job.ID, "error", statusErr)
		}
		return nil
	}

	callCtx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()

	client := w.agentForJob(ctx, job)
	result, err := client.Execute(callCtx, agentclient.ExecuteRequest{
		Action:  payload.Action,
		JobID:   job.ID,
		Payload: payload.Input,
	})
	if err != nil {
		return w.handleFailure(ctx, job, err.Error())
	}

	outputRaw, _ := json.Marshal(map[string]string{"result": result.Output})
	output := string(outputRaw)
	if err := w.store.Jobs().UpdateStatus(ctx, job.ID, repository.JobSucceeded, &output); err != nil {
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
		err := w.store.Jobs().UpdateStatus(ctx, job.ID, repository.JobFailed, &errMsg)
		w.fireWebhooks(ctx, job, "job.failed", errMsg)
		return err
	}
	delay := time.Duration(nextAttempt*5) * time.Second
	return w.store.Jobs().MarkRetry(ctx, job.ID, nextAttempt, delay, &errMsg)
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

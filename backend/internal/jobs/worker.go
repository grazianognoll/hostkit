package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type Worker struct {
	store  repository.Store
	agent  *agentclient.Client
	logger *slog.Logger
}

type JobPayload struct {
	Action string          `json:"action"`
	Input  json.RawMessage `json:"input"`
}

func NewWorker(store repository.Store, agent *agentclient.Client, logger *slog.Logger) *Worker {
	return &Worker{
		store:  store,
		agent:  agent,
		logger: logger,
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
		msg := "invalid job payload"
		_ = w.store.Jobs().UpdateStatus(ctx, job.ID, repository.JobFailed, &msg)
		return nil
	}
	result, err := w.agent.Execute(ctx, agentclient.ExecuteRequest{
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
	return nil
}

func (w *Worker) handleFailure(ctx context.Context, job repository.Job, errMsg string) error {
	nextAttempt := job.Attempts + 1
	maxAttempts := job.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 3
	}
	if nextAttempt >= maxAttempts {
		return w.store.Jobs().UpdateStatus(ctx, job.ID, repository.JobFailed, &errMsg)
	}
	delay := time.Duration(nextAttempt*5) * time.Second
	return w.store.Jobs().MarkRetry(ctx, job.ID, nextAttempt, delay, &errMsg)
}

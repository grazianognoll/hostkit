package cpanel

import (
	"context"
	"encoding/json"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const SourcePullJob = "cpanel_source_pull"

func QueuePulls(ctx context.Context, store repository.Store, actor int64, source repository.CPanelSource, accounts []string, filesLater bool) ([]repository.CPanelPull, error) {
	if len(accounts) == 0 || len(accounts) > 25 || (source.Kind == "cpanel" && (len(accounts) != 1 || accounts[0] != source.Username || filesLater)) {
		return nil, ErrSource
	}
	seen := make(map[string]bool, len(accounts))
	for _, account := range accounts {
		if !pkgacctUser.MatchString(account) || seen[account] {
			return nil, ErrSource
		}
		seen[account] = true
	}
	out := make([]repository.CPanelPull, 0, len(accounts))
	err := store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		for _, account := range accounts {
			job, err := store.Jobs().Create(ctx, repository.Job{Type: SourcePullJob, ActorID: actor, Status: repository.JobPending, MaxAttempts: 3, Payload: `{"action":"cpanel_source_pull","input":{}}`})
			if err != nil {
				return err
			}
			pull := repository.CPanelPull{JobID: job.ID, SourceID: source.ID, Account: account, FilesLater: filesLater, Phase: "queued", Status: job.Status}
			if err := store.CPanelSources().CreatePull(ctx, pull); err != nil {
				return err
			}
			metadata, _ := json.Marshal(map[string]string{"source": source.ID, "account": account})
			if _, err := store.AuditLogs().Create(ctx, repository.AuditLog{ActorID: actor, ActorRole: repository.RoleAdmin, Action: "admin.cpanel.source.queue", Target: source.ID, Result: "success", Metadata: string(metadata)}); err != nil {
				return err
			}
			out = append(out, pull)
		}
		return nil
	})
	return out, err
}

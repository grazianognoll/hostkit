package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) pullCPanelSource(ctx context.Context, job repository.Job) error {
	repo := w.store.CPanelSources()
	pull, err := repo.Pull(ctx, job.ID)
	if err != nil || job.TenantID != nil || job.ActorID < 1 {
		return w.finish(ctx, job, repository.JobDead, "invalid cPanel pull job")
	}
	if pull.Phase == "starting" {
		return w.finish(ctx, job, repository.JobDead, "backup trigger outcome unknown; inspect the source before queueing a new pull")
	}
	if pull.Phase == "ingested" || pull.Phase == "backup_requested" {
		return w.finish(ctx, job, repository.JobSucceeded, "cPanel backup step complete")
	}

	source, err := repo.ByID(ctx, pull.SourceID)
	if err != nil {
		return w.finish(ctx, job, repository.JobDead, "cPanel source unavailable")
	}
	remote, err := cpanel.OpenSource(source, w.secrets)
	if err != nil {
		return w.finish(ctx, job, repository.JobDead, err.Error())
	}
	defer remote.Close()
	run, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()

	checkpoint := func(ctx context.Context, phase string) error {
		pull.Phase = phase
		return w.store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
			return w.saveCPanelPull(ctx, job, pull)
		})
	}
	retry := func(detail string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, err := w.handleFailure(ctx, job, detail)
		return err
	}

	var transport cpanel.RestrictedSSH
	if source.Kind == "whm" {
		transport, err = cpanel.ConfiguredArchiveSSH()
		if err != nil {
			return retry("configure HOSTKIT_CPANEL_KNOWN_HOSTS for SSH host verification")
		}
		if _, _, err := cpanel.Config(); err != nil {
			return retry(err.Error())
		}
	}

	if pull.Phase == "queued" {
		if source.Kind == "whm" {
			if err := remote.CheckStart(run, pull.Account); err != nil {
				return retry(err.Error())
			}
		}
		if err := checkpoint(ctx, "starting"); err != nil {
			return err
		}
		if source.Kind == "cpanel" {
			if err := remote.StartUAPI(run); err != nil {
				return w.finish(ctx, job, repository.JobDead, "could not confirm cPanel backup trigger; inspect the source before retrying")
			}
			if err := checkpoint(ctx, "backup_requested"); err != nil {
				return err
			}
			return w.finish(ctx, job, repository.JobSucceeded, "cPanel backup requested; check the source backup list")
		}
		pull.Session, err = remote.StartWHM(run, pull.Account, pull.FilesLater)
		if err != nil {
			return w.finish(ctx, job, repository.JobDead, "could not confirm WHM backup trigger; inspect the source before retrying")
		}
		if err := checkpoint(ctx, "polling"); err != nil {
			return err
		}
	}

	if pull.Phase == "polling" {
		if err := remote.WaitWHM(run, pull.Session); err != nil {
			if errors.Is(err, cpanel.ErrRemoteBackup) {
				return w.finish(ctx, job, repository.JobDead, err.Error())
			}
			return retry("WHM backup polling interrupted")
		}
		if err := checkpoint(ctx, "downloading"); err != nil {
			return err
		}
	}
	if pull.Phase != "downloading" {
		return w.finish(ctx, job, repository.JobDead, "invalid cPanel pull checkpoint")
	}

	var item repository.CPanelImport
	var discard func()
	err = remote.Download(run, transport, pull.Account, func(reader io.Reader) error {
		var err error
		item, discard, err = cpanel.PrepareImport(run, w.store.CPanelImports(), reader)
		if err == nil {
			var plan cpanel.Plan
			if json.Unmarshal(item.Plan, &plan) != nil || plan.Account != pull.Account {
				return cpanel.ErrArchive
			}
		}
		return err
	})
	committed := false
	defer func() {
		if !committed && discard != nil {
			discard()
		}
	}()
	if errors.Is(err, cpanel.ErrRevoke) {
		return w.finish(ctx, job, repository.JobDead, cpanel.ErrRevoke.Error())
	}
	if err != nil {
		return retry("could not download or stage the WHM archive")
	}

	pull.ImportID = &item.ID
	pull.Phase = "ingested"
	err = w.store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		if err := w.store.CPanelImports().Create(ctx, item, &job.ActorID); err != nil {
			return err
		}
		return w.saveCPanelPull(ctx, job, pull)
	})
	if err != nil {
		return err
	}
	committed = true
	return w.finish(ctx, job, repository.JobSucceeded, "WHM archive staged")
}

func (w *Worker) saveCPanelPull(ctx context.Context, job repository.Job, pull repository.CPanelPull) error {
	if err := w.store.CPanelSources().Checkpoint(ctx, job, pull); err != nil {
		return err
	}
	_, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{
		ActorID: job.ActorID, ActorRole: "worker", Action: "admin.cpanel.source." + pull.Phase,
		Target: strconv.FormatInt(job.ID, 10), Result: "success", Metadata: "{}",
	})
	return err
}

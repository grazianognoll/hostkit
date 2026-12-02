package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/cpanel"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (w *Worker) restoreCPanelTLS(ctx context.Context, client *agentclient.Client, tenant repository.Tenant, item repository.CPanelImport,
	job repository.Job, websites map[int64]string, candidates []cpanel.TLSCandidate, checkpoint int,
	advance func(int, string, func(context.Context) error) error) error {
	item, err := w.store.CPanelImports().ByID(ctx, item.ID)
	if err != nil {
		return errors.New("could not load cPanel TLS progress")
	}
	if item.Checkpoint >= checkpoint+len(candidates) {
		return nil
	}
	var report []string
	if json.Unmarshal(item.RestoreReport, &report) != nil {
		return errors.New("invalid cPanel restore report")
	}
	hosts := make(map[string]int64)
	siteHosts := make(map[int64][]string)
	for siteID := range websites {
		site, err := w.store.Sites().ByID(ctx, siteID)
		if err != nil || site.TenantID != tenant.ID || site.DeploymentStatus != "draft" {
			return errors.New("cPanel TLS destination is outside the import's draft sites")
		}
		domains, err := w.store.Domains().ListBySiteID(ctx, siteID)
		if err != nil {
			return errors.New("could not load cPanel TLS domain reservations")
		}
		for _, domain := range domains {
			if domain.Active && domain.SiteID == siteID {
				hosts[domain.Hostname] = siteID
				siteHosts[siteID] = append(siteHosts[siteID], domain.Hostname)
			}
		}
	}
	for _, candidate := range candidates {
		checkpoint++
		if item.Checkpoint >= checkpoint {
			continue
		}
		site := hosts[candidate.Hostname]
		if site <= 0 {
			return errors.New("cPanel TLS hostname is outside the import tenant's domain reservations")
		}
		raw, _ := json.Marshal(map[string]any{"tenant_linux_user": tenant.SystemID, "unix_uid": tenant.UnixUID,
			"import_id": item.ID, "site_id": site, "hostname": candidate.Hostname, "site_hostnames": siteHosts[site]})
		result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: "cpanel_import_tls", Tenant: tenant.SystemID, JobID: job.ID, Payload: raw})
		if err != nil || result.Status != "ok" {
			return fmt.Errorf("could not stage archived TLS for %s", candidate.Hostname)
		}
		if strings.HasPrefix(result.Output, "ACME: ") {
			report = append(report, "Use ACME for "+candidate.Hostname+" because its archived TLS pair was not installed.")
		} else if result.Output != "archived TLS pair installed for verified deployment" {
			return errors.New("could not confirm archived TLS staging")
		}
		if err := advance(checkpoint, "cpanel.tls.stage", func(ctx context.Context) error {
			encoded, err := json.Marshal(report)
			if err != nil {
				return err
			}
			return w.store.CPanelImports().SetRestoreReport(ctx, item.ID, string(encoded))
		}); err != nil {
			return errors.New("could not record cPanel TLS checkpoint")
		}
	}
	return nil
}

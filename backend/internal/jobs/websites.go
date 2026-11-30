package jobs

import (
	"context"
	"encoding/json"
)

func (w *Worker) confirmSiteOperation(ctx context.Context, tenantID int64, payload JobPayload) error {
	var input struct {
		SiteID int64            `json:"site_id"`
		Sites  []siteDeployment `json:"sites"`
	}
	if err := json.Unmarshal(payload.Input, &input); err != nil {
		return err
	}
	switch payload.Action {
	case "site_delete":
		return w.store.Sites().DeleteConfirmed(ctx, tenantID, input.SiteID)
	case "site_stop":
		return w.store.Sites().ConfirmDeployment(ctx, tenantID, input.SiteID, "stopped")
	case "site_start", "site_deploy", "deploy_tenant_stack":
		for _, site := range input.Sites {
			if err := w.store.Sites().ConfirmDeployment(ctx, tenantID, site.ID, "active"); err != nil {
				return err
			}
		}
	case "update_domain_routing":
		for _, domain := range payload.routing {
			if err := w.store.Domains().ConfirmRouting(ctx, domain.id, domain.revision); err != nil {
				return err
			}
		}
	}
	return nil
}

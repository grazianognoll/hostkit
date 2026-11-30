package agentclient

import (
	"context"
	"fmt"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func ForTenant(ctx context.Context, store repository.Store, fallback *Client, tenant repository.Tenant) (*Client, error) {
	if tenant.AgentID == nil {
		if fallback == nil {
			return nil, fmt.Errorf("default tenant agent unavailable")
		}
		return fallback, nil
	}
	agent, err := store.Agents().ByID(ctx, *tenant.AgentID)
	if err != nil || agent.Status != "active" {
		return nil, fmt.Errorf("assigned tenant agent unavailable")
	}
	return New(agent.URL, agent.Token), nil
}

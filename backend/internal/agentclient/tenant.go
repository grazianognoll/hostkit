package agentclient

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func ForJob(ctx context.Context, store repository.Store, fallback *Client, tenant repository.Tenant, job repository.Job) (*Client, error) {
	if job.NodeID != nil {
		generation := int64(0)
		if job.PlacementGeneration != nil {
			generation = *job.PlacementGeneration
		}
		return clientForNode(ctx, store, *job.NodeID, generation)
	}
	return ForTenant(ctx, store, fallback, tenant)
}

func ForTenant(ctx context.Context, store repository.Store, fallback *Client, tenant repository.Tenant) (*Client, error) {
	placement, err := store.Placements().ByTenantID(ctx, tenant.ID)
	if err == nil && placement.WebNodeID != nil {
		return clientForNode(ctx, store, *placement.WebNodeID, placement.Generation)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("load tenant placement: %w", err)
	}
	if tenant.AgentID == nil {
		if fallback == nil {
			return nil, fmt.Errorf("default tenant agent unavailable")
		}
		return fallback, nil
	}
	return clientForNode(ctx, store, *tenant.AgentID, 0)
}

func clientForNode(ctx context.Context, store repository.Store, nodeID, generation int64) (*Client, error) {
	agent, err := store.Agents().ByID(ctx, nodeID)
	if err != nil || agent.Status != "active" || agent.State == "quarantined" {
		return nil, fmt.Errorf("assigned tenant agent unavailable")
	}
	var pins []string
	_ = json.Unmarshal([]byte(agent.SPKIPinsJSON), &pins)
	if agent.TLSSAN != "" || len(pins) > 0 || agent.SigningKeyID != "" || generation > 0 {
		return NewForNode(agent.URL, agent.Token, agent.SigningKeyID, strconv.FormatInt(agent.ID, 10), generation, agent.TLSSAN, pins), nil
	}
	return New(agent.URL, agent.Token), nil
}

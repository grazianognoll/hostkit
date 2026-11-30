package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) measureTenantUsage(ctx context.Context, tenantID int64) (repository.ResourceUsage, error) {
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return repository.ResourceUsage{}, err
	}
	limits, err := repository.TenantResourceLimits(ctx, s.store, tenantID)
	if err != nil {
		return repository.ResourceUsage{}, err
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		return repository.ResourceUsage{}, err
	}
	payload, err := json.Marshal(map[string]string{"tenant_linux_user": tenant.SystemID})
	if err != nil {
		return repository.ResourceUsage{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{
		Action: "collect_resource_usage", Tenant: tenant.SystemID, Payload: payload,
	})
	if err != nil {
		return repository.ResourceUsage{}, err
	}
	var response struct {
		DiskBytes      *int64 `json:"disk_bytes"`
		ContainerCount int    `json:"container_count"`
	}
	if result.Status != "ok" || json.Unmarshal([]byte(result.Output), &response) != nil ||
		response.DiskBytes == nil || *response.DiskBytes < 0 || response.ContainerCount < 0 {
		return repository.ResourceUsage{}, fmt.Errorf("invalid disk usage response")
	}
	return repository.ResourceUsage{
		TenantID: tenant.ID, DiskBytes: *response.DiskBytes,
		DiskLimitBytes: limits.DiskMB * 1024 * 1024,
		ContainerCount: response.ContainerCount, MeasuredAt: time.Now().UTC(),
	}, nil
}

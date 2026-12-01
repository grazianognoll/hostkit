package repository

import "context"

type ResourceLimits struct {
	CPU      int
	MemoryMB int
	PIDs     int
	DiskMB   int64
}

func TenantResourceLimits(ctx context.Context, store Store, tenantID int64) (ResourceLimits, error) {
	limits, err := EffectiveLimits(ctx, store, tenantID)
	if err != nil {
		return ResourceLimits{}, err
	}
	return ResourceLimits{CPU: int(limits["max_cpu_cores"]), MemoryMB: int(limits["max_memory_mb"]), PIDs: int(limits["max_pids"]), DiskMB: limits["max_disk_mb"]}, nil
}

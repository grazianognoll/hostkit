package repository

import "context"

type ResourceLimits struct {
	CPU      int
	MemoryMB int
	PIDs     int
	DiskMB   int64
}

// TenantResourceLimits is shared by the API and job dispatch. Bounds match
// the agent's host policy, including when the stored feature value is invalid.
func TenantResourceLimits(ctx context.Context, store Store, tenantID int64) (ResourceLimits, error) {
	limits := ResourceLimits{CPU: 2, MemoryMB: 1024, PIDs: 256, DiskMB: 10240}
	items, err := store.FeatureToggles().ListByTenantID(ctx, tenantID)
	if err != nil {
		return limits, err
	}
	for _, item := range items {
		if !item.Enabled || item.LimitValue == nil {
			continue
		}
		value := *item.LimitValue
		switch item.FeatureName {
		case "max_cpu_cores":
			limits.CPU = int(max(1, min(value, 128)))
		case "max_memory_mb":
			limits.MemoryMB = int(max(16, min(value, 262144)))
		case "max_pids":
			limits.PIDs = int(max(16, min(value, 4096)))
		case "max_disk_mb":
			limits.DiskMB = max(1, min(value, 1048576))
		}
	}
	return limits, nil
}

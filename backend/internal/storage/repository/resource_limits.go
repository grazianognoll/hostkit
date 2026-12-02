package repository

import "context"

type ResourceLimits struct {
	CPU          int
	MemoryMB     int
	PIDs         int
	DiskMB       int64
	TotalCPU     int
	TotalMemory  int
	TotalPIDs    int
	RuntimeSlots int
}

func TenantResourceLimits(ctx context.Context, store Store, tenantID int64) (ResourceLimits, error) {
	limits, err := EffectiveLimits(ctx, store, tenantID)
	if err != nil {
		return ResourceLimits{}, err
	}
	return ResourceLimits{
		CPU: limits.Get("max_cpu_cores"), MemoryMB: limits.Get("max_memory_mb"), PIDs: limits.Get("max_pids"),
		DiskMB: limits["max_disk_mb"], TotalCPU: limits.Get("total_cpu_cores"),
		TotalMemory: limits.Get("total_memory_mb"), TotalPIDs: limits.Get("total_pids"),
		RuntimeSlots: max(1, min(256, limits.Get("max_sites"))*2),
	}, nil
}

func RuntimeServices(runtime string) int {
	if runtime == "php" {
		return 2
	}
	return 1
}

func SiteServiceCount(sites []Site) int {
	count := 0
	for _, site := range sites {
		count += RuntimeServices(site.Runtime)
	}
	return count
}

func (limits Limits) FitsSiteServices(count int) bool {
	return count <= limits.SiteServiceCapacity()
}

func (limits Limits) SiteServiceCapacity() int {
	return min(limits.Get("total_cpu_cores")*100, limits.Get("total_memory_mb")/16, limits.Get("total_pids")/16)
}

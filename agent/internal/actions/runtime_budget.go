package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

type runtimeShare struct {
	cpu          float64
	memory, pids int
}

const cpuCoreNanos = 1_000_000_000
const mib = 1 << 20

func budgetShare(cpu, memory, pids int64, slots int) (runtimeShare, error) {
	if slots < 1 || slots > 512 {
		return runtimeShare{}, fmt.Errorf("invalid tenant runtime service count")
	}
	n := int64(slots)
	// Round down to hundredths of a core and whole MiB/PIDs.
	hundredths := cpu / n / (cpuCoreNanos / 100)
	memory, pids = memory/n/mib, pids/n
	if hundredths < 1 || memory < 16 || pids < 16 {
		return runtimeShare{}, fmt.Errorf("tenant runtime budget cannot accommodate the requested services")
	}
	return runtimeShare{float64(hundredths) / 100, int(memory), int(pids)}, nil
}

type runtimeContainer struct {
	ID         string `json:"Id"`
	State      struct{ Running bool }
	Config     struct{ Labels map[string]string }
	HostConfig struct {
		NanoCPUs, Memory int64
		PidsLimit        int64
	}
}

// Keep the configured share stable across targeted deployments, and count
// existing containers at their actual limits during upgrades and plan changes.
func (e *Executor) allocateRuntime(ctx context.Context, home string, req containerInput, replacing, retiring map[string]bool, legacy int) (*runtimeShare, []string, error) {
	if req.TotalCPU < 1 || req.TotalCPU > 128 || req.TotalMemory < 16 || req.TotalMemory > 262144 || req.TotalPIDs < 16 || req.TotalPIDs > 4096 {
		return nil, nil, fmt.Errorf("invalid tenant runtime budget")
	}
	cpu, memory, pids := int64(req.TotalCPU)*cpuCoreNanos, int64(req.TotalMemory)*mib, int64(req.TotalPIDs)
	requested := max(req.RuntimeServices, len(replacing))
	if req.RuntimeSlots < 1 || req.RuntimeSlots > 512 || requested < 1 || requested > 512 {
		return nil, nil, fmt.Errorf("invalid tenant runtime service count")
	}
	capacity := min(max(req.RuntimeSlots, requested), req.TotalCPU*100, req.TotalMemory/16, req.TotalPIDs/16)
	if legacy > 0 {
		capacity, requested = legacy, legacy
	}
	if requested > capacity {
		return nil, nil, fmt.Errorf("tenant runtime budget cannot accommodate the requested services")
	}
	share, err := budgetShare(cpu, memory, pids, capacity)
	if err != nil {
		return nil, nil, err
	}
	raw, err := e.listContainers(ctx, req.Tenant, home, "--all", "--no-trunc", "--quiet")
	if err != nil {
		return nil, nil, err
	}
	ids := strings.Fields(string(raw))
	if len(ids) == 0 {
		return &share, nil, nil
	}
	expected := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !containerIDPattern.MatchString(id) || expected[id] {
			return nil, nil, fmt.Errorf("invalid Docker container identity")
		}
		expected[id] = true
	}
	raw, err = e.host.run(ctx, "", nil, nil, "docker", append([]string{"container", "inspect", "--"}, ids...)...)
	if err != nil {
		return nil, nil, err
	}
	var containers []runtimeContainer
	if json.Unmarshal(raw, &containers) != nil || len(containers) != len(ids) {
		return nil, nil, fmt.Errorf("invalid Docker runtime resource inventory")
	}
	var replaced []runtimeContainer
	matched := make(map[string]bool)
	for _, container := range containers {
		labels := container.Config.Labels
		if !expected[container.ID] || labels["com.docker.compose.project"] != composeProject(req.Tenant) || labels["com.docker.compose.project.working_dir"] != home {
			return nil, nil, fmt.Errorf("Docker container does not match tenant project")
		}
		delete(expected, container.ID)
		service := labels["com.docker.compose.service"]
		if replacing[service] || retiring[service] {
			if matched[service] || labels["com.docker.compose.oneoff"] == "True" {
				return nil, nil, fmt.Errorf("unexpected duplicate or one-off tenant service")
			}
			matched[service] = true
			if replacing[service] && container.State.Running {
				replaced = append(replaced, container)
			}
			continue
		}
		limits := container.HostConfig
		if limits.NanoCPUs <= 0 || limits.Memory <= 0 || limits.PidsLimit <= 0 ||
			limits.NanoCPUs > cpu || limits.Memory > memory || limits.PidsLimit > pids {
			return nil, nil, fmt.Errorf("existing containers exceed tenant runtime budget")
		}
		cpu, memory, pids = cpu-limits.NanoCPUs, memory-limits.Memory, pids-limits.PidsLimit
	}
	remaining, err := budgetShare(cpu, memory, pids, len(replacing))
	if err != nil {
		return nil, nil, err
	}
	share.cpu = min(share.cpu, remaining.cpu)
	share.memory = min(share.memory, remaining.memory)
	share.pids = min(share.pids, remaining.pids)
	perCPU := int64(math.Round(share.cpu * cpuCoreNanos))
	perMemory, perPIDs := int64(share.memory)*mib, int64(share.pids)
	n := int64(len(replacing))
	cpu, memory, pids = cpu-n*perCPU, memory-n*perMemory, pids-n*perPIDs
	stop := make([]string, 0, len(replaced))
	needsStop := false
	for _, container := range replaced {
		stop = append(stop, container.ID)
		old := container.HostConfig
		extraCPU, extraMemory, extraPIDs := max(0, old.NanoCPUs-perCPU), max(0, old.Memory-perMemory), max(0, old.PidsLimit-perPIDs)
		if old.NanoCPUs <= 0 || old.Memory <= 0 || old.PidsLimit <= 0 || extraCPU > cpu || extraMemory > memory || extraPIDs > pids {
			needsStop = true
			break
		}
		cpu, memory, pids = cpu-extraCPU, memory-extraMemory, pids-extraPIDs
	}
	if needsStop {
		stop = stop[:0]
		for _, container := range replaced {
			stop = append(stop, container.ID)
		}
		return &share, stop, nil
	}
	return &share, nil, nil
}

func (e *Executor) stopRuntimeTransition(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := e.host.run(ctx, "", nil, nil, "docker", append([]string{"stop", "--"}, ids...)...)
	return err
}

func replacingSiteServices(sites []siteDeployment) map[string]bool {
	services := make(map[string]bool)
	for _, site := range sites {
		services[fmt.Sprintf("site-%d-web", site.ID)] = true
		if site.Runtime == "php" {
			services[fmt.Sprintf("site-%d-fpm", site.ID)] = true
		}
	}
	return services
}

func deployedRuntimeShare(manifest siteManifest) (*runtimeShare, error) {
	share := runtimeShare{128, 262144, 4096}
	for _, service := range manifest.Services {
		var memory int
		if _, err := fmt.Sscanf(service.Memory, "%dm", &memory); err != nil {
			return nil, err
		}
		if service.CPU < .01 || memory < 16 || service.PIDs < 16 {
			return nil, fmt.Errorf("invalid deployed resource limits")
		}
		share.cpu = min(share.cpu, service.CPU)
		share.memory = min(share.memory, memory)
		share.pids = min(share.pids, service.PIDs)
	}
	return &share, nil
}

package actions

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestRuntimeBudgetSharesPHPServicesAndCountsExistingLimits(t *testing.T) {
	const home = "/srv/clients/" + backupTestTenant
	req := containerInput{AccountInput: AccountInput{Tenant: backupTestTenant}, TotalCPU: 1, TotalMemory: 128, TotalPIDs: 64, RuntimeSlots: 4, RuntimeServices: 3}
	services := replacingSiteServices([]siteDeployment{{ID: 12, Runtime: "php"}})
	if len(services) != 2 {
		t.Fatal("PHP must reserve two services")
	}
	id := strings.Repeat("a", 64)
	var existing runtimeContainer
	existing.ID = id
	existing.Config.Labels = map[string]string{
		"com.docker.compose.project":             backupTestTenant,
		"com.docker.compose.project.working_dir": home,
		"com.docker.compose.service":             "site-11-web",
	}
	existing.HostConfig.NanoCPUs = 500_000_000
	existing.HostConfig.Memory = 64 * mib
	existing.HostConfig.PidsLimit = 32
	executor := &Executor{host: fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if name != "docker" {
			t.Fatalf("unexpected tool %s", name)
		}
		if args[0] == "ps" {
			return []byte(id), nil
		}
		if !reflect.DeepEqual(args, []string{"container", "inspect", "--", id}) {
			t.Fatalf("unexpected command %v", args)
		}
		return json.Marshal([]runtimeContainer{existing})
	})}
	share, stop, err := executor.allocateRuntime(t.Context(), home, req, services, nil, 0)
	if err != nil || *share != (runtimeShare{.25, 32, 16}) || len(stop) != 0 {
		t.Fatalf("share %v, stop %v, error %v", share, stop, err)
	}
	existing.HostConfig.PidsLimit++
	if _, _, err := executor.allocateRuntime(t.Context(), home, req, services, nil, 0); err == nil {
		t.Fatal("accepted deployment with insufficient PIDs")
	}
	existing.Config.Labels["com.docker.compose.project"] = backupOtherTenant
	if _, _, err := executor.allocateRuntime(t.Context(), home, req, services, nil, 0); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("foreign inventory error = %v", err)
	}
	existing.Config.Labels["com.docker.compose.project"] = backupTestTenant
	existing.Config.Labels["com.docker.compose.service"] = "site-12-web"
	existing.State.Running = true
	existing.HostConfig.NanoCPUs = 2 * cpuCoreNanos
	if _, stop, err := executor.allocateRuntime(t.Context(), home, req, services, nil, 0); err != nil || !reflect.DeepEqual(stop, []string{id}) {
		t.Fatalf("unsafe transition was not stopped: %v %v", stop, err)
	}
	existing.Config.Labels["com.docker.compose.service"] = "site-12-fpm"
	req.RuntimeServices, req.TotalPIDs = 1, 16
	static := replacingSiteServices([]siteDeployment{{ID: 12, Runtime: "static"}})
	if _, _, err := executor.allocateRuntime(t.Context(), home, req, static, map[string]bool{"site-12-fpm": true}, 0); err != nil {
		t.Fatalf("old FPM scheduled for removal blocked a downgrade to static: %v", err)
	}
	req.RuntimeServices = 5
	if _, _, err := executor.allocateRuntime(t.Context(), home, req, services, nil, 0); err == nil {
		t.Fatal("accepted more reservations than the budget permits")
	}
}

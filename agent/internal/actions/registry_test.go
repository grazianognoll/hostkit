package actions

import "testing"

func TestRegistryContainsExpectedAction(t *testing.T) {
	t.Parallel()

	registry := NewRegistry()
	if !registry.IsAllowed(ActionRotateSFTPPassword) {
		t.Fatalf("expected %q to be allowed", ActionRotateSFTPPassword)
	}
	for _, action := range []string{ActionSiteRestart, ActionSiteLogs, ActionSiteApplyEnvironment, ActionSiteApplyRuntime} {
		if !registry.IsAllowed(action) {
			t.Fatalf("%s missing from allowlist", action)
		}
	}
	if registry.IsAllowed("rm_rf_everything") {
		t.Fatal("unexpected unsafe action in allowlist")
	}
}

package actions

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestPrerequisitesRequireServiceIdentityAndFixedInput(t *testing.T) {
	e := NewExecutor(NewRegistry(), "/srv/clients", nil)
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("untrusted diagnostic request reached a host command")
		return nil, nil
	})
	for _, tc := range []struct{ tenant, payload string }{
		{"t0000000000000001", "{}"}, {"hostkit-mail-health", "{}"},
		{"hostkit-doctor", `{"path":"--help"}`}, {"hostkit-doctor", "null"},
	} {
		if _, err := e.ExecuteContext(t.Context(), ActionDoctor, tc.tenant, json.RawMessage(tc.payload)); err == nil {
			t.Fatalf("accepted invalid diagnostics request %+v", tc)
		}
	}
}

func TestPrerequisiteResults(t *testing.T) {
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "xfs")
	t.Setenv("HOSTKIT_QUOTA_MOUNT", "/srv")
	e := NewExecutor(NewRegistry(), "/srv/clients", nil)
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, bin string, args ...string) ([]byte, error) {
		switch bin {
		case "docker", "mysql", "mysqldump", "pg_restore", "psql":
			return []byte("available"), nil
		case "pg_dump":
			return nil, commandError{bin, 127}
		case "restic":
			return []byte("restic " + resticVersion + " test"), nil
		case "findmnt":
			return []byte("/srv xfs rw,prjquota"), nil
		case "xfs_quota":
			if strings.Join(args, " ") != "-x -c state -p -- /srv" {
				t.Fatalf("unexpected quota query: %v", args)
			}
			return []byte("Enforcement: ON"), nil
		default:
			t.Fatalf("unexpected command %q", bin)
			return nil, nil
		}
	})
	output, err := e.ExecuteContext(t.Context(), ActionDoctor, "hostkit-doctor", json.RawMessage("{}"))
	var checks map[string]string
	if err != nil || json.Unmarshal([]byte(output), &checks) != nil || checks["docker"] != "ok" || checks["restic"] != "ok" || checks["quota"] != "ok" || checks["pg_dump"] != "unavailable" {
		t.Fatalf("checks=%v, err=%v", checks, err)
	}
	t.Setenv("HOSTKIT_QUOTA_MOUNT", "/srv/other")
	if got := e.checkQuotaMount(t.Context()); got == "ok" {
		t.Fatal("wrong mount accepted")
	}
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "none")
	t.Setenv("HOSTKIT_ALLOW_UNQUOTAED", "")
	if got := e.checkQuotaMount(t.Context()); got != "hard_quota_required" {
		t.Fatalf("quota without override = %q", got)
	}
	t.Setenv("HOSTKIT_ALLOW_UNQUOTAED", "1")
	if got := e.checkQuotaMount(t.Context()); got != "measurement_only" {
		t.Fatalf("measurement mode: %s", got)
	}
}

func TestQuotaReadinessRequiresServiceIdentityAndOverride(t *testing.T) {
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "none")
	t.Setenv("HOSTKIT_ALLOW_UNQUOTAED", "0")
	if _, err := e.ExecuteContext(t.Context(), ActionQuotaReadiness, "hostkit-doctor", json.RawMessage("{}")); err == nil {
		t.Fatal("reported ready without hard quotas")
	}
	t.Setenv("HOSTKIT_ALLOW_UNQUOTAED", "1")
	if out, err := e.ExecuteContext(t.Context(), ActionQuotaReadiness, "hostkit-doctor", json.RawMessage("{}")); err != nil || out != "measurement_only" {
		t.Fatalf("measurement-only override: %q %v", out, err)
	}
	if _, err := e.ExecuteContext(t.Context(), ActionQuotaReadiness, backupTestTenant, json.RawMessage("{}")); err == nil {
		t.Fatal("tenant called a host diagnostics action")
	}
}

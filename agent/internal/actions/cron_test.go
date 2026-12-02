package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCronRunContainerScopeAndPolicy(t *testing.T) {
	for _, mode := range []string{"owned", "foreign-label", "foreign-path", "foreign-site", "wrong-user", "signed-tenant-mismatch", "no-budget", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOSTKIT_AGENT_MODE", "")
			root := t.TempDir()
			home := filepath.Join(root, isolationTenant)
			for _, dir := range []string{".hostkit", sitePublicPath(7)} {
				if err := os.MkdirAll(filepath.Join(home, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(home, ".hostkit/development-uid"), []byte("20000"), 0600); err != nil {
				t.Fatal(err)
			}
			networkName := siteNetworkName(isolationTenant, 7, "db")
			env := []siteEnvFile{{Path: "./" + filepath.ToSlash(siteEnvPath(7)), Format: "raw"}}
			site := siteManifest{Services: map[string]siteService{"site-7-web": {
				composeService: limitedService(siteNodeImage, "20000", 1, 512, 128),
				Volumes:        []siteBind{readOnlySiteBind(sitePublicPath(7), siteWebRoot)},
				EnvFile:        env,
			}}, Networks: map[string]siteNetwork{"site-7-db": {Name: networkName, External: true}}}
			disk, _ := yaml.Marshal(site)
			if err := os.WriteFile(filepath.Join(home, siteManifestPath(7)), disk, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, siteEnvPath(7)), []byte("TOKEN=current-secret\n"), 0600); err != nil {
				t.Fatal(err)
			}
			id, oneOff, image := strings.Repeat("a", 64), strings.Repeat("b", 64), "sha256:"+strings.Repeat("c", 64)
			executed, removed := false, false
			command := `node task.js; printf '%s' "$TOKEN"`
			e := NewExecutor(NewRegistry(), root, nil)
			e.host = fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, exe string, args ...string) ([]byte, error) {
				if exe == "getent" {
					return fmt.Appendf(nil, "%s:x:20000:20000::%s:%s\n", isolationTenant, home, tenantShell), nil
				}
				if exe != "docker" {
					t.Fatalf("unexpected executable: %s", exe)
				}
				arg := strings.Join(args, " ")
				if strings.Contains(arg, command) || strings.Contains(arg, "current-secret") {
					t.Fatal("cron command or environment leaked into host argv")
				}
				switch {
				case args[0] == "ps" && strings.Contains(arg, "{{json"):
					return json.Marshal(home)
				case args[0] == "ps" && strings.Contains(arg, "service="+cronService):
					if executed && !removed {
						return []byte(oneOff), nil
					}
					return nil, nil
				case args[0] == "ps":
					if !strings.Contains(arg, "project="+isolationTenant) || !strings.Contains(arg, "working_dir="+home) {
						t.Fatal("unscoped Docker discovery")
					}
					return []byte(id), nil
				case slices.Equal(args[:2], []string{"container", "inspect"}):
					target := args[len(args)-1]
					labels := map[string]string{
						"com.docker.compose.project": isolationTenant, "com.docker.compose.project.working_dir": home,
						"com.docker.compose.service": "site-7-web", "com.docker.compose.oneoff": "False",
					}
					user, cpus := "20000:20000", int64(1e9)
					if mode == "no-budget" {
						cpus = 8e9
					}
					if target == oneOff {
						labels["com.docker.compose.service"], labels["com.docker.compose.oneoff"] = cronService, "True"
					}
					switch mode {
					case "foreign-label":
						labels["com.docker.compose.project"] = "t0000000000000002"
					case "foreign-path":
						labels["com.docker.compose.project.working_dir"] = "/unrelated"
					case "wrong-user":
						user = "0:0"
					}
					return json.Marshal([]map[string]any{{
						"Id": target, "Image": image, "State": map[string]bool{"Running": true},
						"Config":     map[string]any{"Labels": labels, "User": user, "Env": []string{"TOKEN=previous-secret"}},
						"HostConfig": map[string]any{"NanoCpus": cpus, "Memory": 512 << 20, "PidsLimit": 128},
					}})
				case slices.Equal(args[:2], []string{"network", "ls"}):
					return []byte("network-id"), nil
				case slices.Equal(args[:2], []string{"network", "inspect"}):
					return fmt.Appendf(nil, `{"Id":"network-id","Driver":"bridge","Internal":true,"Labels":{"%s":%q},"IPAM":{"Config":[{"Subnet":"172.30.128.0/28"}]}}`, siteNetworkOwner, networkName), nil
				case args[0] == "compose":
					executed = true
					data, err := io.ReadAll(input)
					if err != nil || string(data) != command+"\n" {
						t.Fatal("tenant command did not stay on stdin")
					}
					raw, err := os.ReadFile(filepath.Join(home, ".hostkit/cron-run.yml"))
					if err != nil {
						t.Fatal(err)
					}
					var generated siteManifest
					if yaml.Unmarshal(raw, &generated) != nil {
						t.Fatal("invalid generated Compose")
					}
					svc := generated.Services[cronService]
					if svc.User != "20000:20000" || !svc.ReadOnly || !svc.Init || svc.Restart != "no" ||
						svc.Image != image || svc.CPU <= 0 || svc.Memory == "" || svc.PIDs < 16 ||
						!slices.Equal(svc.Security, []string{"no-new-privileges:true"}) || !slices.Equal(svc.Drop, []string{"ALL"}) ||
						!slices.Equal(svc.EnvFile, env) || !slices.Equal(svc.Volumes, site.Services["site-7-web"].Volumes) ||
						!slices.Equal(svc.Networks, []string{"site-7-db"}) || svc.Labels["traefik.enable"] != "false" ||
						svc.Logging.Driver != "none" || strings.Contains(string(raw), command) || strings.Contains(string(raw), "current-secret") {
						t.Fatal("cron service has incorrect isolation policy")
					}
					if mode == "timeout" {
						return nil, commandError{"docker", 137}
					}
					return []byte("user-visible current-secret previous-secret"), nil
				case slices.Equal(args, []string{"container", "rm", "--force", "--", oneOff}):
					removed = true
					return nil, nil
				default:
					t.Fatalf("unexpected Docker operation: %v", args)
					return nil, nil
				}
			})
			signedTenant, siteID := isolationTenant, int64(7)
			if mode == "signed-tenant-mismatch" {
				signedTenant = "t0000000000000002"
			}
			if mode == "foreign-site" {
				siteID = 8
			}
			payload, _ := json.Marshal(cronInput{siteCommandInput: siteCommandInput{AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, SiteID: siteID},
				Command: command, Timeout: 1, TotalCPU: 8, TotalMemory: 5120, TotalPIDs: 1280, Slots: 10})
			result, err := e.Execute(ActionCronRun, signedTenant, payload)
			switch mode {
			case "owned":
				if err != nil || !executed || !removed || !strings.Contains(result, "user-visible [REDACTED] [REDACTED]") {
					t.Fatalf("scoped execution failed: %v", err)
				}
			case "timeout":
				if err != nil || !executed || !removed || !strings.Contains(result, "timed_out") {
					t.Fatalf("timeout didn't remove cron container: %v", err)
				}
			default:
				if err == nil || executed || removed {
					t.Fatalf("unexpected execution for %s", mode)
				}
				if mode == "signed-tenant-mismatch" && !errors.Is(err, ErrScope) {
					t.Fatalf("signed tenant mismatch produced %v", err)
				}
			}
		})
	}
}

func TestCronOutputNeverReturnsPartialEnvironmentValue(t *testing.T) {
	var output cronOutput
	text := strings.Repeat("0", cronOutputLimit-3) + "tok" + "en"
	_, _ = io.WriteString(&output, text)
	if got := output.mask([]string{"token"}); !output.cut || len(got) != cronOutputLimit-3 || strings.Contains(got, "tok") {
		t.Fatal("output exceeded the limit or leaked a partial secret")
	}
}

func TestCronDeletionCancelsOnlyTheSignedTenant(t *testing.T) {
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	e.host = fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		return nil, errors.New("host unavailable")
	})
	otherTenant := "t0000000000000002"
	active, finish, err := e.cronRuns.start(t.Context(), isolationTenant)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	other, finishOther, err := e.cronRuns.start(t.Context(), otherTenant)
	if err != nil {
		t.Fatal(err)
	}
	defer finishOther()

	suspended := true
	valid, err := json.Marshal(suspensionInput{
		AccountInput: AccountInput{Tenant: isolationTenant, UID: 20000}, JobID: 1, Suspended: &suspended,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		tenant string
		input  json.RawMessage
	}{
		{otherTenant, valid},
		{isolationTenant, json.RawMessage(`{"tenant_linux_user":"t0000000000000001","unix_uid":-1,"job_id":1,"suspended":true}`)},
	} {
		if _, err := e.Execute(ActionTenantDeletionSuspend, request.tenant, request.input); err == nil {
			t.Fatal("invalid deletion accepted")
		}
		if active.Err() != nil || other.Err() != nil {
			t.Fatal("invalid deletion canceled a run")
		}
	}

	// The fake executor can fail suspension after admission. Cancellation must
	// still happen, and it must leave the foreign run alone.
	_, _ = e.Execute(ActionTenantDeletionSuspend, isolationTenant, valid)
	if !errors.Is(active.Err(), context.Canceled) || other.Err() != nil {
		t.Fatal("deletion did not cancel only its tenant's run")
	}
	stop := e.cronRuns.suspend(isolationTenant)
	defer stop()
	if _, _, err := e.cronRuns.start(t.Context(), isolationTenant); err == nil {
		t.Fatal("cron started while deletion was waiting for the operation lock")
	}
}

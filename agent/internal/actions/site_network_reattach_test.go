package actions

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestReconcileReattachesSharedDatabasesToSiteNetworks(t *testing.T) {
	network := siteNetworkName(isolationTenant, 7, "db")
	attached := map[string][]string{}
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, command string, args ...string) ([]byte, error) {
		if command != "docker" {
			t.Fatalf("unexpected command %s %v", command, args)
		}
		switch args[0] {
		case "network":
			switch args[1] {
			case "ls":
				if slices.Contains(args, "label="+siteNetworkOwner) {
					return []byte(network + "\nhostkit-" + isolationTenant + "-site-7-edge\n"), nil
				}
				if slices.Contains(args, "name=^"+network+"$") {
					return []byte("db-net\n"), nil
				}
				t.Fatalf("unexpected network ls %v", args)
			case "inspect":
				return json.Marshal(siteBridge{
					ID: "db-net", Driver: "bridge", Internal: true,
					Labels: map[string]string{siteNetworkOwner: network},
					IPAM: struct {
						Config []struct{ Subnet string }
					}{Config: []struct{ Subnet string }{{Subnet: "172.30.128.0/28"}}},
				})
			case "connect":
				if args[len(args)-2] != network {
					t.Fatalf("connected foreign network: %v", args)
				}
				container := args[len(args)-1]
				alias := ""
				if i := slices.Index(args, "--alias"); i >= 0 {
					alias = args[i+1]
				}
				attached[container] = append(attached[container], alias)
				return nil, nil
			default:
				t.Fatalf("unexpected network mutation %v", args)
			}
		case "container":
			name := args[len(args)-1]
			if strings.Contains(args[3], "State.Running") {
				if name == "hostkit-site-mysql" || name == "hostkit-site-postgres" {
					return []byte("true\n"), nil
				}
				return nil, commandError{command, 1}
			}
			return json.Marshal(map[string]any{})
		}
		t.Fatalf("unexpected docker command %v", args)
		return nil, nil
	})
	if err := e.ReattachSiteDatabaseNetworks(t.Context(), isolationTenant); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(attached["hostkit-site-mysql"], []string{"mysql"}) || !slices.Equal(attached["hostkit-site-postgres"], []string{"customer-postgres"}) {
		t.Fatalf("shared databases were not reattached: %#v", attached)
	}
}

func TestReattachSkipsMissingDatabaseContainers(t *testing.T) {
	e := NewExecutor(NewRegistry(), t.TempDir(), nil)
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, command string, args ...string) ([]byte, error) {
		if command == "docker" && args[0] == "network" && args[1] == "ls" {
			return nil, nil
		}
		if command == "docker" && args[0] == "container" {
			return nil, commandError{command, 1}
		}
		t.Fatalf("unexpected command %s %v", command, args)
		return nil, nil
	})
	if err := e.ReattachSiteDatabaseNetworks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
}

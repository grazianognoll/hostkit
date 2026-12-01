package actions

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestSiteBridgeRejectsForeignOwnership(t *testing.T) {
	name := siteNetworkName(isolationTenant, 9, "edge")
	e := &Executor{host: fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, command string, args ...string) ([]byte, error) {
		if command != "docker" || args[0] != "network" {
			t.Fatalf("unexpected command %s %v", command, args)
		}
		switch args[1] {
		case "ls":
			if !slices.Contains(args, "name=^"+name+"$") {
				t.Fatal(args)
			}
			return []byte("known-id\n"), nil
		case "inspect":
			return json.Marshal(siteBridge{ID: "known-id", Driver: "bridge", Labels: map[string]string{siteNetworkOwner: siteNetworkName("t0000000000000002", 9, "edge")}})
		default:
			t.Fatalf("unexpected mutation %v", args)
			return nil, nil
		}
	})}
	if err := e.ensureSiteNetworks(t.Context(), isolationTenant, siteDeployment{ID: 9, Runtime: "static"}); err == nil || !strings.Contains(err.Error(), "ownership") {
		t.Fatalf("foreign network accepted: %v", err)
	}
	if err := e.removeSiteNetworks(t.Context(), isolationTenant, 9); err == nil {
		t.Fatal("foreign network deletion accepted")
	}
}

func TestSiteNetworksAndSocketStaySiteScoped(t *testing.T) {
	for _, runtime := range []string{"php", "node", "static"} {
		version := map[string]string{"php": "8.4", "node": "22"}[runtime]
		first, config, err := renderSite(isolationTenant, siteDeployment{ID: 1, Runtime: runtime, Version: version}, "20000", 1, 128, 64)
		if err != nil {
			t.Fatal(err)
		}
		second, _, err := renderSite("t0000000000000002", siteDeployment{ID: 2, Runtime: runtime, Version: version}, "20001", 1, 128, 64)
		if err != nil {
			t.Fatal(err)
		}
		for key, net := range first.Networks {
			if second.Networks[key].Name != "" || net.Name == siteEdgeNetwork || net.Name == "hostkit-db" {
				t.Fatalf("%s uses a shared network: %s", runtime, net.Name)
			}
		}
		if runtime == "php" {
			fpm, web := first.Services["site-1-fpm"], first.Services["site-1-web"]
			if !slices.Equal(fpm.Networks, []string{"site-1-db"}) || !slices.Equal(web.Networks, []string{"site-1-edge"}) {
				t.Fatalf("unexpected FPM and nginx attachments: %v %v", fpm.Networks, web.Networks)
			}
			for path, conf := range config {
				if strings.HasSuffix(path, "fpm.conf") && !strings.Contains(conf, "listen = /run/hostkit-fpm/site.sock\nlisten.mode = 0600") {
					t.Fatal("FastCGI must listen on the per-site socket")
				}
			}
		}
	}
}

func TestInfrastructureContainerNameCannotSupplyDockerFlags(t *testing.T) {
	e := &Executor{host: fakeHost(func(context.Context, string, io.Reader, []string, string, ...string) ([]byte, error) {
		t.Fatal("invalid name reached Docker")
		return nil, nil
	})}
	if err := e.attachSiteEndpoint(t.Context(), "hostkit-scope", bridgeEndpoint{container: "--privileged"}); err == nil {
		t.Fatal("accepted invalid infrastructure name")
	}
}

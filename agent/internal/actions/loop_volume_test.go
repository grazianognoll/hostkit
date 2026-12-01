package actions

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestLoopVolumeLifecycle(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clients, volumeRoot := filepath.Join(base, "clients"), filepath.Join(base, "volumes")
	account := AccountInput{Tenant: isolationTenant, UID: 20000}
	home := filepath.Join(clients, account.Tenant)
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(volumeRoot, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	image := filepath.Join(volumeRoot, account.Tenant+".img")
	e := NewExecutor(NewRegistry(), clients, nil)
	e.loops = &loopVolumes{status: "ok", root: volumeRoot}
	mounted, formatted, resized := false, false, false
	dev := "/dev/loop4"
	e.host = fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if input != nil {
			t.Fatalf("unexpected stdin for %s", name)
		}
		switch name {
		case "fallocate":
			if len(args) != 4 || args[0] != "--length" || args[2] != "--" || filepath.Dir(args[3]) != volumeRoot {
				t.Fatalf("unsafe allocation: %v", args)
			}
			size, err := strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return nil, os.Truncate(args[3], size)
		case "mkfs.ext4":
			if !slices.Equal(args[:len(args)-1], []string{"-q", "-m", "0", "-F", "--"}) || filepath.Dir(args[len(args)-1]) != volumeRoot {
				t.Fatalf("unsafe format: %v", args)
			}
			formatted = true
		case "findmnt":
			if args[len(args)-1] != home {
				t.Fatalf("foreign mount lookup: %v", args)
			}
			if !mounted {
				return nil, commandError{name, 1}
			}
			return []byte(dev + " ext4\n"), nil
		case "losetup":
			switch args[0] {
			case "--find":
				if !formatted || args[len(args)-1] != image {
					t.Fatalf("attached unmanaged image: %v", args)
				}
				return []byte(dev + "\n"), nil
			case "--list":
				if args[len(args)-1] != image {
					t.Fatalf("looked up foreign image: %v", args)
				}
				return []byte(dev + "\n"), nil
			case "--detach", "--set-capacity":
				if !slices.Equal(args[1:], []string{dev}) {
					t.Fatalf("unexpected loop device: %v", args)
				}
			default:
				t.Fatalf("unexpected losetup arguments: %v", args)
			}
		case "mount":
			if !slices.Equal(args, []string{"-t", "ext4", "-o", "nodev,nosuid", "--", dev, home}) {
				t.Fatalf("unsafe mount: %v", args)
			}
			mounted = true
		case "resize2fs":
			if !slices.Equal(args, []string{"--", dev}) {
				t.Fatalf("unsafe resize: %v", args)
			}
			resized = true
		default:
			t.Fatalf("unexpected host command: %s %v", name, args)
		}
		return nil, nil
	})
	for _, bad := range []int64{-1, 0, 1, minLoopMB - 1, maxDiskMB + 1} {
		if err := e.prepareTenantVolume(t.Context(), account, bad, true); err == nil {
			t.Fatalf("accepted invalid image limit %d", bad)
		}
	}
	if err := e.prepareTenantVolume(t.Context(), AccountInput{Tenant: "../foreign", UID: account.UID}, 32, true); err == nil {
		t.Fatal("accepted an out-of-scope tenant path")
	}
	if err := e.prepareTenantVolume(t.Context(), account, 32, true); err != nil || !mounted || !formatted {
		t.Fatalf("volume not formatted and mounted: %v", err)
	}
	if err := e.prepareTenantVolume(t.Context(), account, 64, false); err != nil || !resized {
		t.Fatalf("volume not grown: %v", err)
	}
	if info, err := loopImageInfo(image); err != nil || info.Size() != 64*1024*1024 {
		t.Fatalf("unexpected volume after resize: %v %v", info, err)
	}
	if err := e.prepareTenantVolume(t.Context(), account, 32, false); err == nil {
		t.Fatal("shrink accepted without offline migration")
	}
	mounted = false
	if err := e.checkTenantVolume(t.Context(), account.Tenant); err == nil {
		t.Fatal("existing volume loss went undetected")
	}
}

func TestContainerQuotaFallback(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clients, volume := filepath.Join(base, "clients"), filepath.Join(base, "volume")
	for _, dir := range []string{clients, volume} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "loop")
	t.Setenv("HOSTKIT_VOLUME_ROOT", volume)
	t.Setenv("HOSTKIT_LOOP_ENABLED", "1")
	e := NewExecutor(NewRegistry(), clients, nil)
	e.host = fakeHost(func(_ context.Context, _ string, _ io.Reader, _ []string, name string, args ...string) ([]byte, error) {
		if name != "findmnt" || !slices.Equal(args, []string{"-nro", "PROPAGATION", "--mountpoint", clients}) {
			return nil, fmt.Errorf("unexpected host command")
		}
		return []byte("private\n"), nil
	})
	if err := e.PrepareHost(t.Context()); err != nil {
		t.Fatal(err)
	}
	status := e.containerReadiness()
	if status["quota_backend"] != "measure" || status["quota"] != "measurement_only" ||
		status["mount_propagation"] != "false" || status["quota_detail"] == "" {
		t.Fatalf("fallback not reported: %v", status)
	}
	t.Setenv("HOSTKIT_QUOTA_BACKEND", "ext4")
	if err := e.PrepareHost(t.Context()); err == nil {
		t.Fatal("Linux UID quota backend permitted in container mode")
	}
}

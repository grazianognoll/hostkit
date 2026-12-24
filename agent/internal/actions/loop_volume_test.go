package actions

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	var deviceBytes, fsBytes int64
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
			info, err := os.Stat(args[len(args)-1])
			if err != nil {
				t.Fatal(err)
			}
			deviceBytes, fsBytes = info.Size(), info.Size()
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
			case "--detach":
				if !slices.Equal(args[1:], []string{dev}) {
					t.Fatalf("unexpected loop device: %v", args)
				}
			case "--set-capacity":
				if !slices.Equal(args[1:], []string{dev}) {
					t.Fatalf("unexpected loop device: %v", args)
				}
				info, err := loopImageInfo(image)
				if err != nil {
					t.Fatal(err)
				}
				deviceBytes = info.Size()
			default:
				t.Fatalf("unexpected losetup arguments: %v", args)
			}
		case "mount":
			if !slices.Equal(args, []string{"-t", "ext4", "-o", "nodev,nosuid", "--", dev, home}) {
				t.Fatalf("unsafe mount: %v", args)
			}
			mounted = true
		case "blockdev":
			if !slices.Equal(args, []string{"--getsize64", dev}) {
				t.Fatalf("unsafe device size query: %v", args)
			}
			return []byte(strconv.FormatInt(deviceBytes, 10) + "\n"), nil
		case "tune2fs":
			if !slices.Equal(args, []string{"-l", dev}) {
				t.Fatalf("unsafe filesystem query: %v", args)
			}
			return ext4SizeDump(fsBytes), nil
		case "resize2fs":
			if !slices.Equal(args, []string{"--", dev}) {
				t.Fatalf("unsafe resize: %v", args)
			}
			resized = true
			fsBytes = deviceBytes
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
	if err := os.Chmod(image, 0600); err != nil {
		t.Fatal(err)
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

func ext4SizeDump(bytes int64) []byte {
	return []byte(fmt.Sprintf("Block count:              %d\nBlock size:               4096\n", bytes/4096))
}

func TestParseExt4Size(t *testing.T) {
	got, err := parseExt4Size([]byte("Block count:              131072\nBlock size:               4096\n"))
	if err != nil || got != 512*1024*1024 {
		t.Fatalf("parsed size = %d, %v", got, err)
	}
	if _, err := parseExt4Size([]byte("Block size: 4096\n")); err == nil {
		t.Fatal("accepted incomplete tune2fs output")
	}
}

type loopVolumeFixture struct {
	t           *testing.T
	e           *Executor
	account     AccountInput
	home, image string
	dev         string
	deviceBytes int64
	fsBytes     int64
	fail        string
	resized     bool
}

func newLoopVolumeFixture(t *testing.T, imageMB, deviceMB, fsMB int64) *loopVolumeFixture {
	t.Helper()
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
	image := filepath.Join(volumeRoot, account.Tenant+".img")
	file, err := os.OpenFile(image, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(imageMB * 1024 * 1024); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_HOST_MODE", "container")
	fx := &loopVolumeFixture{
		t: t, account: account, home: home, image: image, dev: "/dev/loop4",
		deviceBytes: deviceMB * 1024 * 1024, fsBytes: fsMB * 1024 * 1024,
	}
	e := NewExecutor(NewRegistry(), clients, nil)
	e.loops = &loopVolumes{status: "ok", root: volumeRoot}
	e.host = fakeHost(fx.run)
	fx.e = e
	return fx
}

func (fx *loopVolumeFixture) run(_ context.Context, _ string, input io.Reader, _ []string, name string, args ...string) ([]byte, error) {
	fx.t.Helper()
	if input != nil {
		fx.t.Fatalf("unexpected stdin for %s", name)
	}
	switch name {
	case "fallocate":
		if len(args) != 4 || args[0] != "--length" || args[2] != "--" || args[3] != fx.image {
			fx.t.Fatalf("unsafe allocation: %v", args)
		}
		if fx.fail == "fallocate" {
			return nil, commandError{name, 1}
		}
		size, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			fx.t.Fatal(err)
		}
		return nil, os.Truncate(fx.image, size)
	case "findmnt":
		if args[len(args)-1] != fx.home {
			fx.t.Fatalf("foreign mount lookup: %v", args)
		}
		return []byte(fx.dev + " ext4\n"), nil
	case "losetup":
		switch args[0] {
		case "--list":
			if args[len(args)-1] != fx.image {
				fx.t.Fatalf("looked up foreign image: %v", args)
			}
			return []byte(fx.dev + "\n"), nil
		case "--set-capacity":
			if !slices.Equal(args[1:], []string{fx.dev}) {
				fx.t.Fatalf("unexpected loop device: %v", args)
			}
			if fx.fail == "losetup" {
				return nil, commandError{name, 1}
			}
			info, err := loopImageInfo(fx.image)
			if err != nil {
				fx.t.Fatal(err)
			}
			fx.deviceBytes = info.Size()
		default:
			fx.t.Fatalf("unexpected losetup arguments: %v", args)
		}
	case "blockdev":
		if !slices.Equal(args, []string{"--getsize64", fx.dev}) {
			fx.t.Fatalf("unsafe device size query: %v", args)
		}
		return []byte(strconv.FormatInt(fx.deviceBytes, 10) + "\n"), nil
	case "tune2fs":
		if !slices.Equal(args, []string{"-l", fx.dev}) {
			fx.t.Fatalf("unsafe filesystem query: %v", args)
		}
		return ext4SizeDump(fx.fsBytes), nil
	case "resize2fs":
		if !slices.Equal(args, []string{"--", fx.dev}) {
			fx.t.Fatalf("unsafe resize: %v", args)
		}
		if fx.fail == "resize2fs" {
			return nil, commandError{name, 1}
		}
		fx.resized = true
		if fx.fail != "short-resize" {
			fx.fsBytes = fx.deviceBytes
		}
	default:
		fx.t.Fatalf("unexpected host command: %s %v", name, args)
	}
	return nil, nil
}

func TestLoopVolumeRetryGrowsFilesystemWhenImageAndDeviceAlreadyMatchTarget(t *testing.T) {
	fx := newLoopVolumeFixture(t, 200, 200, 128)
	if err := fx.e.checkTenantVolume(t.Context(), fx.account.Tenant); err != nil {
		t.Fatalf("quota check rejected a half-resized volume: %v", err)
	}
	if !fx.resized || fx.fsBytes != 200*1024*1024 {
		t.Fatalf("quota check left filesystem at %d", fx.fsBytes)
	}
	fx = newLoopVolumeFixture(t, 200, 200, 128)
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 200, false); err != nil {
		t.Fatalf("retry after half-resize failed: %v", err)
	}
	if !fx.resized || fx.fsBytes != 200*1024*1024 || fx.deviceBytes != 200*1024*1024 {
		t.Fatalf("retry did not finish ext4 resize: resized=%v fs=%d dev=%d", fx.resized, fx.fsBytes, fx.deviceBytes)
	}
}

func TestLoopVolumePartialResizeRecovery(t *testing.T) {
	fx := newLoopVolumeFixture(t, 64, 32, 32)
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 64, false); err != nil {
		t.Fatalf("partial resize was not recovered: %v", err)
	}
	if !fx.resized || fx.fsBytes != 64*1024*1024 || fx.deviceBytes != 64*1024*1024 {
		t.Fatalf("filesystem not grown after partial resize: resized=%v fs=%d dev=%d", fx.resized, fx.fsBytes, fx.deviceBytes)
	}
	fx.resized = false
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 64, false); err != nil || fx.resized {
		t.Fatalf("idempotent resize retried work: %v resized=%v", err, fx.resized)
	}
}

func TestLoopVolumeQuotaCheckHealsSplitBrain(t *testing.T) {
	fx := newLoopVolumeFixture(t, 64, 32, 32)
	if err := fx.e.checkTenantVolume(t.Context(), fx.account.Tenant); err != nil {
		t.Fatalf("quota check did not heal split-brain volume: %v", err)
	}
	if !fx.resized || fx.fsBytes != 64*1024*1024 {
		t.Fatalf("quota check left filesystem at %d", fx.fsBytes)
	}
}

func TestLoopVolumeResizeErrorsAreRetryable(t *testing.T) {
	fx := newLoopVolumeFixture(t, 32, 32, 32)
	fx.fail = "resize2fs"
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 64, false); err == nil || !strings.Contains(err.Error(), "grow ext4 filesystem") {
		t.Fatalf("resize failure was not actionable: %v", err)
	}
	if info, err := loopImageInfo(fx.image); err != nil || info.Size() != 64*1024*1024 {
		t.Fatalf("image size after failed resize: %v %v", info, err)
	}
	if fx.fsBytes != 32*1024*1024 {
		t.Fatalf("failed resize changed filesystem size to %d", fx.fsBytes)
	}
	fx.fail = ""
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 64, false); err != nil || fx.fsBytes != 64*1024*1024 {
		t.Fatalf("retry after failed resize: %v fs=%d", err, fx.fsBytes)
	}

	fx = newLoopVolumeFixture(t, 64, 32, 32)
	fx.fail = "losetup"
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 64, false); err == nil || !strings.Contains(err.Error(), "refresh loop device capacity") {
		t.Fatalf("capacity refresh failure was not actionable: %v", err)
	}
	fx.fail = "short-resize"
	if err := fx.e.prepareTenantVolume(t.Context(), fx.account, 64, false); err == nil || !strings.Contains(err.Error(), "ext4 filesystem is") {
		t.Fatalf("incomplete filesystem grow was accepted: %v", err)
	}
}

func TestLoopVolumeInventoryReportsFilesystemSize(t *testing.T) {
	fx := newLoopVolumeFixture(t, 64, 32, 32)
	section, err := fx.e.inventoryLoopQuota(t.Context(), fx.account.Tenant)
	if err != nil || section["user_kib"] != "32768" || section["project_kib"] != "32768" {
		t.Fatalf("partial filesystem inventory: %v %v", section, err)
	}
}

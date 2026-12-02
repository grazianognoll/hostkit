package deployarchive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStage(t *testing.T) {
	for _, tc := range []struct {
		name, path, contents string
		tarType              byte
		mode                 os.FileMode
		change               func(*Limits)
		want                 error
	}{
		{name: "regular", path: "dist/index.html", contents: "content"},
		{name: "traversal", path: "../escape", want: ErrInvalid},
		{name: "absolute", path: "/escape", want: ErrInvalid},
		{name: "backslash", path: "dist\\index", want: ErrInvalid},
		{name: "symlink", path: "link", tarType: tar.TypeSymlink, mode: os.ModeSymlink, want: ErrInvalid},
		{name: "setuid", path: "app", mode: os.ModeSetuid, want: ErrInvalid},
		{name: "device", path: "device", tarType: tar.TypeChar, mode: os.ModeDevice, want: ErrInvalid},
		{name: "expansion", path: "bomb", contents: strings.Repeat("a", 1<<17), change: func(l *Limits) { l.ExpansionRatio = 4 }, want: ErrLimit},
		{name: "decoded size", path: "large", contents: strings.Repeat("a", 8192), change: func(l *Limits) { l.UncompressedBytes = 4096 }, want: ErrLimit},
		{name: "compressed size", path: "large", contents: "small", change: func(l *Limits) { l.CompressedBytes = 8 }, want: ErrLimit},
		{name: "implicit directories", path: "a/b/c/d", change: func(l *Limits) { l.Entries = 3 }, want: ErrLimit},
		{name: "hardlink", path: "hardlink", tarType: tar.TypeLink, want: ErrInvalid},
	} {
		for _, format := range []string{"zip", "tar.gz"} {
			if tc.tarType == tar.TypeLink && format == "zip" {
				continue
			}
			t.Run(format+"/"+tc.name, func(t *testing.T) {
				parent := t.TempDir()
				archive := fixture(t, format, tc.path, tc.contents, tc.tarType, tc.mode)
				limits := Limits{1 << 20, 1 << 20, 10, 100}
				if tc.change != nil {
					tc.change(&limits)
				}
				dir, size, err := Stage(t.Context(), parent, archive, format, limits)
				if !errors.Is(err, tc.want) {
					t.Fatalf("stage error = %v, want %v", err, tc.want)
				}
				if tc.want != nil {
					entries, err := os.ReadDir(parent)
					if err != nil || len(entries) != 0 {
						t.Fatalf("failed staging leaked files: %v, %v", entries, err)
					}
					return
				}
				data, err := os.ReadFile(filepath.Join(dir, tc.path))
				if err != nil || string(data) != tc.contents || size != int64(len(data)) {
					t.Fatalf("staged file = %q, size = %d, error = %v", data, size, err)
				}
			})
		}
	}
}

func TestStageCancelled(t *testing.T) {
	archive := fixture(t, "tar.gz", "index.html", "content", 0, 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Stage(ctx, t.TempDir(), archive, "tar.gz", Limits{1 << 20, 1 << 20, 10, 100}); !errors.Is(err, context.Canceled) {
		t.Fatalf("stage error = %v", err)
	}
}

func fixture(t *testing.T, format, name, contents string, tarType byte, mode os.FileMode) *os.File {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "upload-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if format == "zip" {
		writer := zip.NewWriter(file)
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0644 | mode)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return file
	}
	compressed := gzip.NewWriter(file)
	writer := tar.NewWriter(compressed)
	header := &tar.Header{Name: name, Typeflag: tarType, Mode: 0644, Size: int64(len(contents))}
	if mode&os.ModeSetuid != 0 {
		header.Mode |= 04000
	}
	if tarType == tar.TypeSymlink || tarType == tar.TypeLink {
		header.Linkname = "../escape"
	}
	if err := writer.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte(contents)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestZipDirectoryRejectsMisreportedCount(t *testing.T) {
	file := fixture(t, "zip", "index.html", "content", 0, 0)
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	// Set both EOCD counts to zero while the central directory contains a file.
	if _, err := file.WriteAt([]byte{0, 0, 0, 0}, info.Size()-22+8); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Stage(t.Context(), t.TempDir(), file, "zip", Limits{1 << 20, 1 << 20, 10, 100}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stage error = %v", err)
	}
}

func TestTarRejectsConcatenatedGzipMembers(t *testing.T) {
	file := fixture(t, "tar.gz", "index.html", "content", 0, 0)
	extra := gzip.NewWriter(file)
	if _, err := extra.Write([]byte("hidden member")); err != nil {
		t.Fatal(err)
	}
	if err := extra.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Stage(t.Context(), t.TempDir(), file, "tar.gz", Limits{1 << 20, 1 << 20, 10, 100}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("stage error = %v", err)
	}
}

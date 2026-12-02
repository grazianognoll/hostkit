package wordpress

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyAndExtract(t *testing.T) {
	for _, tt := range []struct {
		name  string
		extra string
		bad   bool
	}{
		{name: "official layout"},
		{name: "wrong digest", bad: true},
		{name: "path traversal", extra: "wordpress/../../escaped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var data bytes.Buffer
			writer := zip.NewWriter(&data)
			names := []string{"wordpress/index.php", "wordpress/wp-settings.php", "wordpress/wp-includes/version.php"}
			if tt.extra != "" {
				names = append(names, tt.extra)
			}
			for _, name := range names {
				entry, err := writer.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := entry.Write([]byte("fixture")); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			sum := sha1.Sum(data.Bytes())
			digest := hex.EncodeToString(sum[:])
			if tt.bad {
				digest = strings.Repeat("0", sha1.Size*2)
			}
			parent := t.TempDir()
			stage, err := verifyAndExtract(context.Background(), parent, &data, digest)
			if tt.bad || tt.extra != "" {
				if err == nil {
					t.Fatal("accepted invalid archive")
				}
				if tt.bad && !strings.Contains(err.Error(), "checksum mismatch") {
					t.Fatalf("unexpected error: %v", err)
				}
				if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
					t.Fatalf("staging files left behind: %v, %v", entries, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(stage, "wordpress", "index.php")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRedirectHostPinning(t *testing.T) {
	for target, allowed := range map[string]bool{
		"https://downloads.wordpress.org/release/wordpress.zip": true,
		"https://downloads.wordpress.org.evil.example/core.zip": false,
		"http://downloads.wordpress.org/core.zip":               false,
		"https://downloads.wordpress.org:8443/core.zip":         false,
		"https://user@downloads.wordpress.org/core.zip":         false,
		"https://127.0.0.1/core.zip":                            false,
		"https://example.com/core.zip":                          false,
	} {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		if got := checkRedirect(&http.Request{URL: u}, nil) == nil; got != allowed {
			t.Errorf("redirect to %s allowed = %t", target, got)
		}
	}
}

func TestConfigEscapesCredentialsAndRotatesSalts(t *testing.T) {
	db := DatabaseConfig{Name: "name';die();#", User: "user", Password: `\';echo "$injected";`, Host: "mysql"}
	first, second := string(Config(db)), string(Config(db))
	for _, want := range []string{
		`define('DB_NAME', 'name\';die();#');`,
		`define('DB_PASSWORD', '\\\';echo "$injected";');`,
		`define('DISALLOW_FILE_EDIT', true);`,
		`define('WP_AUTO_UPDATE_CORE', 'minor');`,
	} {
		if !strings.Contains(first, want) {
			t.Errorf("missing %q", want)
		}
	}
	if first == second {
		t.Fatal("generated identical salts")
	}
}

func TestMirrorRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	const name = "wordpress-7.1.5.zip"
	if err := os.WriteFile(filepath.Join(dir, "real.zip"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.zip", filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	file, err := openMirror(dir, name)
	if err == nil {
		file.Close()
		t.Fatal("accepted a symlink as a mirror archive")
	}
	file, err = openMirror(dir, "real.zip")
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
}

func TestVerifyAndExtractCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	parent := t.TempDir()
	if _, err := verifyAndExtract(ctx, parent, strings.NewReader("data"), strings.Repeat("0", sha1.Size*2)); err != context.Canceled {
		t.Fatalf("expected cancellation, got %v", err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging files left behind: %v, %v", entries, err)
	}
}

package actions

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDatabaseImportChecksEmptyStageAndValidatesResult(t *testing.T) {
	for _, engine := range []string{"mysql", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			dir := trustedTestBackupDir(t)
			stage := t.TempDir()
			source := backupAsset{Kind: engine, Name: backupTestTenant + "_live"}
			target := backupAsset{Kind: engine, Name: backupTestTenant + "_stage"}
			t.Setenv("BACKUP_DB_IMPORT_CREDENTIALS", dir)
			t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
			t.Setenv("MYSQL_HOST", "mysql")
			t.Setenv("HOSTKIT_CUSTOMER_PG_HOST", "customer-postgres")
			if err := os.WriteFile(filepath.Join(dir, engine+"-"+target.Name+".json"), []byte(`{"user":"`+backupTestTenant+`_import","password":"private-key"}`), 0600); err != nil {
				t.Fatal(err)
			}
			suffix := ".sql"
			if engine == "postgres" {
				suffix = ".dump"
			}
			if err := os.Mkdir(filepath.Join(stage, "data"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(stage, "data", source.Name+suffix), []byte("fixture dump"), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(stage)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()

			for _, occupied := range []bool{true, false} {
				calls := 0
				executor := &Executor{host: fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, command string, args ...string) ([]byte, error) {
					calls++
					argv := strings.Join(args, " ")
					if !strings.Contains(argv, target.Name) || strings.Contains(argv, source.Name) || strings.Contains(argv, "private-key") || strings.Contains(argv, "--clean") {
						t.Fatalf("unsafe %s arguments %s", command, argv)
					}
					body, err := io.ReadAll(input)
					if err != nil {
						t.Fatal(err)
					}
					switch calls {
					case 1, 3:
						query := mysqlImportInventory
						if engine == "postgres" {
							query = postgresImportInventory
						}
						if string(body) != query+"\n" {
							t.Fatalf("probe %d: %q", calls, body)
						}
						if occupied || calls == 3 {
							return []byte("1\n"), nil
						}
						return []byte("0\n"), nil
					case 2:
						if string(body) != "fixture dump" {
							t.Fatalf("unexpected dump %q", body)
						}
						return nil, nil
					default:
						t.Fatalf("unexpected call %d", calls)
						return nil, nil
					}
				})}
				err := executor.importBackupDatabase(t.Context(), t.TempDir(), root, source, target)
				if occupied && (err == nil || !strings.Contains(err.Error(), "empty") || calls != 1) {
					t.Fatalf("occupied stage calls=%d, err=%v", calls, err)
				}
				if !occupied && (err != nil || calls != 3) {
					t.Fatalf("fresh stage calls=%d, err=%v", calls, err)
				}
			}
		})
	}
}

func TestMailboxImportResumeAndAmbiguousAppend(t *testing.T) {
	path := t.TempDir()
	open := func() *os.Root {
		root, err := os.OpenRoot(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := ensureClientDir(root); err != nil {
			t.Fatal(err)
		}
		return root
	}
	in := backupInput{Target: "local", Snapshot: strings.Repeat("a", 64), Asset: backupAsset{ID: 5}}
	root := open()
	calls := 0
	success := func() error { calls++; return nil }
	if got := resumeMailboxImport(root, in, "first@example.test", 1, success); got != "completed" {
		t.Fatal(got)
	}
	if got := resumeMailboxImport(root, in, "second@example.test", 2, func() error { return errors.New("partial append") }); got != "needs operator review" {
		t.Fatal(got)
	}
	root.Close()
	root = open()
	defer root.Close()
	for _, tc := range []struct {
		address string
		id      int64
		want    string
	}{
		{"first@example.test", 1, "already completed"},
		{"second@example.test", 2, "needs operator review"},
		{"third@example.test", 3, "completed"},
		{"first@example.test", 4, "completed"},
	} {
		if got := resumeMailboxImport(root, in, tc.address, tc.id, success); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.address, got, tc.want)
		}
	}
	if calls != 3 {
		t.Fatalf("append ran %d times", calls)
	}
}

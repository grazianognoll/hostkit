package migrator

import (
	"io/fs"
	"testing"
	"testing/fstest"
)

func TestListMigrationFiles(t *testing.T) {
	t.Parallel()

	testFS := fstest.MapFS{
		"migrations/0001_init.sql":       {Data: []byte("SELECT 1;")},
		"migrations/0002_add_jobs.sql":   {Data: []byte("SELECT 1;")},
		"migrations/README.txt":          {Data: []byte("ignore")},
		"migrations/nested/0003_bad.sql": {Data: []byte("ignore")},
	}

	files, err := listMigrationFiles(fs.FS(testFS))
	if err != nil {
		t.Fatalf("listMigrationFiles() error = %v", err)
	}

	if len(files) != 2 {
		t.Fatalf("expected 2 sql files, got %d", len(files))
	}
	if files[0] != "0001_init.sql" || files[1] != "0002_add_jobs.sql" {
		t.Fatalf("unexpected order: %#v", files)
	}
}

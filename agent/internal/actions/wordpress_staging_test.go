package actions

import (
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestStagingSearchReplaceArgs(t *testing.T) {
	args, err := stagingSearchReplace("blog.example.test", "staging.example.test")
	if err != nil || !slices.Equal(args, []string{"search-replace", "https://blog.example.test", "https://staging.example.test", "--all-tables", "--skip-columns=guid"}) {
		t.Fatalf("unexpected search-replace arguments: %v, %v", args, err)
	}
	for _, host := range []string{"--all-tables", "x.example.test\n--skip-plugins", "example.test/a", "a.example.test:443", "blog.example.test", "evil.test`", "evil.test;id"} {
		if _, err := stagingSearchReplace(host, "blog.example.test"); err == nil {
			t.Errorf("accepted source %q", host)
		}
		if _, err := stagingSearchReplace("blog.example.test", host); err == nil {
			t.Errorf("accepted destination %q", host)
		}
	}
}

func TestStagingRouteKeepsAuthenticationOnTLS(t *testing.T) {
	labels := map[string]string{}
	const host = "staging.example.test"
	if err := applyDomainRoutes(labels, "test", []string{host}, nil, false); err != nil {
		t.Fatal(err)
	}
	hash := "$2a$10$" + strings.Repeat("a", 53)
	if err := applyStagingRoutes(labels, "test", hash); err != nil {
		t.Fatal(err)
	}
	if got := labels["traefik.http.middlewares.test-staging-auth.basicauth.users"]; got != "staging:"+strings.ReplaceAll(hash, "$", "$$") {
		t.Fatalf("invalid Compose escaping: %q", got)
	}
	if labels["traefik.http.middlewares.test-staging.headers.customresponseheaders.X-Robots-Tag"] != "noindex" ||
		!strings.Contains(labels["traefik.http.routers.test-d0.middlewares"], "test-staging-auth") ||
		strings.Contains(labels["traefik.http.routers.test-d0-http.middlewares"], "test-staging-auth") {
		t.Fatalf("staging router protection is incorrect: %v", labels)
	}
	if err := applyStagingRoutes(labels, "test", "bad,another:hash"); err == nil {
		t.Fatal("accepted malformed authentication label")
	}
}

func TestStagingDatabaseScope(t *testing.T) {
	var req wordpressInstallInput
	req.Tenant = isolationTenant
	req.DBName = req.Tenant + "_db"
	req.DBUser = req.Tenant + "_user"
	if err := validateStagingDatabase(req); err != nil {
		t.Fatal(err)
	}
	req.DBName = "t0000000000000002_db"
	if err := validateStagingDatabase(req); err == nil {
		t.Fatal("accepted foreign database")
	}
	req.DBName = req.Tenant + "_db"
	req.DBUser = "t0000000000000002_user"
	if err := validateStagingDatabase(req); err == nil {
		t.Fatal("accepted foreign database user")
	}
}

func TestStagingDatabaseTransferUsesSeparateScopedAccounts(t *testing.T) {
	t.Setenv("HOSTKIT_DB_ALLOW_UNVERIFIED_TLS", "1")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_CA", "")
	t.Setenv("HOSTKIT_MYSQL_ADMIN_PASSWORD", "operator-secret")
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	src := wordpressInstallInput{DBName: isolationTenant + "_source"}
	dst := wordpressInstallInput{DBName: isolationTenant + "_destination"}
	const dump = "CREATE TABLE wp_options (id int);\n"
	var scopes []string
	host := fakeHost(func(_ context.Context, _ string, input io.Reader, _ []string, exe string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "operator-secret") {
			t.Fatal("secret in argv")
		}
		if exe == "mysqldump" {
			if !slices.Equal(args[len(args)-2:], []string{"--", src.DBName}) || slices.Contains(args, "--databases") || slices.Contains(args, "--add-drop-database") {
				t.Fatalf("invalid portable dump argv: %v", args)
			}
			return []byte(dump), nil
		}
		body, err := io.ReadAll(input)
		if err != nil {
			t.Fatal(err)
		}
		sql := string(body)
		switch {
		case strings.HasPrefix(sql, "SELECT SUBSTRING_INDEX"):
			return []byte("172.31.250.2\n"), nil
		case strings.HasPrefix(sql, "SELECT EXISTS"):
			return []byte("0\n"), nil
		case strings.HasPrefix(sql, "GRANT ALL"):
			for _, db := range []string{src.DBName, dst.DBName} {
				if strings.Contains(sql, "`"+mysqlGrantDatabase(db)+"`.*") {
					scopes = append(scopes, db)
				}
			}
		case strings.HasPrefix(sql, "DROP DATABASE"):
			if strings.Contains(sql, src.DBName) || !strings.Contains(sql, "USE `"+dst.DBName+"`;\n"+dump) ||
				!slices.Contains(args, "--binary-mode") || !slices.Contains(args, "--local-infile=0") {
				t.Fatalf("unscoped importer: %v", args)
			}
		}
		return nil, nil
	})
	e := Executor{files: root, host: host}
	if err := e.copyStagingDatabase(t.Context(), src, dst, ".", &wordpressCopyBudget{bytes: 1024}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(scopes, []string{src.DBName, dst.DBName}) {
		t.Fatalf("database accounts were not schema scoped: %v", scopes)
	}
	if _, err := root.Lstat("transfer.sql"); !os.IsNotExist(err) {
		t.Fatal("temporary transfer dump was retained")
	}
}

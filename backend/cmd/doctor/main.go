package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend"
	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/api"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/storage"
	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

type report struct{ failed bool }

func (r *report) item(level, check, detail string) {
	fmt.Printf("%-4s %-24s %s\n", level, check, detail)
	r.failed = r.failed || level == "FAIL"
}

func (r *report) check(name string, condition bool, failure string) {
	if condition {
		r.item("PASS", name, "ok")
	} else {
		r.item("FAIL", name, failure)
	}
}

func endpoint(raw string, origin bool) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "https" && u.Scheme != "http") || (origin && u.Path != "") {
		return nil, false
	}
	return u, true
}

func strongSecret(value string) bool {
	return len(value) >= 32 && !strings.HasPrefix(value, "replace-with-") && !strings.ContainsAny(value, " \t\r\n")
}

func main() {
	r := report{}
	r.run()
	if r.failed {
		os.Exit(1)
	}
}

func (r *report) run() {
	mode := agentclient.HostMode()
	if mode == "systemd" || mode == "container" {
		r.item("PASS", "HOSTKIT_HOST_MODE", mode)
	} else {
		r.item("FAIL", "HOSTKIT_HOST_MODE", "set systemd or container")
	}
	shared, key, encryption := os.Getenv("AGENT_SHARED_TOKEN"), os.Getenv("AGENT_SIGNING_KEY"), os.Getenv("HOSTKIT_SECRET_KEY")
	r.check("AGENT_SHARED_TOKEN", strongSecret(shared), "set an independent random secret of at least 32 characters")
	r.check("AGENT_SIGNING_KEY", strongSecret(key) && key != shared, "set a separate random signing key of at least 32 characters")
	r.check("HOSTKIT_SECRET_KEY", strongSecret(encryption) && encryption != key && encryption != shared, "set and escrow a distinct persistent key of at least 32 characters")

	agentURL := os.Getenv("AGENT_URL")
	agentEndpoint, agentOK := endpoint(agentURL, false)
	r.check("AGENT_URL", agentOK, "set a valid HTTPS agent URL without credentials")
	if agentOK && agentEndpoint.Scheme == "http" {
		if os.Getenv("AGENT_ALLOW_INSECURE_HTTP") == "1" && (os.Getenv("COOKIE_INSECURE") == "1" || mode == "container") {
			r.item("WARN", "agent mTLS", "signed agent requests are transported over HTTP")
		} else {
			r.item("FAIL", "agent mTLS", "production requires verified mutual TLS")
		}
	}
	rpid, origin := os.Getenv("WEBAUTHN_RPID"), os.Getenv("WEBAUTHN_ORIGIN")
	u, valid := endpoint(origin, true)
	r.check("WebAuthn", valid && rpid != "" && (u.Hostname() == rpid || strings.HasSuffix(u.Hostname(), "."+rpid)) &&
		(u.Scheme == "https" || u.Hostname() == "localhost"), "set an HTTPS origin and matching relying-party domain")
	if os.Getenv("COOKIE_INSECURE") != "" {
		r.item("WARN", "session cookies", "secure cookies are disabled")
	}
	mfa := strings.ToLower(os.Getenv("AUTH_REQUIRE_ADMIN_MFA"))
	r.check("administrator MFA", mfa == "" || mfa == "1" || mfa == "true", "keep administrator MFA enabled")
	validProxies := true
	if proxies := os.Getenv("TRUSTED_PROXY_CIDRS"); proxies != "" {
		for _, raw := range strings.Split(proxies, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(raw))
			if err != nil || p.Bits() == 0 || (p.Addr().Is4In6() && p.Bits() == 96) {
				validProxies = false
			}
		}
	}
	r.check("TRUSTED_PROXY_CIDRS", validProxies, "use only explicit proxy CIDRs")
	resolvers := os.Getenv("HOSTKIT_DNS_RESOLVERS")
	if resolvers == "" {
		resolvers = "1.1.1.1,8.8.8.8"
	}
	var config api.Server
	err := config.ConfigureDomainDNS(resolvers, os.Getenv("HOSTKIT_PUBLIC_IPS"))
	r.check("website DNS config", err == nil, "use literal resolver addresses and valid public IPs")
	for _, name := range []string{"ALERT", "BILLING"} {
		if webhook := os.Getenv(name + "_WEBHOOK_URL"); webhook != "" {
			_, err := alerting.NewWebhook(webhook, os.Getenv(name+"_WEBHOOK_SECRET"), name == "ALERT" && os.Getenv("ALERT_ALLOW_PRIVATE") == "1")
			r.check(name+"_WEBHOOK", err == nil, "invalid webhook URL or signing secret")
		}
	}
	r.database()
	r.webmailTLS()
	if agentOK && strongSecret(shared) && strongSecret(key) {
		r.agent(agentclient.New(agentURL, shared))
	}
	token, zone := os.Getenv("HOSTKIT_CLOUDFLARE_TOKEN"), os.Getenv("HOSTKIT_DNS_HEALTH_ZONE")
	if token != "" || zone != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := dnsprovider.NewCloudflare(token).CheckAccess(ctx, zone)
		r.check("Cloudflare DNS", err == nil, "verify token permissions and zone reachability")
	} else {
		r.item("WARN", "Cloudflare DNS", "no managed DNS provider configured")
	}
}

func readOnlySQLite(dsn string) (string, error) {
	var u *url.URL
	var err error
	if strings.HasPrefix(dsn, "file:") {
		u, err = url.Parse(dsn)
		if err != nil || u.Host != "" || u.Fragment != "" ||
			(u.Path == "" && (u.Opaque == "" || u.Opaque == ":memory:")) {
			return "", fmt.Errorf("invalid SQLite file URI")
		}
	} else {
		if dsn == ":memory:" {
			return "", fmt.Errorf("SQLite requires a persistent file")
		}
		absolute, err := filepath.Abs(dsn)
		if err != nil {
			return "", err
		}
		u = &url.URL{Scheme: "file", Path: absolute}
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", err
	}
	params.Set("mode", "ro")
	u.RawQuery = params.Encode()
	return u.String(), nil
}

func (r *report) database() {
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		r.item("FAIL", "DB_DSN", "set the control database DSN")
		return
	}
	driver := storage.Driver(dsn)
	if driver == "sqlite" {
		var err error
		dsn, err = readOnlySQLite(dsn)
		if err != nil {
			r.item("FAIL", "DB_DSN", "set a valid persistent SQLite file or file URI")
			return
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		r.item("FAIL", "control database", "cannot open database")
		return
	}
	defer db.Close()
	err = db.PingContext(ctx)
	r.check("control database", err == nil, "cannot connect using DB_DSN")
	if err == nil {
		r.check("database migrations", backend.CheckSchema(ctx, db, driver) == nil, "schema is not at the installed version; run the matching migrations")
	}
}

func (r *report) agent(client *agentclient.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := client.Ping(ctx)
	r.check("agent signed ping", err == nil, "check agent URL, both shared secrets, and clock synchronization")
	if err != nil {
		return
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: "host_prerequisites", Tenant: "hostkit-doctor", Payload: json.RawMessage("{}")})
	var checks map[string]string
	if err != nil || json.Unmarshal([]byte(result.Output), &checks) != nil {
		r.item("FAIL", "agent prerequisites", "diagnostics unavailable; check agent version")
	} else {
		if agentclient.HostMode() == "container" {
			r.check("agent host mode", checks["host_mode"] == "container", "backend and agent must both use container host mode")
			r.check("SFTP sshd", checks["sftp"] == "ok", "sshd is stopped or has not accepted the current configuration")
			r.item("PASS", "quota backend", checks["quota_backend"])
			if count := checks["volumes_unavailable_at_startup"]; count != "" {
				r.item("WARN", "tenant loop volumes", count+" volumes unavailable at agent startup. See agent logs")
			}
			if checks["mount_propagation"] == "true" {
				r.item("PASS", "shared mount propagation", "available")
			} else {
				r.item("WARN", "shared mount propagation", "unavailable")
			}
		} else if checks["host_mode"] == "container" {
			r.item("FAIL", "agent host mode", "backend and agent host modes differ")
		}
		backupsEnabled := os.Getenv("HOSTKIT_BACKUPS_ENABLED") == "1"
		for _, name := range []string{"docker", "docker_compose", "mysql", "restic", "mysqldump", "pg_dump", "pg_restore", "psql", "backup_targets", "quota", "mysql_tls", "postgres_tls"} {
			status := checks[name]
			switch {
			case status == "development_unverified" && (os.Getenv("COOKIE_INSECURE") == "1" || agentclient.HostMode() == "container"):
				r.item("WARN", name, "database server identity is unverified")
			case status == "ok":
				r.item("PASS", name, status)
			case name == "quota" && status == "measurement_only":
				detail := "measurement only. Panel limits apply, but SFTP and filesystem writes have no hard ceiling"
				if checks["quota_detail"] != "" {
					detail += ". " + checks["quota_detail"]
				}
				r.item("WARN", name, detail)
			case name == "backup_targets" && status == "not_configured" && !backupsEnabled:
				r.item("WARN", name, "backups are disabled and no target is configured")
			case (name == "restic" || name == "mysqldump" || name == "pg_dump" || name == "pg_restore" || name == "psql") && !backupsEnabled:
				r.item("WARN", name, "backup tool unavailable or incompatible; backups disabled")
			default:
				r.item("FAIL", name, "agent reports a missing or invalid prerequisite ("+status+")")
			}
		}
	}
	if !mailconfig.Configured() {
		r.item("WARN", "Mail server", "not configured")
		return
	}
	result, err = client.Execute(ctx, agentclient.ExecuteRequest{Action: "mailcow_health", Tenant: "hostkit-mail-health", Payload: json.RawMessage("{}")})
	var mail struct {
		Backend string            `json:"backend"`
		Checks  map[string]string `json:"checks"`
	}
	healthy := err == nil && result.Status == "ok" && json.Unmarshal([]byte(result.Output), &mail) == nil &&
		mailconfig.Healthy(mail.Backend, mail.Checks)
	r.check("Mail server ("+mailconfig.Backend()+")", healthy, "check backend selection, agent configuration, service health and mail ports")
	if mailconfig.Backend() == "docker-mailserver" && mailconfig.WebmailURL() != "" {
		r.check("Webmail container", mail.Backend == "docker-mailserver" && mail.Checks["webmail_container"] == "ok",
			"check the Roundcube profile, container health, and HOSTKIT_WEBMAIL_HOST on the agent")
		r.check("Webmail SSO master", mail.Checks["webmail_sso"] == "ok",
			"apply the Roundcube overlay so DMS has the hostkit-webmail master account")
		r.check("Webmail SSO secret", mailconfig.SSOConfigured(),
			"set HOSTKIT_WEBMAIL_SSO_SECRET to the same 32+ character value on the API and Roundcube")
	}
}

func (r *report) webmailTLS() {
	link, err := mailconfig.Webmail()
	if err != nil {
		r.item("FAIL", "Webmail configuration", err.Error())
		return
	}
	if link == "" {
		return
	}
	endpoint, err := url.Parse(link)
	if err != nil {
		r.item("FAIL", "Webmail configuration", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = verifyWebmailTLS(ctx, endpoint.Hostname(), net.JoinHostPort(endpoint.Hostname(), "443"), nil)
	r.check("Webmail TLS", err == nil, "verify DNS, HTTPS reachability and a trusted certificate for "+endpoint.Hostname())
}

func verifyWebmailTLS(ctx context.Context, host, address string, roots *x509.CertPool) error {
	dial := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, RootCAs: roots}}
	conn, err := dial.DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	return conn.Close()
}

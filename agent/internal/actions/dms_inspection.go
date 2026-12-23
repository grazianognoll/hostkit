package actions

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

func (d *dmsBackend) Health(ctx context.Context, host string) mailcow.Health {
	report := mailcow.Health{Backend: "docker-mailserver", Checks: map[string]string{}}
	check := func(name string, ok bool) {
		report.Checks[name] = "unavailable"
		if ok {
			report.Checks[name] = "ok"
		}
	}
	raw, err := d.host.run(ctx, "", nil, nil, "docker", "inspect", "--type=container",
		"--format", "{{.State.Running}} {{.Config.Image}}", "--", d.container)
	fields := strings.Fields(string(raw))
	check("containers", err == nil && len(fields) == 2 && fields[0] == "true")
	if err == nil && len(fields) == 2 {
		report.Version = fields[1]
	}
	check("version", report.Version != "")
	check("bind_mounts", d.verifyMounts(ctx) == nil && trustedBackupDir(d.config) == nil)
	_, err = d.exec(ctx, "setup", "help")
	check("setup", err == nil)
	status, _ := d.exec(ctx, "supervisorctl", "status", "postfix", "dovecot")
	for _, service := range []string{"postfix", "dovecot"} {
		running := false
		for _, line := range strings.Split(string(status), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && fields[0] == service {
				running = fields[1] == "RUNNING"
			}
		}
		check(service, running)
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	for _, port := range []string{"25", "587", "993"} {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		check("tcp:"+port, err == nil)
		if err == nil {
			conn.Close()
		}
	}
	if os.Getenv("HOSTKIT_WEBMAIL_HOST") != "" {
		check("webmail_container", d.webmailHealthy(ctx))
		check("webmail_sso", d.webmailSSOReady())
	}
	return report
}

func (d *dmsBackend) webmailHealthy(ctx context.Context) bool {
	raw, err := d.host.run(ctx, "", nil, nil, "docker", "inspect", "--type=container",
		"--format", "{{.State.Health.Status}} {{index .Config.Labels \"org.hostkit.service\"}}", "--", "hostkit-webmail")
	return err == nil && strings.TrimSpace(string(raw)) == "healthy webmail"
}

func (d *dmsBackend) webmailSSOReady() bool {
	raw, err := os.ReadFile(d.config + "/dovecot-masters.cf")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		login, hash, ok := strings.Cut(strings.TrimSpace(line), "|")
		if ok && login == "hostkit-webmail" && strings.HasPrefix(hash, "{BLF-CRYPT}") && len(hash) > len("{BLF-CRYPT}") {
			return true
		}
	}
	return false
}

func (d *dmsBackend) EnsureDKIM(ctx context.Context, domain string) (mailcow.DKIM, error) {
	var key mailcow.DKIM
	err := d.withDomain(ctx, domain, func(_ dmsFiles, _ *dmsDomain) error {
		if err := d.verifyMounts(ctx); err != nil {
			return err
		}
		const selector = "mail"
		path := "/tmp/docker-mailserver/rspamd/dkim/" + domain + "-" + selector + ".public.dns.txt"
		raw, err := d.exec(ctx, "cat", "--", path)
		if err != nil {
			if _, err := d.exec(ctx, "setup", "config", "dkim", "domain", domain); err != nil {
				return err
			}
			raw, err = d.exec(ctx, "cat", "--", path)
			if err != nil {
				return err
			}
		}
		txt := strings.TrimSpace(string(raw))
		_, public, found := strings.Cut(txt, "p=")
		if !strings.HasPrefix(txt, "v=DKIM1;") || !found {
			return fmt.Errorf("DMS returned an invalid DKIM record")
		}
		if decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(public)); err != nil || len(decoded) < 32 {
			return fmt.Errorf("DMS returned an invalid DKIM public key")
		}
		key = mailcow.DKIM{Selector: selector, TXT: txt}
		return nil
	})
	return key, err
}

func (d *dmsBackend) MailboxState(ctx context.Context, address string) (mailcow.MailboxState, error) {
	var result mailcow.MailboxState
	domain, err := dmsAddress(address, false)
	if err != nil {
		return result, err
	}
	err = d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		box, exists := state.Boxes[address]
		if err := f.requireLine(dmsAccounts, address, dmsAccountLine(address, box, state.Active)); err != nil {
			return err
		}
		if err := f.requireLine(dmsQuotas, address, dmsQuotaLine(address, box)); err != nil {
			return err
		}
		result = mailcow.MailboxState{Exists: exists, Active: box.Active && state.Active, Quota: int64(box.Quota) * 1024 * 1024}
		return nil
	})
	return result, err
}

func (d *dmsBackend) MailboxUsage(ctx context.Context, address string) (mailcow.MailboxUsage, error) {
	result := mailcow.MailboxUsage{Username: address}
	domain, err := dmsAddress(address, false)
	if err != nil {
		return result, err
	}
	err = d.withDomain(ctx, domain, func(f dmsFiles, state *dmsDomain) error {
		box, exists := state.Boxes[address]
		if !exists {
			return ErrScope
		}
		if err := f.requireLine(dmsAccounts, address, dmsAccountLine(address, box, state.Active)); err != nil {
			return err
		}
		if err := d.verifyMounts(ctx); err != nil {
			return err
		}
		raw, err := d.exec(ctx, "doveadm", "-f", "tab", "quota", "get", "-u", address)
		if err != nil {
			return err
		}
		var found bool
		for _, line := range strings.Split(string(raw), "\n") {
			fields := strings.Split(line, "\t")
			if len(fields) < 3 || fields[1] != "STORAGE" {
				continue
			}
			kib, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil || kib < 0 || kib > (1<<63-1)/1024 || found {
				return fmt.Errorf("invalid DMS quota usage")
			}
			result.Bytes, found = kib*1024, true
		}
		if !found {
			return fmt.Errorf("DMS STORAGE quota is unavailable")
		}
		return nil
	})
	return result, err
}

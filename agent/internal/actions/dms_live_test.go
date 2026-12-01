package actions

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
	"golang.org/x/crypto/bcrypt"
)

func TestDMSLive(t *testing.T) {
	if os.Getenv("HOSTKIT_DMS_LIVE_TEST") != "1" {
		t.Skip("set HOSTKIT_DMS_LIVE_TEST=1 with a local Docker daemon")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	d, tenantCtx := testDMS(t)
	ctx = context.WithValue(ctx, dmsTenantKey{}, tenantCtx.Value(dmsTenantKey{}))
	d.container = fmt.Sprintf("hostkit-dms-test-%d", time.Now().UnixNano())
	const domain, hostname = "tenant.example", "mail.hostkit.test"
	const address, password = "inbox@tenant.example", "smoke secret & with spaces"
	const postmaster = "postmaster@hostkit.test"
	root := d.config
	d.config = filepath.Join(root, "config")
	for _, name := range []string{"config", "tls", "logs", "letsencrypt", "import"} {
		if err := os.Mkdir(filepath.Join(root, name), 0750); err != nil {
			t.Fatal(err)
		}
	}
	d.host = dmsTestHost{runCommand: func(ctx context.Context, input io.Reader, name string, args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdin = input
		out, err := cmd.Output()
		if name == "docker" && args[0] == "inspect" {
			// Docker Desktop reports bind sources through the Linux VM's host mount.
			out = []byte(strings.ReplaceAll(string(out), "/host_mnt"+root, root))
		}
		return out, err
	}}
	if out, err := exec.CommandContext(ctx, "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
		"-keyout", filepath.Join(root, "tls/privkey.pem"), "-out", filepath.Join(root, "tls/fullchain.pem"),
		"-days", "1", "-subj", "/CN="+hostname, "-addext", "subjectAltName=DNS:"+hostname).CombinedOutput(); err != nil {
		t.Fatalf("generate test certificate: %v: %s", err, out)
	}
	cert, err := os.ReadFile(filepath.Join(root, "tls/fullchain.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cert) {
		t.Fatal("invalid test certificate")
	}
	tlsConfig := &tls.Config{RootCAs: pool, ServerName: hostname, MinVersion: tls.VersionTLS12}
	hash, err := bcrypt.GenerateFromPassword([]byte("bootstrap fixture credential"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.config, dmsAccounts), []byte(postmaster+"|{BLF-CRYPT}"+string(hash)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	settings := []string{"HOSTKIT_MAIL_HOST=" + hostname, "HOSTKIT_DMS_CONTAINER=" + d.container, "HOSTKIT_DMS_POSTMASTER=" + postmaster,
		"HOSTKIT_DMS_BIND=127.0.0.1", "HOSTKIT_DMS_SMTP_PORT=0", "HOSTKIT_DMS_SUBMISSION_PORT=0", "HOSTKIT_DMS_IMAPS_PORT=0",
		"HOSTKIT_DMS_CONFIG=" + d.config, "HOSTKIT_DMS_DATA=" + d.data, "BACKUP_MAIL_IMPORT_ROOT=" + filepath.Join(root, "import")}
	for _, name := range []string{"tls", "logs", "letsencrypt"} {
		settings = append(settings, "HOSTKIT_DMS_"+strings.ToUpper(name)+"="+filepath.Join(root, name))
	}
	compose := func(ctx context.Context, args ...string) ([]byte, error) {
		prefix := []string{"compose", "-p", d.container, "-f", "../../../deploy/docker-mailserver/compose.yml"}
		cmd := exec.CommandContext(ctx, "docker", append(prefix, args...)...)
		cmd.Env = append(os.Environ(), settings...)
		return cmd.CombinedOutput()
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		if t.Failed() {
			logs, _ := compose(cleanup, "logs", "--tail", "30")
			t.Logf("DMS container logs:\n%s", logs)
		}
		if out, err := compose(cleanup, "down", "--volumes", "--timeout", "5"); err != nil {
			t.Errorf("remove DMS fixture: %v: %s", err, out)
		}
	})
	if out, err := compose(ctx, "up", "-d"); err != nil {
		t.Fatalf("start DMS fixture: %v: %s", err, out)
	}
	endpoint := func(port string) string {
		out, err := compose(ctx, "port", "mailserver", port)
		if err != nil {
			t.Fatalf("read published port %s: %v: %s", port, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	imap, submission := endpoint("993"), endpoint("587")
	waitDMS(t, ctx, func() error {
		_, err := d.exec(ctx, "supervisorctl", "status", "postfix", "dovecot", "changedetector")
		return err
	})
	provisionDMSDomain(t, d, ctx, domain)
	if err := d.AddMailbox(ctx, mailcow.AddMailboxRequest{Domain: domain, LocalPart: "inbox", Password: password, Quota: 25, Active: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddAlias(ctx, mailcow.AddAliasRequest{Address: "forward@" + domain, GoTo: address, Active: 1}); err != nil {
		t.Fatal(err)
	}
	key, err := d.EnsureDKIM(ctx, domain)
	if err != nil || key.Selector != "mail" || !strings.HasPrefix(key.TXT, "v=DKIM1;") {
		t.Fatalf("DKIM generation failed: %+v, %v", key, err)
	}
	waitDMS(t, ctx, func() error {
		if err := dmsIMAPLogin(imap, tlsConfig, address, password, true); err != nil {
			return err
		}
		return dmsSMTPAuth(submission, hostname, tlsConfig, address, password, "forward@"+domain)
	})
	waitDMS(t, ctx, func() error {
		out, err := d.exec(ctx, "postmap", "-q", "forward@"+domain, "texthash:/etc/postfix/virtual")
		if err == nil && strings.TrimSpace(string(out)) != address {
			return fmt.Errorf("Postfix alias is absent")
		}
		return err
	})
	if err := dmsIMAPLogin(imap, tlsConfig, "forward@"+domain, password, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.exec(ctx, "setup", "help"); err != nil {
		t.Fatalf("setup health probe: %v", err)
	}
	fixture := filepath.Join(root, "import", "fixture")
	for _, dir := range []string{"cur", "new", "tmp"} {
		if err := os.MkdirAll(filepath.Join(fixture, dir), 0777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(fixture, dir), 0777); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{filepath.Join(root, "import"), fixture} {
		if err := os.Chmod(dir, 0777); err != nil {
			t.Fatal(err)
		}
	}
	message := []byte("From: fixture@hostkit.test\r\nTo: " + address + "\r\nSubject: HostKit DMS import fixture\r\n\r\nRestored message.\r\n")
	if err := os.WriteFile(filepath.Join(fixture, "new", "message"), message, 0644); err != nil {
		t.Fatal(err)
	}
	if out, err := d.exec(ctx, "doveadm", "import", "-u", address, "maildir:/run/hostkit-mail-import/fixture", "", "ALL"); err != nil {
		t.Fatalf("Maildir import: %v: %s", err, out)
	}
	if out, err := d.exec(ctx, "doveadm", "search", "-u", address, "HEADER", "Subject", "HostKit DMS import fixture"); err != nil || len(strings.TrimSpace(string(out))) == 0 {
		t.Fatalf("imported message was not found: %v", err)
	}
	waitDMS(t, ctx, func() error {
		out, err := d.exec(ctx, "doveadm", "-f", "tab", "quota", "get", "-u", address)
		if err == nil && !strings.Contains(string(out), "\t25600\t") {
			return fmt.Errorf("25 MiB quota did not reach Dovecot")
		}
		if err != nil {
			return err
		}
		_, err = d.MailboxUsage(ctx, address)
		return err
	})
	if err := d.EditDomain(ctx, mailcow.EditDomainRequest{Items: []string{domain}, Attr: map[string]any{"active": 0}}); err != nil {
		t.Fatal(err)
	}
	waitDMS(t, ctx, func() error { return dmsIMAPLogin(imap, tlsConfig, address, password, false) })
	if err := d.EditDomain(ctx, mailcow.EditDomainRequest{Items: []string{domain}, Attr: map[string]any{"active": 1}}); err != nil {
		t.Fatal(err)
	}
	waitDMS(t, ctx, func() error { return dmsIMAPLogin(imap, tlsConfig, address, password, true) })
	if err := d.DeleteMailbox(ctx, address); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteDomain(ctx, domain); err != nil {
		t.Fatal(err)
	}
}

func waitDMS(t *testing.T, ctx context.Context, check func() error) {
	t.Helper()
	for {
		err := check()
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(err)
		case <-time.After(time.Second):
		}
	}
}

func dmsIMAPLogin(endpoint string, config *tls.Config, address, password string, allowed bool) error {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", endpoint, config)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	reader := bufio.NewReader(conn)
	if _, err := reader.ReadString('\n'); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(conn, "a1 LOGIN %s %s\r\n", strconv.Quote(address), strconv.Quote(password)); err != nil {
		return err
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		if strings.HasPrefix(line, "a1 ") {
			if allowed && strings.HasPrefix(line, "a1 OK ") || !allowed && strings.HasPrefix(line, "a1 NO ") {
				return nil
			}
			return fmt.Errorf("unexpected IMAP login status")
		}
	}
}

func dmsSMTPAuth(endpoint, hostname string, tlsConfig *tls.Config, address, password, alias string) error {
	conn, err := net.DialTimeout("tcp", endpoint, 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	client, err := smtp.NewClient(conn, hostname)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.StartTLS(tlsConfig); err != nil {
		return err
	}
	if err := client.Auth(smtp.PlainAuth("", address, password, hostname)); err != nil {
		return err
	}
	if err := client.Mail(alias); err == nil {
		if err := client.Rcpt(address); err == nil {
			return fmt.Errorf("SMTP submission accepted an alias as the sender")
		}
	}
	if err := client.Reset(); err != nil {
		return err
	}
	if err := client.Mail(address); err != nil {
		return err
	}
	return client.Rcpt(address)
}

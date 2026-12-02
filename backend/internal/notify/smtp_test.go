package notify

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSMTPRequiresSTARTTLSBeforeAuth(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	lines := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			lines <- "accept failed"
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		in := bufio.NewReader(conn)
		_, _ = conn.Write([]byte("220 test ESMTP\r\n"))
		_, _ = in.ReadString('\n')
		_, _ = conn.Write([]byte("250-test\r\n250 AUTH PLAIN\r\n"))
		line, _ := in.ReadString('\n')
		lines <- line
	}()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	smtp := &smtpTransport{host: host, port: port, username: "test", password: "secret-password", from: "system@example.test"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err = smtp.Send(ctx, "user@example.test", []byte("message"))
	var fault Fault
	if !errors.As(err, &fault) || fault.Message != "SMTP server did not offer STARTTLS" || fault.Retry {
		t.Fatalf("unexpected transport result: %v", err)
	}
	if line := <-lines; line != "" {
		t.Fatalf("SMTP sent data after EHLO over plaintext: %q", line)
	}
}

func TestSMTPConfigPasswordFileAndRestrictedPorts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "smtp-password")
	if err := os.WriteFile(path, []byte("system-secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_SMTP_HOST", "smtp.example.test")
	t.Setenv("HOSTKIT_SMTP_FROM", "system@example.test")
	t.Setenv("HOSTKIT_SMTP_USERNAME", "system")
	t.Setenv("HOSTKIT_SMTP_PASSWORD", "")
	t.Setenv("HOSTKIT_SMTP_PASSWORD_FILE", path)
	t.Setenv("HOSTKIT_SMTP_PORT", "465")
	transport, from, err := smtpFromEnv()
	smtp, ok := transport.(*smtpTransport)
	if err != nil || !ok || !smtp.implicitTLS || smtp.password != "system-secret" || from != "system@example.test" {
		t.Fatal("SMTP credentials or implicit TLS mode were not loaded")
	}
	t.Setenv("HOSTKIT_SMTP_PORT", "25")
	if _, _, err := smtpFromEnv(); err == nil {
		t.Fatal("accepted SMTP relay port")
	}
	t.Setenv("HOSTKIT_SMTP_PORT", "587")
	t.Setenv("HOSTKIT_SMTP_PASSWORD", "second source")
	if _, _, err := smtpFromEnv(); err == nil || strings.Contains(err.Error(), "second source") {
		t.Fatal("ambiguous or leaked password")
	}
}

func TestSMTPSubmissionOverVerifiedTLS(t *testing.T) {
	https := httptest.NewTLSServer(nil)
	defer https.Close()
	roots := x509.NewCertPool()
	roots.AddCert(https.Certificate())

	for _, tc := range []struct {
		name              string
		implicit, trusted bool
	}{
		{"starttls", false, true},
		{"implicit tls", true, true},
		{"untrusted certificate", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				result <- serveSMTPFixture(conn, https.TLS, tc.implicit)
			}()
			host, port, _ := net.SplitHostPort(listener.Addr().String())
			transport := &smtpTransport{host: host, port: port, implicitTLS: tc.implicit, username: "fixture", password: "local-test", from: "system@example.test"}
			config := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
			if tc.trusted {
				config.RootCAs = roots
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err = transport.submit(ctx, "user@example.test", []byte("test message\r\n"), config)
			serverErr := <-result
			if tc.trusted {
				if err != nil || serverErr != nil {
					t.Fatalf("submit=%v relay=%v", err, serverErr)
				}
			} else if err == nil || serverErr == nil {
				t.Fatalf("transport accepted an untrusted certificate: submit=%v relay=%v", err, serverErr)
			}
		})
	}
}

func serveSMTPFixture(conn net.Conn, config *tls.Config, implicit bool) error {
	upgrade := func() error {
		secure := tls.Server(conn, config)
		if err := secure.Handshake(); err != nil {
			return err
		}
		conn = secure
		return nil
	}
	if implicit {
		if err := upgrade(); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprint(conn, "220 local ESMTP\r\n"); err != nil {
		return err
	}

	in := bufio.NewReader(conn)
	expect := func(prefix, reply string) error {
		line, err := in.ReadString('\n')
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, prefix) {
			return fmt.Errorf("expected client command %s", strings.Fields(prefix)[0])
		}
		_, err = fmt.Fprint(conn, reply)
		return err
	}
	if !implicit {
		if err := expect("EHLO ", "250-local\r\n250 STARTTLS\r\n"); err != nil {
			return err
		}
		if err := expect("STARTTLS\r\n", "220 ready\r\n"); err != nil {
			return err
		}
		if err := upgrade(); err != nil {
			return err
		}
		in.Reset(conn)
	}
	for _, step := range []struct{ command, reply string }{
		{"EHLO ", "250-local\r\n250 AUTH PLAIN\r\n"},
		{"AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00fixture\x00local-test")) + "\r\n", "235 authenticated\r\n"},
		{"MAIL FROM:<system@example.test>", "250 sender\r\n"},
		{"RCPT TO:<user@example.test>", "250 recipient\r\n"},
		{"DATA\r\n", "354 send data\r\n"},
		{"test message\r\n", ""},
		{".\r\n", "250 queued\r\n"},
	} {
		if err := expect(step.command, step.reply); err != nil {
			return err
		}
	}
	return nil
}

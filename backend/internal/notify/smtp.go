package notify

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/alerting"
)

const maxMessage = 64 << 10

type Transport interface {
	Send(ctx context.Context, recipient string, message []byte) error
}

// Fault describes whether a submission can be safely retried. Error messages
// are fixed strings because SMTP servers can echo message data or credentials.
type Fault struct {
	Message string
	Retry   bool
}

func (e Fault) Error() string { return e.Message }

type smtpTransport struct {
	host, port, username, password, from string
	implicitTLS                          bool
}

func ValidAddress(addr string) bool {
	if len(addr) > 254 || strings.ContainsAny(addr, "\r\n") {
		return false
	}
	for _, r := range addr {
		if r <= ' ' || r >= 127 {
			return false
		}
	}
	parsed, err := mail.ParseAddress(addr)
	return err == nil && parsed.Name == "" && parsed.Address == addr
}

func smtpFromEnv() (Transport, string, error) {
	host := os.Getenv("HOSTKIT_SMTP_HOST")
	if host == "" {
		return nil, "", nil
	}
	port := os.Getenv("HOSTKIT_SMTP_PORT")
	if port == "" {
		port = "587"
	}
	user, pass := os.Getenv("HOSTKIT_SMTP_USERNAME"), os.Getenv("HOSTKIT_SMTP_PASSWORD")
	if path := os.Getenv("HOSTKIT_SMTP_PASSWORD_FILE"); path != "" {
		if pass != "" {
			return nil, "", errors.New("configure one SMTP password source")
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, "", errors.New("cannot open SMTP password file")
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 4097))
		if err != nil || len(data) > 4096 {
			return nil, "", errors.New("cannot read SMTP password file")
		}
		pass = strings.TrimRight(string(data), "\r\n")
	}
	from := os.Getenv("HOSTKIT_SMTP_FROM")
	if (port != "587" && port != "465") || !ValidAddress(from) ||
		user == "" || pass == "" || strings.ContainsAny(host+user+pass, "\x00\r\n") ||
		strings.ContainsAny(host, " /\\\t") {
		return nil, "", errors.New("invalid SMTP submission configuration")
	}
	return &smtpTransport{host: host, port: port, username: user, password: pass, from: from, implicitTLS: port == "465"}, from, nil
}

func smtpDial(ctx context.Context, host, port string, probe bool) (net.Conn, error) {
	address := net.JoinHostPort(host, port)
	if probe && os.Getenv("HOSTKIT_SMTP_PROBE_ALLOW_PRIVATE") != "1" {
		return alerting.PublicDial(ctx, "tcp", address)
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp", address)
}

func smtpFault(step string, err error, ambiguous bool) Fault {
	var reply *textproto.Error
	if errors.As(err, &reply) && reply.Code >= 400 && reply.Code < 600 {
		return Fault{fmt.Sprintf("SMTP %s rejected (%d)", step, reply.Code), reply.Code < 500}
	}
	if ambiguous {
		return Fault{"SMTP delivery outcome unknown", false}
	}
	return Fault{"SMTP " + step + " failed", true}
}

func (s *smtpTransport) Probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, err := smtpDial(ctx, s.host, s.port, true)
	if err != nil {
		return smtpFault("connect", err, false)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return smtpFault("connection deadline", err, false)
	}
	tlsConfig := &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12}
	var stream net.Conn = conn
	if s.implicitTLS {
		client := tls.Client(conn, tlsConfig)
		if err := client.HandshakeContext(ctx); err != nil {
			return smtpFault("TLS", err, false)
		}
		stream = client
	}
	client, err := smtp.NewClient(stream, s.host)
	if err != nil {
		return smtpFault("greeting", err, false)
	}
	defer client.Close()
	if !s.implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return Fault{"SMTP server did not offer STARTTLS", false}
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return smtpFault("STARTTLS", err, false)
		}
	}
	if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
		return smtpFault("authentication", err, false)
	}
	return client.Quit()
}

func (s *smtpTransport) Send(ctx context.Context, recipient string, message []byte) error {
	if !ValidAddress(recipient) || len(message) > maxMessage {
		return Fault{"invalid SMTP envelope or message size", false}
	}
	return s.submit(ctx, recipient, message, &tls.Config{ServerName: s.host, MinVersion: tls.VersionTLS12})
}

func (s *smtpTransport) submit(ctx context.Context, recipient string, message []byte, tlsConfig *tls.Config) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.host, s.port))
	if err != nil {
		return smtpFault("connect", err, false)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return smtpFault("connection deadline", err, false)
	}
	var stream net.Conn = conn
	if s.implicitTLS {
		client := tls.Client(conn, tlsConfig)
		if err := client.HandshakeContext(ctx); err != nil {
			return smtpFault("TLS", err, false)
		}
		stream = client
	}
	client, err := smtp.NewClient(stream, s.host)
	if err != nil {
		return smtpFault("greeting", err, false)
	}
	defer client.Close()
	if !s.implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return Fault{"SMTP server did not offer STARTTLS", false}
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return smtpFault("STARTTLS", err, false)
		}
	}
	if _, ok := client.TLSConnectionState(); !ok {
		return Fault{"SMTP TLS required", false}
	}
	if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
		return smtpFault("authentication", err, false)
	}
	if err := client.Mail(s.from); err != nil {
		return smtpFault("sender", err, false)
	}
	if err := client.Rcpt(recipient); err != nil {
		return smtpFault("recipient", err, false)
	}
	data, err := client.Data()
	if err != nil {
		return smtpFault("DATA", err, false)
	}
	if _, err := data.Write(message); err != nil {
		// Closing the connection without the SMTP terminator aborts DATA.
		return smtpFault("message write", err, false)
	}
	if err := data.Close(); err != nil {
		return smtpFault("submission", err, true)
	}
	return nil
}

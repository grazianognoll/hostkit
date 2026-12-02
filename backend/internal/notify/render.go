package notify

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	html "html/template"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"net/url"
	"strings"
	text "text/template"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

//go:embed templates/*
var templates embed.FS

var plainTemplate = text.Must(text.New("message.txt").ParseFS(templates, "templates/message.txt"))
var htmlTemplate = html.Must(html.New("message.html").ParseFS(templates, "templates/message.html"))

type Params struct {
	Resource  string `json:"resource,omitempty"`
	Threshold int    `json:"threshold,omitempty"`
	Date      string `json:"date,omitempty"`
	Link      string `json:"link,omitempty"`
}

type messageView struct {
	Product, Logo, Support, Subject, Body, Action, Link string
}

func validHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		!strings.ContainsAny(raw, "\r\n\t\\")
}

func (s *Service) render(n repository.Notification, p Params) ([]byte, error) {
	v := messageView{Product: s.Product, Logo: s.Logo, Support: s.Support}
	switch n.Template {
	case Welcome:
		v.Subject, v.Body = "Welcome to "+s.Product, "Your hosting account has been created. Open the control panel at "+s.publicURL+"."
		v.Action, v.Link = "Open the control panel", s.publicURL
		if p.Link != "" {
			v.Action, v.Link = "Set your password", p.Link
			v.Body += " Your setup link expires in 30 minutes."
		}
	case PasswordReset:
		v.Subject, v.Body = "Reset your password", "Use this single-use link within 30 minutes. If you did not request a reset, you can ignore this message."
		v.Action, v.Link = "Reset your password", p.Link
	case InvoicePaid:
		v.Subject, v.Body = "Payment received", "We received your hosting payment."
		v.Action, v.Link = "View your invoice", p.Link
		if v.Link == "" {
			v.Action, v.Link = "Open billing", s.publicURL+"/billing"
		}
	case PaymentFailed:
		v.Subject, v.Body = "Payment failed", "We could not collect your hosting payment. Open billing to update your payment method."
		v.Action, v.Link = "Open billing", s.publicURL+"/billing"
		if p.Link != "" {
			v.Body = "We could not collect your hosting payment. Open your invoice to review the payment options."
			v.Action, v.Link = "View your invoice", p.Link
		}
	case BillingGrace:
		v.Subject, v.Body = "Billing grace period started", "Update your payment method by "+p.Date+" to avoid service suspension."
		v.Action, v.Link = "Open billing", s.publicURL+"/billing"
	case Quota:
		v.Subject, v.Body = "Hosting quota warning", fmt.Sprintf("%s reached %d%% of its configured quota.", p.Resource, p.Threshold)
		v.Action, v.Link = "Open the control panel", s.publicURL
	case Certificate:
		v.Subject, v.Body = "TLS certificate expiry", "The TLS certificate for "+p.Resource+" expires on "+p.Date+"."
		v.Action, v.Link = "Open the control panel", s.publicURL
	case Suspended:
		v.Subject, v.Body = "Hosting services suspended", "Your hosting services have been suspended. Contact support if you need help."
		v.Action, v.Link = "Open the control panel", s.publicURL
	case Restored:
		v.Subject, v.Body = "Hosting services restored", "Your hosting services have been restored."
		v.Action, v.Link = "Open the control panel", s.publicURL
	case Test:
		v.Subject, v.Body = "Notification test", "Your HostKit instance submitted this test notification."
	default:
		return nil, errors.New("unknown notification template")
	}
	if !ValidAddress(n.Recipient) || !ValidAddress(s.from) || strings.ContainsAny(v.Subject, "\r\n") ||
		(v.Link != "" && !validHTTPS(v.Link)) {
		return nil, errors.New("invalid notification headers or link")
	}
	var body bytes.Buffer
	multi := multipart.NewWriter(&body)
	for _, part := range []struct {
		kind    string
		execute func(*quotedprintable.Writer) error
	}{
		{"text/plain", func(w *quotedprintable.Writer) error { return plainTemplate.Execute(w, v) }},
		{"text/html", func(w *quotedprintable.Writer) error { return htmlTemplate.Execute(w, v) }},
	} {
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", part.kind+"; charset=UTF-8")
		h.Set("Content-Transfer-Encoding", "quoted-printable")
		out, err := multi.CreatePart(h)
		if err != nil {
			return nil, err
		}
		qp := quotedprintable.NewWriter(out)
		if err := part.execute(qp); err != nil {
			return nil, err
		}
		if err := qp.Close(); err != nil {
			return nil, err
		}
	}
	if err := multi.Close(); err != nil {
		return nil, err
	}
	var message bytes.Buffer
	domain := s.from[strings.LastIndexByte(s.from, '@')+1:]
	fmt.Fprintf(&message, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=%q\r\n\r\n",
		s.from, n.Recipient, mime.QEncoding.Encode("UTF-8", v.Subject), time.Unix(n.CreatedAt, 0).UTC().Format(time.RFC1123Z),
		repository.TokenDigest(n.Key), domain, multi.Boundary())
	message.Write(body.Bytes())
	if message.Len() > maxMessage {
		return nil, errors.New("notification exceeds size limit")
	}
	return message.Bytes(), nil
}

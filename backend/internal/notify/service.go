package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/secretbox"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

const (
	Welcome       = "welcome"
	PasswordReset = "password_reset"
	InvoicePaid   = "invoice_paid"
	PaymentFailed = "payment_failed"
	BillingGrace  = "billing_grace"
	Quota         = "quota"
	Certificate   = "certificate"
	Suspended     = "suspended"
	Restored      = "restored"
	Test          = "test"
)

type Service struct {
	store                  repository.Store
	box                    *secretbox.Box
	transport              Transport
	from, publicURL        string
	Product, Logo, Support string
}

func FromEnv(store repository.Store, box *secretbox.Box) (*Service, error) {
	transport, from, err := smtpFromEnv()
	if err != nil {
		return nil, err
	}
	s := &Service{store: store, box: box, transport: transport, from: from, Product: os.Getenv("HOSTKIT_NOTIFICATION_PRODUCT"),
		Logo: os.Getenv("HOSTKIT_NOTIFICATION_LOGO_URL"), Support: os.Getenv("HOSTKIT_NOTIFICATION_SUPPORT")}
	if !s.Enabled() {
		return s, nil
	}
	s.publicURL = strings.TrimRight(os.Getenv("HOSTKIT_PUBLIC_URL"), "/")
	u, err := url.Parse(s.publicURL)
	if err != nil || !validHTTPS(s.publicURL) || u.Path != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(s.publicURL, "#") || len(s.publicURL) > 512 {
		return nil, errors.New("HOSTKIT_PUBLIC_URL must be an HTTPS origin")
	}
	if s.Product == "" {
		s.Product = "HostKit"
	}
	if len(s.Product) > 120 || strings.ContainsAny(s.Product, "\r\n") ||
		(s.Logo != "" && (!validHTTPS(s.Logo) || len(s.Logo) > 2048)) ||
		(s.Support != "" && !ValidAddress(s.Support)) {
		return nil, errors.New("invalid notification branding")
	}
	return s, nil
}

func (s *Service) Enabled() bool { return s != nil && s.transport != nil }

type SMTPConfig struct {
	Host, Port, Username, Password, From, PublicURL string
}

func (s *Service) ConfigureSMTP(cfg SMTPConfig) error {
	if s == nil {
		return errors.New("notification service unavailable")
	}
	if strings.TrimSpace(cfg.Host) == "" {
		s.transport, s.from, s.publicURL = nil, "", ""
		return nil
	}
	port := cfg.Port
	if port == "" {
		port = "587"
	}
	if (port != "587" && port != "465") || !ValidAddress(cfg.From) ||
		cfg.Username == "" || cfg.Password == "" || strings.ContainsAny(cfg.Host+cfg.Username+cfg.Password, "\x00\r\n") ||
		strings.ContainsAny(cfg.Host, " /\\\t") {
		return errors.New("invalid SMTP submission configuration")
	}
	publicURL := strings.TrimRight(cfg.PublicURL, "/")
	u, err := url.Parse(publicURL)
	if err != nil || !validHTTPS(publicURL) || u.Path != "" || u.ForceQuery || u.RawQuery != "" || strings.Contains(publicURL, "#") || len(publicURL) > 512 {
		return errors.New("HOSTKIT_PUBLIC_URL must be an HTTPS origin")
	}
	s.transport = &smtpTransport{host: cfg.Host, port: port, username: cfg.Username, password: cfg.Password, from: cfg.From, implicitTLS: port == "465"}
	s.from, s.publicURL = cfg.From, publicURL
	if s.Product == "" {
		s.Product = "HostKit"
	}
	return nil
}

func ProbeSMTP(ctx context.Context, cfg SMTPConfig) error {
	port := cfg.Port
	if port == "" {
		port = "587"
	}
	if port != "587" && port != "465" && os.Getenv("HOSTKIT_SMTP_PROBE_ALLOW_PRIVATE") != "1" {
		return errors.New("SMTP probe is limited to ports 587 and 465")
	}
	transport := &smtpTransport{host: cfg.Host, port: port, username: cfg.Username, password: cfg.Password, from: cfg.From, implicitTLS: port == "465"}
	return transport.Probe(ctx)
}

func (s *Service) EnqueueUser(ctx context.Context, key, template string, userID int64, p Params) error {
	if s == nil {
		return nil
	}
	addr, err := s.store.Notifications().Contact(ctx, userID)
	if err != nil {
		return err
	}
	return s.enqueue(ctx, key, template, &userID, addr, p, time.Now().Add(7*24*time.Hour))
}

func (s *Service) EnqueueTenant(ctx context.Context, key, template string, tenantID int64, p Params) error {
	if s == nil {
		return nil
	}
	users, err := s.store.Users().ListByTenantID(ctx, tenantID)
	if err != nil {
		return err
	}
	for _, u := range users {
		if u.Role != repository.RoleClient || u.Status != "active" {
			continue
		}
		if err := s.EnqueueUser(ctx, key, template, u.ID, p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) EnqueueTest(ctx context.Context, addr string) error {
	return s.enqueue(ctx, "test:"+rand.Text(), Test, nil, addr, Params{}, time.Now().Add(time.Hour))
}

func (s *Service) enqueue(ctx context.Context, key, template string, userID *int64, addr string, p Params, expiry time.Time) error {
	now := time.Now().Unix()
	n := repository.Notification{Key: template + ":" + key, Template: template, Recipient: addr, UserID: userID,
		Status: "pending", CreatedAt: now, AvailableAt: now, ExpiresAt: expiry.Unix()}
	if userID != nil {
		n.Key += fmt.Sprintf(":%d", *userID)
	}
	repo := s.store.Notifications()
	switch {
	case !s.Enabled():
		n.Status, n.Error = "skipped", "SMTP disabled"
	case !ValidAddress(addr):
		n.Status, n.Error = "skipped", "notification address unavailable"
	case userID != nil:
		eligible, err := s.preferenceAllows(ctx, template, *userID)
		if err != nil {
			return err
		}
		if !eligible {
			n.Status, n.Error = "skipped", "recipient opted out"
		}
	}
	if n.Status == "pending" {
		if template == InvoicePaid && (len(p.Link) > 4096 || !validHTTPS(p.Link)) {
			p.Link = ""
		}
		if len(p.Resource) > 512 || len(p.Date) > 64 || len(p.Link) > 4096 {
			return errors.New("notification parameters exceed size limit")
		}
		if p.Link != "" {
			if !validHTTPS(p.Link) {
				return errors.New("invalid notification link")
			}
			sealed, err := s.box.Seal([]byte(p.Link), []byte(n.Key))
			if err != nil {
				return err
			}
			p.Link = sealed
		}
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		n.Params = string(data)
	}
	return repo.Enqueue(ctx, n)
}

func (s *Service) preferenceAllows(ctx context.Context, template string, id int64) (bool, error) {
	if template != Quota && template != Certificate {
		return true, nil
	}
	p, err := s.store.Notifications().Preferences(ctx, id)
	return (template == Quota && p.Quota) || (template == Certificate && p.Certificate), err
}

// IssueReset is called inside the same transaction as the account throttle or
// account creation. Its caller holds the user's credential lock.
func (s *Service) IssueReset(ctx context.Context, key, template string, userID int64, addr string) error {
	expiry := time.Now().UTC().Add(30 * time.Minute)
	p := Params{}
	if s.Enabled() && ValidAddress(addr) {
		token, err := auth.NewToken(32)
		if err != nil {
			return err
		}
		if _, err := s.store.PasswordResetTokens().Create(ctx, repository.PasswordResetToken{UserID: userID, Token: token, ExpiresAt: expiry}); err != nil {
			return err
		}
		p.Link = s.publicURL + "/auth/reset-password#token=" + url.QueryEscape(token)
	}
	return s.enqueue(ctx, key, template, &userID, addr, p, expiry)
}

// Observe debounces a condition across workers. Clearing a recovered condition
// allows a fresh threshold crossing to enqueue immediately.
func (s *Service) Observe(ctx context.Context, tenant int64, key, template string, active bool, p Params, now time.Time) error {
	if s == nil {
		return nil
	}
	key = fmt.Sprintf("%d:%s:%s", tenant, template, key)
	return s.store.WithDatabaseTransaction(ctx, tenant, func(ctx context.Context) error {
		repo := s.store.Notifications()
		if !active {
			return repo.ClearCooldown(ctx, key)
		}
		taken, err := repo.TakeCooldown(ctx, key, now.Unix(), now.Add(24*time.Hour).Unix())
		if err != nil || !taken {
			return err
		}
		return s.EnqueueTenant(ctx, key+":"+rand.Text(), template, tenant, p)
	})
}

func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := s.store.Notifications().Expire(ctx, time.Now().Unix()); err != nil && ctx.Err() == nil {
			slog.Warn("notification expiry sweep failed")
		}
		for range 20 {
			if ctx.Err() != nil {
				return
			}
			err := s.deliver(ctx)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("notification worker storage operation failed")
				}
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) deliver(ctx context.Context) error {
	repo := s.store.Notifications()
	now := time.Now().Unix()
	n, err := repo.Claim(ctx, now, now+90, rand.Text())
	if err != nil {
		return err
	}
	if !s.Enabled() {
		return repo.Finish(ctx, n, "skipped", "SMTP disabled", now)
	}
	if n.UserID != nil {
		user, err := s.store.Users().ByID(ctx, *n.UserID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if user.Status != "active" {
			return repo.Finish(ctx, n, "skipped", "notification account unavailable", now)
		}
		addr, err := repo.Contact(ctx, *n.UserID)
		if err != nil {
			return err
		}
		allowed, err := s.preferenceAllows(ctx, n.Template, *n.UserID)
		if err != nil {
			return err
		}
		if addr != n.Recipient || !allowed {
			return repo.Finish(ctx, n, "skipped", "recipient or preferences changed", now)
		}
	}
	data, err := s.message(n)
	if err != nil {
		return repo.Finish(ctx, n, "dead", "notification could not be rendered", now)
	}
	slot, err := repo.TakeRecipientSlot(ctx, strings.ToLower(n.Recipient), now, now+10)
	if err != nil {
		return err
	}
	if slot > 0 {
		return repo.Finish(ctx, n, "pending", "", slot)
	}
	submission := time.Now()
	if err := repo.BeginSubmission(ctx, n, submission.Unix()); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	sendCtx, cancel := context.WithDeadline(ctx, submission.Add(20*time.Second))
	err = s.transport.Send(sendCtx, n.Recipient, data)
	cancel()
	// Record a known result even when shutdown interrupted the submission.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err == nil {
		return repo.Finish(finishCtx, n, "sent", "", time.Now().Unix())
	}
	var fault Fault
	if errors.As(err, &fault) {
		if fault.Retry && n.Attempts < 5 {
			backoff := int64(30) << n.Attempts
			return repo.Finish(finishCtx, n, "pending", fault.Message, time.Now().Unix()+backoff)
		}
		return repo.Finish(finishCtx, n, "dead", fault.Message, time.Now().Unix())
	}
	return repo.Finish(finishCtx, n, "dead", "SMTP delivery outcome unknown", time.Now().Unix())
}

func (s *Service) message(n repository.Notification) ([]byte, error) {
	var p Params
	if err := json.Unmarshal([]byte(n.Params), &p); err != nil {
		return nil, err
	}
	if p.Link != "" {
		link, err := s.box.Open(p.Link, []byte(n.Key))
		if err != nil {
			return nil, err
		}
		p.Link = string(link)
	}
	return s.render(n, p)
}

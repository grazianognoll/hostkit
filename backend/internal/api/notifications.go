package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/emanuele/hostkit/backend/internal/notify"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) registerNotifications(mux *routeMux) {
	mux.Handle("/api/auth/forgot-password", s.withAuthBrowserOrigin(http.HandlerFunc(s.handleForgotPassword)), sessionOnly)
	preferences := s.withAuth(s.withCSRF(s.requireRoles(http.HandlerFunc(s.handleNotificationPreferences), repository.RoleClient)))
	mux.Handle("/api/me/notifications/preferences", s.withBrowserOrigin(preferences, GET, PATCH), sessionOnly)
	admin := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(handler, repository.RoleAdmin)))
	}
	mux.Handle("/api/admin/notifications", s.withBrowserOrigin(admin(s.handleNotificationDeliveries), GET, POST), sessionOnly)
	mux.Handle("/api/admin/notifications/contact", s.withBrowserOrigin(admin(s.handleNotificationContact), PUT), sessionOnly)
}

func (s *Server) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != POST {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	defer writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
	if origin := r.Header.Get("Origin"); origin != "" && origin != s.cfg.WebAuthnOrigin {
		return
	}
	if !s.forgotIP.Allow(s.clientIP(r), time.Now()) {
		return
	}
	var input struct {
		Username string `json:"username"`
	}
	if decodeJSON(r, 2048, &input) != nil || input.Username == "" || len(input.Username) > 254 {
		return
	}
	// Keep account lookup, token generation and database work off the response
	// path. The bounded queue also limits work during credential abuse.
	select {
	case s.forgotRequests <- input.Username:
	default:
	}
}

func (s *Server) RunForgotPassword(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case username := <-s.forgotRequests:
			work, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := s.issueForgotPassword(work, username)
			cancel()
			if err != nil && ctx.Err() == nil && !errors.Is(err, sql.ErrNoRows) {
				slog.Warn("password reset notification enqueue failed")
			}
		}
	}
}

func (s *Server) issueForgotPassword(ctx context.Context, username string) error {
	if s.cfg.Notifications == nil {
		return nil
	}
	u, err := s.store.Users().ByUsername(ctx, username)
	if err != nil || u.Status != "active" {
		return err
	}
	return s.store.WithDatabaseTransaction(ctx, 0, func(ctx context.Context) error {
		repo := s.store.Notifications()
		if err := repo.LockResetUser(ctx, u.ID, u.PasswordHash); err != nil {
			return err
		}
		now := time.Now().Unix()
		taken, err := repo.TakeCooldown(ctx, fmt.Sprintf("forgot:%d", u.ID), now, now+300)
		if err != nil || !taken {
			return err
		}
		addr, err := repo.Contact(ctx, u.ID)
		if err != nil {
			return err
		}
		return s.cfg.Notifications.IssueReset(ctx, rand.Text(), notify.PasswordReset, u.ID, addr)
	})
}

func decodeNotificationInput(w http.ResponseWriter, r *http.Request, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("invalid trailing data")
	}
	return nil
}

func (s *Server) handleNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.Session.Impersonate || p.User.Role != repository.RoleClient || p.User.TenantID == nil || p.User.Status != "active" {
		writeJSON(w, 403, map[string]string{"error": "direct client account required"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	repo := s.store.Notifications()
	var preferences repository.NotificationPreferences
	var err error
	switch r.Method {
	case GET:
		preferences, err = repo.Preferences(r.Context(), p.User.ID)
	case PATCH:
		var input struct {
			Quota       *bool `json:"quota"`
			Certificate *bool `json:"certificate"`
		}
		if decodeNotificationInput(w, r, &input) != nil || (input.Quota == nil && input.Certificate == nil) {
			writeJSON(w, 400, map[string]string{"error": "provide quota or certificate preferences"})
			return
		}
		preferences, err = repo.SetPreferences(r.Context(), p.User.ID, input.Quota, input.Certificate)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "notification preferences unavailable"})
		return
	}
	writeJSON(w, 200, preferences)
}

func (s *Server) handleNotificationDeliveries(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if p.Session.Impersonate || p.User.Status != "active" {
		writeJSON(w, 403, map[string]string{"error": "direct administrator session required"})
		return
	}
	switch r.Method {
	case GET:
		items, err := s.store.Notifications().Recent(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "delivery history unavailable"})
			return
		}
		writeJSON(w, 200, map[string]any{"deliveries": items, "smtp_enabled": s.cfg.Notifications.Enabled()})
	case POST:
		var input struct {
			Recipient string `json:"recipient"`
		}
		if decodeNotificationInput(w, r, &input) != nil || !notify.ValidAddress(input.Recipient) {
			writeJSON(w, 400, map[string]string{"error": "provide a valid recipient address"})
			return
		}
		if s.cfg.Notifications == nil {
			writeJSON(w, 503, map[string]string{"error": "notification service unavailable"})
			return
		}
		if !s.apiLimiter.AllowPerMinute(fmt.Sprintf("notification-test:%d", p.User.ID), time.Now(), 3) {
			writeJSON(w, 429, map[string]string{"error": "test email rate limit exceeded"})
			return
		}
		if err := s.cfg.Notifications.EnqueueTest(r.Context(), input.Recipient); err != nil {
			writeJSON(w, 500, map[string]string{"error": "test enqueue failed"})
			return
		}
		writeJSON(w, 202, map[string]string{"status": "accepted"})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleNotificationContact(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	if r.Method != PUT {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if p.Session.Impersonate || p.User.Status != "active" {
		writeJSON(w, 403, map[string]string{"error": "direct administrator session required"})
		return
	}
	var input struct {
		Username string  `json:"username"`
		Address  *string `json:"address"`
	}
	if decodeNotificationInput(w, r, &input) != nil || input.Username == "" || len(input.Username) > 254 ||
		input.Address == nil || (*input.Address != "" && !notify.ValidAddress(*input.Address)) {
		writeJSON(w, 400, map[string]string{"error": "provide a username and a valid address or an empty address to clear it"})
		return
	}
	u, err := s.store.Users().ByUsername(r.Context(), input.Username)
	if err == nil {
		err = s.store.WithDatabaseTransaction(r.Context(), 0, func(ctx context.Context) error {
			return s.store.Notifications().SetContact(ctx, u.ID, *input.Address)
		})
	}
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"error": "user not found"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "notification contact update failed"})
		return
	}
	setAuditTenant(r.Context(), u.TenantID)
	_ = s.audit(r.Context(), &p.User, "admin.notifications.contact", fmt.Sprintf("user:%d", u.ID), "success", "{}")
	writeJSON(w, 200, map[string]string{"status": "saved"})
}

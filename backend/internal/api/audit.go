package api

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type requestAuditKey struct{}

type requestAudit struct {
	viaMCP        bool
	id, ip, agent string
	user          *repository.User
	tenant        *int64
	impersonator  int64
	apiKey        *repository.AuditAPIKey
}

type auditResponse struct {
	http.ResponseWriter
	status int
}

func (w *auditResponse) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *auditResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(body)
}

func (w *auditResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) auditMutations(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasBearer(r) || !strings.HasPrefix(r.URL.Path, "/api/") || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		ip := s.clientIP(r)
		userAgent := strings.ToValidUTF8(r.UserAgent()[:min(len(r.UserAgent()), 512)], "")
		userAgent = strings.ReplaceAll(userAgent, "\x00", "")
		info := &requestAudit{id: newRequestID(), ip: ip, agent: userAgent}
		w.Header().Set("X-Request-ID", info.id)
		r = r.WithContext(context.WithValue(r.Context(), requestAuditKey{}, info))
		out := &auditResponse{ResponseWriter: w}
		defer func() {
			panicValue := recover()
			if panicValue != nil {
				out.status = http.StatusInternalServerError
				defer panic(panicValue)
			}

			status := out.status
			if status == 0 {
				status = http.StatusOK
			}
			target := r.Pattern
			if target == "" {
				target = "/api/"
			}
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
			defer cancel()
			_ = s.audit(ctx, info.user, "http."+r.Method, target, auditResult(status), fmt.Sprintf(`{"status":%d}`, status))
		}()
		next.ServeHTTP(out, r)
	})
}

func newRequestID() string { return rand.Text() }

func auditResult(status int) string {
	switch {
	case status >= 500:
		return "error"
	case status >= 400:
		return "denied"
	default:
		return "success"
	}
}

func setAuditUser(ctx context.Context, user repository.User) {
	if audit, ok := ctx.Value(requestAuditKey{}).(*requestAudit); ok {
		audit.user = &user
	}
}

func setAuditImpersonator(ctx context.Context, adminID int64, tenantID *int64) {
	if audit, ok := ctx.Value(requestAuditKey{}).(*requestAudit); ok {
		audit.impersonator = adminID
		audit.tenant = tenantID
	}
}

func setAuditTenant(ctx context.Context, tenantID *int64) {
	if audit, ok := ctx.Value(requestAuditKey{}).(*requestAudit); ok {
		audit.tenant = tenantID
	}
}

func parseAuditFilter(r *http.Request) (repository.AuditFilter, error) {
	q := r.URL.Query()
	f := repository.AuditFilter{Action: q.Get("action"), Limit: 100}
	for key, dest := range map[string]**int64{"tenant_id": &f.TenantID, "actor_id": &f.ActorID, "before_id": &f.BeforeID} {
		if raw := q.Get(key); raw != "" {
			id, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || id < 0 || (id == 0 && key != "actor_id") {
				return f, fmt.Errorf("invalid %s", key)
			}
			*dest = &id
		}
	}
	for key, dest := range map[string]**time.Time{"since": &f.Since, "until": &f.Until} {
		if raw := q.Get(key); raw != "" {
			at, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return f, fmt.Errorf("invalid %s", key)
			}
			*dest = &at
		}
	}
	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 500 {
			return f, fmt.Errorf("invalid limit")
		}
		f.Limit = limit
	}
	if f.Since != nil && f.Until != nil && !f.Since.Before(*f.Until) {
		return f, fmt.Errorf("since must precede until")
	}
	return f, nil
}

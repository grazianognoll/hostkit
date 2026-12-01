package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
)

type readinessConfig struct {
	schema, agent, dns func(context.Context) error
	mail               bool
	host               func() map[string]string
}

func (s *Server) ConfigureReadiness(schema, agent, dns func(context.Context) error, mail bool) {
	s.readiness = readinessConfig{schema: schema, agent: cachedReadinessProbe(agent), dns: cachedReadinessProbe(dns), mail: mail}
}

func (s *Server) ConfigureHostReadiness(host func() map[string]string) {
	s.readiness.host = host
}

// Coalesce requests so public readiness polling cannot drive an external probe
// per incoming request. The shared check has its own deadline.
func cachedReadinessProbe(check func(context.Context) error) func(context.Context) error {
	if check == nil {
		return nil
	}
	type outcome struct {
		at  time.Time
		err error
	}
	const ttl = 5 * time.Second
	var last atomic.Pointer[outcome]
	var pending singleflight.Group
	return func(ctx context.Context) error {
		if previous := last.Load(); previous != nil && time.Since(previous.at) < ttl {
			return previous.err
		}
		ch := pending.DoChan("health", func() (any, error) {
			if previous := last.Load(); previous != nil && time.Since(previous.at) < ttl {
				return nil, previous.err
			}
			probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			err := check(probeCtx)
			last.Store(&outcome{at: time.Now(), err: err})
			return nil, err
		})
		select {
		case result := <-ch:
			return result.Err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type readinessReport struct {
	HostMode    string            `json:"host_mode"`
	Status      string            `json:"status"`
	MailBackend string            `json:"mail_backend"`
	Checks      map[string]string `json:"checks"`
}

func (s *Server) checkReadiness(ctx context.Context) readinessReport {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	report := readinessReport{HostMode: agentclient.HostMode(), Status: "ok", Checks: map[string]string{"database": "unavailable", "migrations": "unavailable", "agent": "unavailable", "mail": "disabled", "dns": "disabled"}}
	type result struct{ name, status string }
	results := make(chan result, 4)
	tests := map[string]func(context.Context) error{"migrations": s.readiness.schema, "agent": s.readiness.agent, "dns": s.readiness.dns}
	if s.dbPinger != nil {
		tests["database"] = s.dbPinger.PingContext
	}
	if s.readiness.dns != nil {
		report.Checks["dns"] = "unavailable"
	}
	pending := 0
	for name, check := range tests {
		if check == nil {
			continue
		}
		pending++
		go func() {
			status := "ok"
			if check(ctx) != nil {
				status = "unavailable"
			}
			results <- result{name, status}
		}()
	}
	for range pending {
		select {
		case item := <-results:
			report.Checks[item.name] = item.status
		case <-ctx.Done():
		}
	}
	if report.HostMode == "container" {
		report.Checks["sftp"] = "unavailable"
		if s.readiness.host != nil {
			host := s.readiness.host()
			for _, name := range []string{"sftp", "quota_backend", "mount_propagation", "quota", "quota_detail", "volumes_unavailable_at_startup"} {
				if value := host[name]; value != "" {
					report.Checks[name] = value
				}
			}
		}
	}
	report.MailBackend = s.currentMailHealth().Backend
	if s.readiness.mail {
		report.Checks["mail"] = "unavailable"
		if s.currentMailHealth().Status == "ok" {
			report.Checks["mail"] = "ok"
		}
	}
	for _, status := range report.Checks {
		if status == "unavailable" {
			report.Status = "unavailable"
		}
	}
	return report
}

func (s *Server) handleReadiness(w http.ResponseWriter, r *http.Request) {
	report := s.checkReadiness(r.Context())
	status := http.StatusOK
	if report.Status != "ok" {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, report)
}

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type mailHealth struct {
	Backend    string            `json:"backend"`
	Status     string            `json:"status"`
	Version    string            `json:"version,omitempty"`
	CheckedAt  time.Time         `json:"checked_at"`
	WebmailURL string            `json:"webmail_url,omitempty"`
	Checks     map[string]string `json:"checks,omitempty"`
}

func (s *Server) RunMailChecks(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		s.checkMailHealth(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) checkMailHealth(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	report := mailHealth{Backend: mailconfig.Backend(), Status: "unhealthy", CheckedAt: time.Now().UTC()}
	var err error
	if s.cfg.AgentClient == nil {
		err = errors.New("default agent is not configured")
	} else {
		report.Backend = ""
		err = callMailAgent(ctx, s.cfg.AgentClient, "hostkit-mail-health", "mailcow_health", nil, &report)
	}
	if err != nil {
		report.Backend = mailconfig.Backend()
		report.Checks = map[string]string{"agent": err.Error()}
	} else {
		if report.Backend == "" {
			report.Backend = "mailcow"
		}
		if report.Backend != mailconfig.Backend() {
			if report.Checks == nil {
				report.Checks = make(map[string]string)
			}
			report.Checks["backend"] = "agent backend differs from HOSTKIT_MAIL_BACKEND"
		}
		if mailconfig.Healthy(report.Backend, report.Checks) {
			report.Status = "ok"
		}
	}
	s.mailHealth.Store(&report)
}

func (s *Server) currentMailHealth() mailHealth {
	if report := s.mailHealth.Load(); report != nil {
		if time.Since(report.CheckedAt) < 2*time.Minute {
			current := *report
			current.WebmailURL = mailconfig.WebmailURL()
			return current
		}
		return mailHealth{Backend: report.Backend, Status: "stale", CheckedAt: report.CheckedAt, WebmailURL: mailconfig.WebmailURL()}
	}
	return mailHealth{Backend: mailconfig.Backend(), Status: "pending", WebmailURL: mailconfig.WebmailURL()}
}

func (s *Server) handleMailHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	report := s.currentMailHealth()
	status := http.StatusOK
	if report.Status != "ok" {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{"status": report.Status, "checked_at": report.CheckedAt, "backend": report.Backend})
}

func mailQueryID(r *http.Request, key string) (int64, error) {
	id, err := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%s is required", key)
	}
	return id, nil
}

func callMailAgent(ctx context.Context, client *agentclient.Client, identity, action string, input any, out any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Action: action, Tenant: identity, Payload: raw})
	if err != nil {
		return err
	}
	if result.Status != "ok" || json.Unmarshal([]byte(result.Output), out) != nil {
		return fmt.Errorf("invalid response from mail agent")
	}
	return nil
}

func (s *Server) tenantMailAgent(ctx context.Context, tenantID int64) (*agentclient.Client, repository.Tenant, error) {
	tenant, err := s.store.Tenants().ByID(ctx, tenantID)
	if err != nil {
		return nil, tenant, err
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	return client, tenant, err
}

func (s *Server) handleMailUsage(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.requireMailcowFeature(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, err := mailQueryID(r, "mailbox_id")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	box, err := s.store.MailcowMailboxes().ByID(r.Context(), id)
	if err != nil || box.TenantID != *tenantID {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "mailbox not found"})
		return
	}
	domain, err := s.store.MailcowDomains().ByID(r.Context(), box.MailcowDomainID)
	if err != nil || domain.TenantID != *tenantID || !domain.MailcowActive {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "active mail domain not found"})
		return
	}
	if err := s.requireMailOwnership(r.Context(), domain, false); writeQuotaError(w, err, "cannot check domain ownership") {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	client, tenant, err := s.tenantMailAgent(ctx, domain.TenantID)
	var bytes int64
	if err == nil {
		bytes, err = readMailboxUsage(ctx, client, tenant, domain, box)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "Mail server usage unavailable: " + err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"bytes": bytes})
}

func readMailboxUsage(ctx context.Context, client *agentclient.Client, tenant repository.Tenant, domain repository.MailcowDomain, box repository.MailcowMailbox) (int64, error) {
	if tenant.ID != domain.TenantID || tenant.ID != box.TenantID || domain.ID != box.MailcowDomainID {
		return 0, fmt.Errorf("mailbox is outside the tenant reservation")
	}
	address := box.LocalPart + "@" + domain.DomainName
	var usage struct {
		Username string `json:"username"`
		Bytes    *int64 `json:"bytes"`
	}
	err := callMailAgent(ctx, client, tenant.SystemID, "mailcow_usage", map[string]string{
		"domain": domain.DomainName, "domain_id": strconv.FormatInt(domain.ID, 10), "mailbox": address,
	}, &usage)
	if err != nil {
		return 0, err
	}
	if usage.Username != address || usage.Bytes == nil || *usage.Bytes < 0 {
		return 0, fmt.Errorf("invalid mailbox usage response")
	}
	return *usage.Bytes, nil
}

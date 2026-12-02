package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (s *Server) siteLogs(w http.ResponseWriter, r *http.Request, site repository.Site) {
	query := r.URL.Query()
	tail := 200
	stream := query.Get("stream")
	since, until, grep := query.Get("since"), query.Get("until"), query.Get("grep")
	var err error
	if query.Has("tail") {
		tail, err = strconv.Atoi(query.Get("tail"))
	}
	if stream == "" {
		stream = "all"
	}
	if err != nil || tail < 1 || tail > 5000 || (stream != "all" && stream != "stdout" && stream != "stderr" && stream != "access" && stream != "error" && stream != "php") {
		writeJSON(w, 400, map[string]string{"error": "invalid log tail or stream"})
		return
	}
	if len(grep) > 256 || !utf8.ValidString(grep) || strings.ContainsAny(grep, "\x00\r\n") {
		writeJSON(w, 400, map[string]string{"error": "invalid literal log filter"})
		return
	}
	var timestamps [2]time.Time
	for i, raw := range []string{since, until} {
		if raw == "" {
			continue
		}
		when, err := time.Parse(time.RFC3339, raw)
		timestamps[i] = when
		if err != nil || when.Unix() < 0 {
			writeJSON(w, 400, map[string]string{"error": "invalid log timestamp"})
			return
		}
	}
	if since != "" && until != "" && timestamps[1].Before(timestamps[0]) {
		writeJSON(w, 400, map[string]string{"error": "until precedes since"})
		return
	}
	if !s.siteLogLimiter.Allow(strconv.FormatInt(site.TenantID, 10), time.Now()) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tenant, err := s.store.Tenants().ByID(ctx, site.TenantID)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	client, err := agentclient.ForTenant(ctx, s.store, s.cfg.AgentClient, tenant)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	payload, _ := json.Marshal(map[string]any{"tenant_linux_user": tenant.SystemID, "site_id": site.ID, "tail": tail, "stream": stream, "since": since, "until": until, "grep": grep})
	result, err := client.Execute(ctx, agentclient.ExecuteRequest{Tenant: tenant.SystemID, Action: "site_logs", Payload: payload})
	if err != nil || result.Status != "ok" || len(result.Output) > 1<<20 {
		writeJSON(w, 502, map[string]string{"error": "site logs unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]string{"text": result.Output})
}

package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/felixge/httpsnoop"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type operationSample struct {
	desc   *prometheus.Desc
	value  float64
	labels []string
}

type operationSnapshot struct {
	samples []operationSample
	alerts  []alerting.Condition
	queue   []repository.JobCount
	oldest  float64
	at      time.Time
}

type operationsMonitor struct {
	repo                  repository.OperationsRepository
	notifier              *alerting.Notifier
	registry              *prometheus.Registry
	requests              *prometheus.CounterVec
	errors                *prometheus.CounterVec
	stripeWebhookFailures *prometheus.CounterVec
	latency               *prometheus.HistogramVec
	desc                  map[string]*prometheus.Desc
	core, tenants         atomic.Pointer[operationSnapshot]
}

func (s *Server) ConfigureOperations(repo repository.OperationsRepository, notifier *alerting.Notifier) {
	m := &operationsMonitor{
		repo: repo, notifier: notifier, registry: prometheus.NewRegistry(), desc: make(map[string]*prometheus.Desc),
		requests:              prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hostkit_http_requests_total", Help: "HTTP responses by route pattern and status code."}, []string{"route", "code"}),
		errors:                prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hostkit_http_errors_total", Help: "HTTP 4xx and 5xx responses by route pattern and error class."}, []string{"route", "class"}),
		stripeWebhookFailures: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hostkit_stripe_webhook_failures_total", Help: "Stripe webhook requests that failed verification or processing."}, []string{"stage"}),
		latency:               prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "hostkit_http_request_duration_seconds", Help: "HTTP request duration by route pattern."}, []string{"route"}),
	}
	m.addMetric("job_queue_depth", "Current queued, running and dead jobs.", "state", "action")
	m.addMetric("job_oldest_queued_seconds", "Age of the oldest queued job.")
	m.addMetric("job_terminal_last_hour", "Jobs by terminal outcome over the preceding hour.", "state", "action")
	m.addMetric("job_dead_letters", "Current dead-letter jobs.")
	m.addMetric("reconciler_runs_last_hour", "Reconciliation jobs reaching a terminal outcome over the preceding hour.", "state")
	m.addMetric("drift_open", "Open drift records by kind.", "kind")
	m.addMetric("drift_oldest_detected_timestamp_seconds", "Oldest open drift observation by kind.", "kind")
	m.addMetric("agent_reachable", "Default agent authenticated ping status.")
	m.addMetric("registered_agent_reachable", "Registered active agent signed ping observed within two minutes.", "agent_id")
	m.addMetric("disk_available_ratio", "Space available to unprivileged users on the configured monitoring filesystem.")
	m.addMetric("mail_healthy", "Mail health when configured.")
	m.addMetric("backup_last_success_timestamp_seconds", "Last successful backup, or zero if no backup succeeded.", "tenant")
	m.addMetric("backup_expected_interval_seconds", "Configured backup interval.", "tenant")
	m.addMetric("backup_monitoring_since_timestamp_seconds", "Tenant creation time used to age the first backup.", "tenant")
	m.addMetric("backup_failures_last_day", "Failed backup jobs in the preceding 24 hours.", "tenant")
	m.addMetric("cert_expiry_timestamp_seconds", "HTTPS leaf expiry time for a verified, active website domain.", "domain_id")
	m.addMetric("cert_probe_success", "Whether the last HTTPS certificate probe could read a matching leaf.", "domain_id")
	m.addMetric("tenants_over_quota", "Number of tenants observed over a quota by resource kind.", "kind")
	m.addMetric("tenants", "Current tenants by bounded status.", "status")
	m.addMetric("sites", "Current sites by bounded deployment status.", "status")
	m.addMetric("operations_snapshot_timestamp_seconds", "Last successful collection time by probe group.", "group")
	m.registry.MustRegister(jobs.RecreationMetrics, m, m.requests, m.errors, m.latency, m.stripeWebhookFailures, prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	s.operations = m
}

func (m *operationsMonitor) addMetric(name, help string, labels ...string) {
	m.desc[name] = prometheus.NewDesc("hostkit_"+name, help, labels, nil)
}

func (m *operationsMonitor) Describe(out chan<- *prometheus.Desc) {
	for _, desc := range m.desc {
		out <- desc
	}
}

func (m *operationsMonitor) Collect(out chan<- prometheus.Metric) {
	for group, snapshot := range map[string]*operationSnapshot{"core": m.core.Load(), "tenants": m.tenants.Load()} {
		if snapshot == nil {
			continue
		}
		out <- prometheus.MustNewConstMetric(m.desc["operations_snapshot_timestamp_seconds"], prometheus.GaugeValue, float64(snapshot.at.Unix()), group)
		for _, sample := range snapshot.samples {
			out <- prometheus.MustNewConstMetric(sample.desc, prometheus.GaugeValue, sample.value, sample.labels...)
		}
	}
}

func (m *operationsMonitor) sample(snapshot *operationSnapshot, name string, value float64, labels ...string) {
	snapshot.samples = append(snapshot.samples, operationSample{m.desc[name], value, labels})
}

func (p *operationSnapshot) alert(name, resource string, firing bool) {
	if firing {
		p.alerts = append(p.alerts, alerting.Condition{Name: name, Resource: resource})
	}
}

func (s *Server) MetricsHandler(token string) http.Handler {
	expected := sha256.Sum256([]byte("Bearer " + token))
	mux := http.NewServeMux()
	handler := promhttp.HandlerFor(s.operations.registry, promhttp.HandlerOpts{})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		digest := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if token != "" && subtle.ConstantTimeCompare(digest[:], expected[:]) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})
	return mux
}

// Keep registered patterns separately. ServeMux can return a redirect
// destination as the pattern for some requests.
type routeMux struct {
	*http.ServeMux
	patterns map[string]struct{}
	policies map[string]keyPolicy
}

func (m *routeMux) Handle(pattern string, handler http.Handler, policy keyPolicy) {
	if policy == nil {
		panic("missing API key policy for route " + pattern)
	}
	m.ServeMux.Handle(pattern, handler)
	m.patterns[pattern] = struct{}{}
	m.policies[pattern] = policy
}

func (m *routeMux) HandleFunc(pattern string, handler http.HandlerFunc, policy keyPolicy) {
	m.Handle(pattern, handler, policy)
}

func (m *operationsMonitor) instrument(mux *routeMux, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, route := mux.Handler(r)
		if _, registered := mux.patterns[route]; !registered {
			route = "unmatched"
		}
		result := httpsnoop.CaptureMetrics(handler, w, r)
		m.requests.WithLabelValues(route, strconv.Itoa(result.Code)).Inc()
		if class := httpErrorClass(result.Code); class != "" {
			m.errors.WithLabelValues(route, class).Inc()
		}
		m.latency.WithLabelValues(route).Observe(result.Duration.Seconds())
	})
}

func (s *Server) RunOperations(ctx context.Context) {
	m := s.operations
	go s.runTenantMonitoring(ctx)
	go m.runNotifier(ctx)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		now := time.Now().UTC()
		probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		p, err := s.collectCore(probeCtx, now)
		cancel()
		if err != nil {
			slog.Warn("operations core collection failed", "error", err)
		} else {
			m.core.Store(p)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *operationsMonitor) runNotifier(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			var firing []alerting.Condition
			core, tenants := m.core.Load(), m.tenants.Load()
			coreFresh := core != nil && now.Sub(core.at) <= 2*time.Minute
			tenantsFresh := tenants != nil && now.Sub(tenants.at) <= 15*time.Minute
			if coreFresh {
				firing = append(firing, core.alerts...)
			}
			if tenantsFresh {
				firing = append(firing, tenants.alerts...)
			}
			if core == nil || now.Sub(core.at) > 2*time.Minute || (tenants != nil && now.Sub(tenants.at) > 15*time.Minute) {
				firing = append(firing, alerting.Condition{Name: "HostKitMonitoringStale"})
			}
			m.notifier.Observe(ctx, now.UTC(), firing, coreFresh && tenantsFresh)
		}
	}
}

func (s *Server) collectCore(ctx context.Context, now time.Time) (*operationSnapshot, error) {
	m := s.operations
	p := &operationSnapshot{at: now, queue: make([]repository.JobCount, 0)}
	queue, err := m.repo.JobCounts(ctx)
	if err != nil {
		return nil, err
	}
	terminal, err := m.repo.TerminalCounts(ctx, now.Add(-time.Hour))
	if err != nil {
		return nil, err
	}
	drift, err := m.repo.DriftCounts(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.sampleInventory(ctx, p); err != nil {
		return nil, err
	}
	reachable := s.readiness.agent != nil && s.readiness.agent(ctx) == nil
	m.sample(p, "agent_reachable", metricBool(reachable))
	p.alert("AgentDown", "", !reachable)
	if s.store != nil {
		if agents, err := s.store.Agents().List(ctx); err == nil {
			for _, agent := range agents {
				if agent.Status != "active" {
					continue
				}
				id := strconv.FormatInt(agent.ID, 10)
				up := agent.LastSeenAt != nil && now.Sub(*agent.LastSeenAt) < 2*time.Minute
				m.sample(p, "registered_agent_reachable", metricBool(up), id)
				p.alert("AgentDown", id, !up && now.Sub(agent.CreatedAt) > 2*time.Minute)
			}
		}
	}
	if s.monitorDiskPath != "" {
		if available, err := filesystemAvailable(s.monitorDiskPath); err == nil {
			m.sample(p, "disk_available_ratio", available)
			p.alert("DiskPressure", "", available < 0.1)
		}
	}

	if s.readiness.mail {
		healthy := s.currentMailHealth().Status == "ok"
		m.sample(p, "mail_healthy", metricBool(healthy))
		p.alert("MailHealthFailing", "", !healthy)
	}
	var pending, dead int64
	for key, count := range aggregateJobs(queue) {
		p.queue = append(p.queue, count)
		m.sample(p, "job_queue_depth", float64(count.Count), string(key.state), key.action)
		switch key.state {
		case repository.JobPending:
			pending += count.Count
			p.oldest = max(p.oldest, now.Sub(count.Oldest).Seconds())
		case repository.JobDead:
			dead += count.Count
		}
	}
	m.sample(p, "job_oldest_queued_seconds", p.oldest)
	m.sample(p, "job_dead_letters", float64(dead))
	p.alert("QueueBacklog", "", pending > 100)
	p.alert("OldestQueuedJob", "", p.oldest > 900)
	p.alert("DeadLetters", "", dead > 0)
	var total, failed int64
	for key, count := range aggregateJobs(terminal) {
		m.sample(p, "job_terminal_last_hour", float64(count.Count), string(key.state), key.action)
		if key.action == jobs.TenantInventoryAction {
			m.sample(p, "reconciler_runs_last_hour", float64(count.Count), string(key.state))
		}
		total += count.Count
		if key.state != repository.JobSucceeded {
			failed += count.Count
		}
	}
	p.alert("JobFailureRate", "", total >= 5 && float64(failed)/float64(total) > 0.1)
	for _, row := range aggregateDrift(drift) {
		m.sample(p, "drift_open", float64(row.Count), row.Kind)
		m.sample(p, "drift_oldest_detected_timestamp_seconds", float64(row.Oldest.Unix()), row.Kind)
		p.alert("ReconcilerDriftOpen", row.Kind, now.Sub(row.Oldest) > time.Hour)
	}
	return p, nil
}

func metricBool(ok bool) float64 {
	if ok {
		return 1
	}
	return 0
}

type metricJobKey struct {
	state  repository.JobStatus
	action string
}

func aggregateJobs(rows []repository.JobCount) map[metricJobKey]repository.JobCount {
	out := make(map[metricJobKey]repository.JobCount)
	for _, row := range rows {
		key := metricJobKey{row.Status, metricAction(row.Action)}
		item := out[key]
		item.Status, item.Action = key.state, key.action
		item.Count += row.Count
		if item.Oldest.IsZero() || row.Oldest.Before(item.Oldest) {
			item.Oldest = row.Oldest
		}
		out[key] = item
	}
	return out
}

func retryableDeadJob(job repository.Job) (string, bool) {
	if job.Type != "agent_action" {
		return metricAction(job.Type), false
	}
	var payload jobs.JobPayload
	if json.Unmarshal([]byte(job.Payload), &payload) != nil {
		return "other", false
	}
	return metricAction(payload.Action), payload.Database == nil && !payload.SealedSecrets && jobs.ManualJobAction(payload.Action)
}

func (s *Server) handleAdminHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	m := s.operations
	if m == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "operations monitoring unavailable"})
		return
	}
	deadBefore, err := healthCursor(r, "dead_before")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid dead_before"})
		return
	}
	driftBefore, err := healthCursor(r, "drift_before")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid drift_before"})
		return
	}
	dead, err := m.repo.DeadJobs(r.Context(), deadBefore, 51)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "dead letters unavailable"})
		return
	}
	drift, err := m.repo.OpenDrift(r.Context(), driftBefore, 51)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "open drift unavailable"})
		return
	}
	var nextDead, nextDrift int64
	if len(dead) > 50 {
		dead = dead[:50]
		nextDead = dead[49].ID
	}
	if len(drift) > 50 {
		drift = drift[:50]
		nextDrift = drift[49].ID
	}
	letters := make([]map[string]any, 0, len(dead))
	for _, job := range dead {
		action, retry := retryableDeadJob(job)
		letters = append(letters, map[string]any{"id": job.ID, "action": action, "retryable": retry, "tenant_id": job.TenantID, "attempts": job.Attempts})
	}
	w.Header().Set("Cache-Control", "no-store")
	alerts, err := m.notifier.RecentContext(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "load alert history failed"})
		return
	}
	summary := map[string]any{"readiness": s.checkReadiness(r.Context()), "dead_letters": letters, "drift": drift, "alerts": alerts, "next_dead": nextDead, "next_drift": nextDrift}
	if snapshot := m.core.Load(); snapshot != nil {
		summary["queue"], summary["oldest_queued_seconds"], summary["sampled_at"] = snapshot.queue, snapshot.oldest, snapshot.at
	}
	writeJSON(w, http.StatusOK, summary)
}

func healthCursor(r *http.Request, name string) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return math.MaxInt64, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err == nil && n < 1 {
		err = strconv.ErrRange
	}
	return n, err
}

func aggregateDrift(rows []repository.DriftCount) map[string]repository.DriftCount {
	out := make(map[string]repository.DriftCount)
	for _, row := range rows {
		kind := row.Kind
		switch kind {
		case "unix", "suspension", "containers", "routes", "quota", "mysql", "postgres", "postgres_schema", "mail", "probe":
		default:
			kind = "other"
		}
		item := out[kind]
		item.Kind = kind
		item.Count += row.Count
		if item.Oldest.IsZero() || row.Oldest.Before(item.Oldest) {
			item.Oldest = row.Oldest
		}
		out[kind] = item
	}
	return out
}

func httpErrorClass(code int) string {
	switch {
	case code >= 500:
		return "server"
	case code >= 400:
		return "client"
	default:
		return ""
	}
}

func (s *Server) sampleInventory(ctx context.Context, p *operationSnapshot) error {
	if s.store == nil {
		return nil
	}
	tenants, err := s.store.Tenants().List(ctx)
	if err != nil {
		return err
	}
	tenantCounts := zeroCounts("provisioning", "active", "suspended", "deleting", "deletion_failed", "deleted", "other")
	siteCounts := zeroCounts("draft", "legacy", "active", "stopped", "other")
	for _, tenant := range tenants {
		tenantCounts[metricTenantStatus(tenant.Status)]++
		sites, err := s.store.Sites().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return err
		}
		for _, site := range sites {
			siteCounts[metricSiteStatus(site.DeploymentStatus)]++
		}
	}
	for status, count := range tenantCounts {
		s.operations.sample(p, "tenants", float64(count), status)
	}
	for status, count := range siteCounts {
		s.operations.sample(p, "sites", float64(count), status)
	}
	return nil
}

func zeroCounts(statuses ...string) map[string]int {
	out := make(map[string]int, len(statuses))
	for _, status := range statuses {
		out[status] = 0
	}
	return out
}

func metricTenantStatus(status string) string {
	switch status {
	case "provisioning", "active", "suspended", "deleting", "deletion_failed", "deleted":
		return status
	default:
		return "other"
	}
}

func metricSiteStatus(status string) string {
	switch status {
	case "draft", "legacy", "active", "stopped":
		return status
	default:
		return "other"
	}
}

// MetricsAddrFromEnv prefers HOSTKIT_METRICS_ADDR, then METRICS_ADDR, then fallback.
func MetricsAddrFromEnv(getenv func(string) string, fallback string) string {
	if value := getenv("HOSTKIT_METRICS_ADDR"); value != "" {
		return value
	}
	if value := getenv("METRICS_ADDR"); value != "" {
		return value
	}
	return fallback
}

// MetricsTokenFromEnv prefers HOSTKIT_METRICS_TOKEN, then METRICS_TOKEN.
func MetricsTokenFromEnv(getenv func(string) string) string {
	if value := getenv("HOSTKIT_METRICS_TOKEN"); value != "" {
		return value
	}
	return getenv("METRICS_TOKEN")
}

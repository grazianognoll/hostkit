package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type agentMetrics struct {
	registry                      *prometheus.Registry
	actions, failures, rejections *prometheus.CounterVec
	duration                      *prometheus.HistogramVec
}

func newAgentMetrics() *agentMetrics {
	m := &agentMetrics{
		registry:   prometheus.NewRegistry(),
		actions:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hostkit_agent_actions_total", Help: "Executed agent actions."}, []string{"action"}),
		failures:   prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hostkit_agent_action_errors_total", Help: "Errors from executed agent actions."}, []string{"action"}),
		rejections: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "hostkit_agent_rejections_total", Help: "Rejected signatures and scopes."}, []string{"reason"}),
		duration:   prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "hostkit_agent_action_duration_seconds", Help: "Agent action execution time."}, []string{"action"}),
	}
	m.registry.MustRegister(m.actions, m.failures, m.rejections, m.duration, prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
	for _, reason := range []string{"signature", "scope"} {
		m.rejections.WithLabelValues(reason)
	}
	return m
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

func (s *Server) MetricsHandler(token string) http.Handler {
	mux := http.NewServeMux()
	expected := sha256.Sum256([]byte("Bearer " + token))
	handler := promhttp.HandlerFor(s.metrics.registry, promhttp.HandlerOpts{})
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

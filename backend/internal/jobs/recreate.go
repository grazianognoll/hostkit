package jobs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/alerting"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"github.com/prometheus/client_golang/prometheus"
)

const RecreateMissingAction = "reconcile_recreate_missing"

var RecreationMetrics = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "hostkit_reconcile_recreation_total",
	Help: "Recreation decisions and outcomes by resource class.",
}, []string{"class", "outcome"})

type RecreationConfig struct {
	mode               string
	enabled            map[string]bool
	hourly, maxMissing int
}

func LoadRecreationConfig() (RecreationConfig, error) {
	return parseRecreationConfig(os.Getenv)
}

func parseRecreationConfig(get func(string) string) (RecreationConfig, error) {
	cfg := RecreationConfig{mode: get("HOSTKIT_RECONCILE_RECREATE"), enabled: make(map[string]bool), hourly: 5, maxMissing: 20}
	switch cfg.mode {
	case "":
		cfg.mode = "off"
	case "off", "report", "on":
	default:
		return cfg, fmt.Errorf("HOSTKIT_RECONCILE_RECREATE must be off, report, or on")
	}
	for _, class := range []string{"databases", "db_users", "grants", "mail", "routing"} {
		name := "HOSTKIT_RECONCILE_RECREATE_" + strings.ToUpper(class)
		if raw := get(name); raw != "" {
			value, err := strconv.ParseBool(raw)
			if err != nil {
				return cfg, fmt.Errorf("%s must be a boolean", name)
			}
			cfg.enabled[class] = value
		}
	}
	for name, setting := range map[string]*int{"HOSTKIT_RECONCILE_RECREATE_PER_HOUR": &cfg.hourly, "HOSTKIT_RECONCILE_RECREATE_MAX_MISSING": &cfg.maxMissing} {
		if raw := get(name); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 {
				return cfg, fmt.Errorf("%s must be a positive integer", name)
			}
			*setting = value
		}
	}
	return cfg, nil
}

func (w *Worker) ConfigureRecreation(cfg RecreationConfig, notifier *alerting.Notifier) {
	w.recreation, w.recreationNotifier = cfg, notifier
}

type recreateTarget struct {
	action, domain string
	id             int64
	database       DatabaseTarget
}

func recreationClass(d repository.Drift) string {
	if d.Actual != "absent" || d.Expected == "absent" || d.Expected == "blocked" {
		return ""
	}
	prefix, _, _ := strings.Cut(d.Resource, ":")
	switch d.Kind {
	case "mysql", "postgres":
		switch prefix {
		case "db":
			return "databases"
		case "user":
			return "db_users"
		case "grant":
			return "grants"
		}
	case "postgres_schema":
		if prefix == "grant" {
			return "grants"
		}
	case "mail":
		if strings.Count(d.Resource, ":") == 1 && (prefix == "domain" || prefix == "mailbox" || prefix == "alias") {
			return "mail"
		}
	case "routes":
		if strings.HasPrefix(prefix, "site-") && strings.HasSuffix(prefix, "-web") {
			return "routing"
		}
	}
	return ""
}

func missingCount(all map[driftKey]repository.Drift) int {
	count := 0
	for _, d := range all {
		if d.Actual == "absent" && d.Expected != "absent" {
			count++
		}
	}
	return count
}

func (w *Worker) considerRecreation(ctx context.Context, job repository.Job, tenant repository.Tenant, desired inventoryTarget, actual tenantInventory, d repository.Drift, all map[driftKey]repository.Drift) error {
	cfg := w.recreation
	class := recreationClass(d)
	if (cfg.mode != "on" && cfg.mode != "report") || tenant.Status != "active" || !cfg.enabled[class] || desired.Recreate[driftKey{d.Kind, d.Resource}].action == "" || (d.RecreateStatus != "" && d.RecreateStatus != "eligible" && d.RecreateStatus != "circuit_open" && d.RecreateStatus != "rate_limited" && d.RecreateStatus != "deferred") {
		return nil
	}
	status := "eligible"
	switch {
	case missingCount(all) > cfg.maxMissing:
		status = "circuit_open"
	case cfg.mode == "on" && recreationReady(desired, actual, d, all):
		_, err := queueRecreation(ctx, w.store, tenant.ID, job.ActorID, d, false)
		return err
	}
	if status == d.RecreateStatus {
		return nil
	}
	RecreationMetrics.WithLabelValues(class, status).Inc()
	return w.store.Drift().SetRecreation(ctx, tenant.ID, d.ID, status, false)
}

func recreationReady(desired inventoryTarget, actual tenantInventory, d repository.Drift, all map[driftKey]repository.Drift) bool {
	target := desired.Recreate[driftKey{d.Kind, d.Resource}]
	if target.action == "" || recreationClass(d) == "" || actual.Sections[d.Kind] == nil || actual.Errors[d.Kind] != "" || actual.Sections["suspension"]["services"] != "active" {
		return false
	}
	switch target.action {
	case "mailcow_add_mailbox", "mailcow_sync_aliases":
		return actual.Sections["mail"]["domain:"+target.domain] == "active"
	case "update_domain_routing":
		service, _, _ := strings.Cut(d.Resource, ":")
		return actual.Sections["containers"][service] == "running" && !unexpectedHostResource(all)
	case "mysql_grant", "postgres_grant":
		_, rest, _ := strings.Cut(d.Resource, ":")
		db, user, ok := strings.Cut(rest, ":")
		engine, _, _ := strings.Cut(target.action, "_")
		section := actual.Sections[engine]
		role := section["user:"+user]
		return ok && section["db:"+db] == "present" && (role == "login" || role == "locked")
	}
	return true
}

var ErrRecreationUnavailable = errors.New("drift item cannot be recreated")

func EnqueueManualRecreation(ctx context.Context, store repository.Store, tenantID, actor, driftID int64) (job repository.Job, err error) {
	err = store.WithDatabaseTransaction(ctx, tenantID, func(ctx context.Context) error {
		tenant, err := store.Tenants().ByID(ctx, tenantID)
		if err != nil {
			return err
		}
		d, err := store.Drift().ByID(ctx, tenant.ID, driftID)
		if err != nil {
			return err
		}
		if tenant.Status != "active" || d.ResolvedAt != nil || recreationClass(d) == "" || (d.RecreateStatus == "queued" || d.RecreateStatus == "attempting") {
			return ErrRecreationUnavailable
		}
		worker := Worker{store: store}
		desired, err := worker.desiredInventory(ctx, tenant)
		if err != nil {
			return err
		}
		if desired.Recreate[driftKey{d.Kind, d.Resource}].action == "" {
			return ErrRecreationUnavailable
		}
		job, err = queueRecreation(ctx, store, tenant.ID, actor, d, true)
		return err
	})
	return
}

func queueRecreation(ctx context.Context, store repository.Store, tenantID, actor int64, d repository.Drift, manual bool) (repository.Job, error) {
	job, err := enqueueReconcileAction(ctx, store, tenantID, actor, RecreateMissingAction, map[string]any{"manual": manual}, "", d.ID)
	if err != nil {
		return job, err
	}
	return job, store.Drift().SetRecreation(ctx, tenantID, d.ID, "queued", false)
}

func (w *Worker) reserveRecreation(ctx context.Context, job repository.Job, p JobPayload) (bool, error) {
	if p.ReconcileDriftID < 1 {
		return false, w.finish(ctx, job, repository.JobCanceled, "invalid recreation drift")
	}
	reserved := false
	err := w.store.WithDatabaseTransaction(ctx, *job.TenantID, func(ctx context.Context) error {
		var err error
		reserved, err = w.store.Drift().ReserveRecreation(ctx, *job.TenantID, job.ID, time.Now(), max(1, w.recreation.hourly))
		if err != nil || reserved {
			return err
		}
		d, err := w.store.Drift().ByID(ctx, *job.TenantID, p.ReconcileDriftID)
		if err == nil && d.ResolvedAt == nil {
			if err := w.store.Drift().SetRecreation(ctx, *job.TenantID, d.ID, "rate_limited", false); err != nil {
				return err
			}
			RecreationMetrics.WithLabelValues(recreationClass(d), "rate_limited").Inc()
		}
		return w.finish(ctx, job, repository.JobCanceled, "recreation rate limited")
	})
	return reserved, err
}

func (w *Worker) recreateMissing(ctx context.Context, job repository.Job, tenant repository.Tenant, client *agentclient.Client, p JobPayload) (*jobNotification, error) {
	d, err := w.store.Drift().ByID(ctx, tenant.ID, p.ReconcileDriftID)
	if err != nil {
		return w.handleFailure(ctx, job, "cannot load recreation drift")
	}
	class := recreationClass(d)
	resetRequired := false
	finish := func(status string, result repository.JobStatus) (*jobNotification, error) {
		if err := w.store.Drift().SetRecreation(ctx, tenant.ID, d.ID, status, resetRequired); err != nil {
			return nil, err
		}
		RecreationMetrics.WithLabelValues(class, status).Inc()
		return nil, w.finish(ctx, job, result, status)
	}
	cfg := w.recreation
	var request struct {
		Manual bool `json:"manual"`
	}
	if json.Unmarshal(p.Input, &request) != nil || tenant.Status != "active" || class == "" ||
		(!request.Manual && (cfg.mode != "on" || !cfg.enabled[class])) {
		return finish("skipped", repository.JobCanceled)
	}
	desired, err := w.desiredInventory(ctx, tenant)
	if err != nil {
		return w.handleFailure(ctx, job, "cannot load desired resources")
	}
	callCtx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()
	actual, err := probeInventory(callCtx, job, tenant, client, desired)
	if err != nil {
		return w.handleFailure(ctx, job, "recreation inventory failed")
	}
	all := diffInventory(tenant.ID, desired, actual)
	key := driftKey{d.Kind, d.Resource}
	fresh, ok := all[key]
	if missingCount(all) > max(1, cfg.maxMissing) {
		return finish("circuit_open", repository.JobCanceled)
	}
	if actual.Sections[d.Kind] == nil || (ok && fresh.Actual == "absent" && !recreationReady(desired, actual, d, all)) {
		return finish("deferred", repository.JobCanceled)
	}
	if !ok || fresh.Actual != "absent" || fresh.Expected != d.Expected {
		return finish("skipped", repository.JobCanceled)
	}
	target := desired.Recreate[key]
	input, reset, err := w.recreationInput(ctx, tenant, job, d, target)
	if err != nil {
		return finish("blocked", repository.JobCanceled)
	}
	if err := w.store.Drift().SetRecreation(ctx, tenant.ID, d.ID, "attempting", false); err != nil {
		return nil, err
	}
	result, err := client.Execute(callCtx, agentclient.ExecuteRequest{Action: target.action, Tenant: tenant.SystemID, JobID: job.ID, Payload: input})
	if err != nil || result.Status != "ok" {
		if auditErr := w.auditRecreation(ctx, job, d, "failed", false); auditErr != nil {
			return nil, auditErr
		}
		return finish("failed", repository.JobDead)
	}
	resetRequired = reset
	if target.action == "mailcow_sync_aliases" {
		if err := w.confirmMailOperation(ctx, tenant.ID, JobPayload{Action: target.action, Input: input}, result.Output); err != nil {
			if auditErr := w.auditRecreation(ctx, job, d, "unconfirmed", false); auditErr != nil {
				return nil, auditErr
			}
			return finish("unconfirmed", repository.JobDead)
		}
	}
	// Successful commands can be no-ops. Resolve only after observing the change.
	if target.action == "mailcow_sync_aliases" {
		desired, err = w.desiredInventory(ctx, tenant)
		if err != nil {
			return nil, err
		}
	}
	observed, err := probeInventory(callCtx, job, tenant, client, desired)
	if err != nil || observed.Sections[d.Kind][d.Resource] == "" ||
		(class != "db_users" && !inventoryMatches(d.Kind, d.Resource, d.Expected, observed.Sections[d.Kind][d.Resource])) ||
		(class == "db_users" && observed.Sections[d.Kind][d.Resource] != "locked") {
		if auditErr := w.auditRecreation(ctx, job, d, "unconfirmed", reset); auditErr != nil {
			return nil, auditErr
		}
		notice, err := finish("unconfirmed", repository.JobDead)
		if reset {
			notice = &jobNotification{"credentials.reset_required", recreationDetail(job, d, reset)}
		}
		return notice, err
	}
	if err := w.store.Drift().SetRecreation(ctx, tenant.ID, d.ID, "recreated", reset); err != nil {
		return nil, err
	}
	if err := w.auditRecreation(ctx, job, d, "recreated", reset); err != nil {
		return nil, err
	}
	RecreationMetrics.WithLabelValues(class, "recreated").Inc()
	event := "job.succeeded"
	if reset {
		event = "credentials.reset_required"
	}
	return &jobNotification{event, recreationDetail(job, d, reset)}, w.finish(ctx, job, repository.JobSucceeded, "resource recreated")
}

func recreationDetail(job repository.Job, d repository.Drift, reset bool) string {
	detail, _ := json.Marshal(map[string]any{"resource": d.Resource, "kind": d.Kind, "reset_required": reset, "job_id": job.ID})
	return string(detail)
}

func (w *Worker) auditRecreation(ctx context.Context, job repository.Job, d repository.Drift, status string, reset bool) error {
	_, err := w.store.AuditLogs().Create(ctx, repository.AuditLog{ActorID: job.ActorID, ActorRole: "reconciler", TenantID: job.TenantID,
		Action: "reconcile.recreate", Target: fmt.Sprintf("drift:%d", d.ID), Result: status, Metadata: recreationDetail(job, d, reset)})
	return err
}

func (w *Worker) recreationInput(ctx context.Context, tenant repository.Tenant, job repository.Job, d repository.Drift, target recreateTarget) (json.RawMessage, bool, error) {
	fields := map[string]any{}
	reset := target.database.Kind == "user" || target.action == "mailcow_add_mailbox"
	if target.database.ID != 0 {
		var err error
		fields, err = target.database.Input(ctx, w.store, tenant.ID, target.action)
		if err != nil {
			return nil, false, err
		}
		for _, key := range []string{"db_name", "username"} {
			if name, ok := fields[key].(string); ok && !strings.HasPrefix(name, tenant.SystemID+"_") {
				return nil, false, ErrRecreationUnavailable
			}
		}
		fields["recreate_only"] = true
		if d.Kind == "mysql" && (target.database.Kind == "user" || target.database.Kind == "grant") {
			_, host, _ := strings.Cut(d.Resource, "@")
			fields["recreate_host"] = host
		}
		if target.database.Kind == "user" && d.Kind == "mysql" {
			fields["password"] = "Aa1!" + rand.Text()
		}
		raw, err := json.Marshal(fields)
		return raw, reset, err
	}
	fields["recreate_only"] = true
	if target.domain != "" {
		fields["domain"] = target.domain
	}
	if target.action == "update_domain_routing" {
		fields["site_id"] = target.id
	}
	if target.action == "mailcow_add_mailbox" {
		fields["mailbox_id"] = target.id
	}
	raw, _ := json.Marshal(fields)
	p := JobPayload{Action: target.action, Input: raw}
	if _, _, err := w.scopeJob(ctx, job, &p); err != nil {
		return nil, false, err
	}
	scoped := map[string]json.RawMessage{}
	if err := json.Unmarshal(p.Input, &scoped); err != nil {
		return nil, false, err
	}
	scoped["recreate_only"] = json.RawMessage("true")
	if target.action == "mailcow_add_mailbox" {
		scoped["password"], _ = json.Marshal("Aa1!" + rand.Text())
	}
	if target.action == "mailcow_sync_aliases" {
		source := strings.TrimPrefix(d.Resource, "alias:")
		scoped["recreate_source"], _ = json.Marshal(source)
	}
	raw, err := json.Marshal(scoped)
	return raw, reset, err
}

func (w *Worker) recreationAlerts(ctx context.Context, job repository.Job, p JobPayload, notification *jobNotification) {
	if w.recreationNotifier == nil || job.TenantID == nil {
		return
	}
	conditions := []alerting.Condition{}
	if notification != nil && notification.event == "credentials.reset_required" {
		conditions = append(conditions, alerting.Condition{Name: "ReconcilerCredentialsResetRequired", Resource: fmt.Sprintf("tenant:%d/drift:%d", *job.TenantID, p.ReconcileDriftID)})
	}
	items, err := w.store.Drift().Open(ctx, *job.TenantID)
	if err == nil {
		for _, item := range items {
			if item.RecreateStatus == "circuit_open" {
				conditions = append(conditions, alerting.Condition{Name: "ReconcilerRecreationCircuitOpen", Resource: fmt.Sprintf("tenant:%d", *job.TenantID)})
				break
			}
		}
	}
	if len(conditions) > 0 {
		w.recreationNotifier.Observe(ctx, time.Now(), conditions, false)
	}
}

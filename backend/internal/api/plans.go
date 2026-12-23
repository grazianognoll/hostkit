package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/billing"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

var planSlug = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
var planCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

func (s *Server) handlePlans(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	plans := s.store.Plans()
	var id int64
	if raw := r.PathValue("plan"); raw != "" {
		var err error
		id, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan ID"})
			return
		}
	}
	if r.Method == http.MethodGet {
		if id == 0 {
			list, err := plans.List(ctx)
			if writeQuotaError(w, err, "list plans failed") {
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"plans": s.operatorPlans(ctx, list)})
			return
		}
		plan, err := plans.ByID(ctx, id)
		if writePlanError(w, err) {
			return
		}
		if s.planOwner(ctx, plan.ID) != repository.OperatorResellerID {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
			return
		}
		writeJSON(w, http.StatusOK, plan)
		return
	}
	if r.Method == http.MethodDelete && id > 0 {
		err := plans.WithCatalogTransaction(ctx, func(ctx context.Context) error {
			deleted, err := plans.Delete(ctx, id)
			if err == nil && !deleted {
				if _, err = plans.ByID(ctx, id); err != nil {
					return err
				}
				return mailRequestError{http.StatusConflict, "default, assigned, or Stripe-linked plans cannot be deleted"}
			}
			return err
		})
		if !writePlanError(w, err) {
			w.WriteHeader(http.StatusNoContent)
		}
		return
	}
	if (id == 0 && r.Method != http.MethodPost) || (id > 0 && r.Method != http.MethodPut) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var input struct {
		StripePriceID *string                   `json:"stripe_price_id"`
		Name          string                    `json:"name"`
		Slug          string                    `json:"slug"`
		Active        *bool                     `json:"active"`
		PriceCents    int64                     `json:"price_cents"`
		Currency      string                    `json:"currency"`
		Interval      string                    `json:"interval"`
		Limits        repository.LimitOverrides `json:"limits"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan body"})
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Currency == "" {
		input.Currency = "USD"
	}
	if input.Interval == "" {
		input.Interval = "monthly"
	}
	if input.Active == nil {
		input.Active = ptr(true)
	}
	if input.Name == "" || len(input.Name) > 120 || strings.ContainsRune(input.Name, 0) || len(input.Slug) > 63 || !planSlug.MatchString(input.Slug) ||
		!planCurrency.MatchString(input.Currency) || input.PriceCents < 0 || (input.Interval != "monthly" && input.Interval != "yearly" && input.Interval != "none") ||
		(id == 1 && (input.Slug != "default" || !*input.Active)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid plan metadata"})
		return
	}
	if input.StripePriceID != nil && *input.StripePriceID != "" && (!stripePriceID.MatchString(*input.StripePriceID) || billing.RecurringInterval(input.Interval) == "") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid Stripe price ID or interval"})
		return
	}
	if err := repository.ValidateOverrides(input.Limits); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if id > 0 {
		existing, err := plans.ByID(ctx, id)
		if writePlanError(w, err) {
			return
		}
		if s.planOwner(ctx, existing.ID) != repository.OperatorResellerID {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan not found"})
			return
		}
	}
	plan := repository.Plan{ID: id, Name: input.Name, Slug: input.Slug, Active: *input.Active, PriceCents: input.PriceCents, Currency: input.Currency, Interval: input.Interval, Limits: repository.DefaultLimits(), ResellerID: repository.OperatorResellerID}
	for key, value := range input.Limits {
		if value == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan limits cannot be null"})
			return
		}
		plan.Limits[key] = *value
	}
	user := principalFromContext(ctx).User
	err := plans.WithCatalogTransaction(ctx, func(ctx context.Context) error {
		catalog, err := plans.List(ctx)
		if err != nil {
			return err
		}
		for _, item := range catalog {
			if item.ID != id && item.Slug == plan.Slug {
				return mailRequestError{http.StatusConflict, "plan slug already exists"}
			}
			if item.ID == id {
				plan.StripePriceID = item.StripePriceID
				if item.StripePriceID != "" && ((input.StripePriceID != nil && *input.StripePriceID != item.StripePriceID) ||
					item.PriceCents != plan.PriceCents || item.Currency != plan.Currency || item.Interval != plan.Interval) {
					return mailRequestError{http.StatusConflict, "create a new plan to change a linked Stripe price"}
				}
			}
		}
		linkingPrice := plan.StripePriceID == "" && input.StripePriceID != nil && *input.StripePriceID != ""
		if linkingPrice {
			plan.StripePriceID = *input.StripePriceID
			if s.stripe() == nil {
				return mailRequestError{http.StatusServiceUnavailable, "enable Stripe billing to link a price"}
			}
			if _, err := plans.ByStripePrice(ctx, plan.StripePriceID); err == nil {
				return mailRequestError{http.StatusConflict, "Stripe price already belongs to a plan"}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err := s.stripe().ValidatePrice(ctx, plan); err != nil {
				if errors.Is(err, billing.ErrPriceMismatch) {
					return mailRequestError{http.StatusBadRequest, "Stripe price does not match plan metadata"}
				}
				return err
			}
		}
		for _, item := range catalog {
			if item.ID == id && reflect.DeepEqual(item, plan) {
				return nil
			}
		}
		if id == 0 {
			plan, err = plans.Save(ctx, plan)
			if err == nil && linkingPrice {
				err = s.auditPlanPrice(ctx, &user, plan)
			}
			return err
		}
		plan, err = s.savePlanAndPublish(ctx, user, plan)
		if err == nil && linkingPrice {
			err = s.auditPlanPrice(ctx, &user, plan)
		}
		return err
	})
	if writeStripeError(w, err) {
		return
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	writeJSON(w, status, plan)
}

// The caller holds the catalog transaction. Lock affected tenants before the
// catalog change becomes visible to their quota checks.
func (s *Server) savePlanAndPublish(ctx context.Context, user repository.User, plan repository.Plan) (repository.Plan, error) {
	plans := s.store.Plans()
	tenants, err := plans.TenantIDs(ctx, plan.ID)
	if err != nil {
		return plan, err
	}
	before := make(map[int64]repository.TenantPlan, len(tenants))
	for _, id := range tenants {
		if err := s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
			item, err := plans.ForTenant(ctx, id)
			before[id] = item
			return err
		}); err != nil {
			return plan, err
		}
	}
	plan, err = plans.Save(ctx, plan)
	if err != nil {
		return plan, err
	}
	for _, id := range tenants {
		if err := s.publishPlanChange(ctx, user, id, before[id]); err != nil {
			return plan, err
		}
	}
	return plan, nil
}

func writePlanError(w http.ResponseWriter, err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "plan or tenant not found"})
		return true
	}
	return writeQuotaError(w, err, "plan operation failed")
}

func tenantPathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("tenant"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid tenant ID"})
		return 0, false
	}
	return id, true
}

func (s *Server) handleTenantPlan(w http.ResponseWriter, r *http.Request) {
	id, ok := tenantPathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	plans := s.store.Plans()
	if r.Method == http.MethodGet {
		plan, err := plans.ForTenant(ctx, id)
		if writePlanError(w, err) {
			return
		}
		tenant, err := s.store.Tenants().ByID(ctx, id)
		if writePlanError(w, err) {
			return
		}
		usage, err := s.tenantUsage(ctx, tenant, time.Now().UTC(), false)
		if writeQuotaError(w, err, "load tenant usage failed") {
			return
		}
		databaseUsers, err := s.store.ManagedDatabaseUsers().ListByTenantID(ctx, id)
		if writeQuotaError(w, err, "load database user count failed") {
			return
		}
		billingState, err := s.store.Billing().StripeState(ctx, id)
		if writePlanError(w, err) {
			return
		}
		type detailUsage struct {
			repository.UsageRecord
			DatabaseUsers int `json:"database_users"`
		}
		writeJSON(w, http.StatusOK, struct {
			repository.TenantPlan
			Usage   detailUsage            `json:"usage"`
			Billing repository.StripeState `json:"billing"`
		}{plan, detailUsage{usage, len(databaseUsers)}, billingState})
		return
	}
	if r.Method != http.MethodPatch {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var input struct {
		PlanID    *int64                    `json:"plan_id"`
		Overrides repository.LimitOverrides `json:"overrides"`
	}
	if err := decodeJSON(r, s.cfg.MaxBodyBytes, &input); err != nil || (input.PlanID == nil && len(input.Overrides) == 0) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide plan_id or overrides"})
		return
	}
	if err := repository.ValidateOverrides(input.Overrides); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	setAuditTenant(ctx, &id)
	user := principalFromContext(ctx).User
	var result repository.TenantPlan
	err := plans.WithCatalogTransaction(ctx, func(ctx context.Context) error {
		return s.store.WithDatabaseTransaction(ctx, id, func(ctx context.Context) error {
			if err := s.requireTenantMutation(ctx, id); err != nil {
				return err
			}
			before, err := plans.ForTenant(ctx, id)
			if err != nil {
				return err
			}
			if input.PlanID != nil {
				if *input.PlanID < 1 {
					return mailRequestError{http.StatusBadRequest, "invalid plan ID"}
				}
				plan, err := plans.ByID(ctx, *input.PlanID)
				if err != nil {
					return err
				}
				if !plan.Active && plan.ID != before.Plan.ID {
					return mailRequestError{http.StatusConflict, "plan is inactive"}
				}
				if err := s.makeBillingManual(ctx, id, user); err != nil {
					return err
				}
				if plan.ID != before.Plan.ID {
					if err := plans.Assign(ctx, id, plan.ID); err != nil {
						return err
					}
				}
			}
			if err := plans.SetOverrides(ctx, id, input.Overrides); err != nil {
				return err
			}
			result, err = plans.ForTenant(ctx, id)
			if err != nil {
				return err
			}
			return s.publishPlanChange(ctx, user, id, before)
		})
	})
	if !writePlanError(w, err) {
		writeJSON(w, http.StatusOK, result)
	}
}

func (s *Server) publishPlanChange(ctx context.Context, user repository.User, id int64, before repository.TenantPlan) error {
	_, err := s.publishPlanChangeJobs(ctx, user, id, before)
	return err
}

func (s *Server) publishPlanChangeJobs(ctx context.Context, user repository.User, id int64, before repository.TenantPlan) (map[string]int64, error) {
	after, err := s.store.Plans().ForTenant(ctx, id)
	if err != nil || reflect.DeepEqual(before, after) {
		return nil, err
	}
	tenant, err := s.store.Tenants().ByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if repository.TenantDeleting(tenant.Status) {
		return nil, nil
	}
	at := time.Now().UTC()
	queued, err := s.queuePlanJobs(ctx, user, tenant, before.Effective, after.Effective, at)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(after)
	if err != nil {
		return nil, err
	}
	return queued, s.store.Billing().Enqueue(ctx, repository.BillingEvent{ID: "plan.changed:" + rand.Text(), Type: "plan.changed", TenantID: id, OccurredAt: at.Unix(), Data: data})
}

func (s *Server) queuePlanJobs(ctx context.Context, user repository.User, tenant repository.Tenant, before, after repository.Limits, at time.Time) (map[string]int64, error) {
	queued := make(map[string]int64)
	changed := func(keys ...string) bool {
		for _, key := range keys {
			if before[key] != after[key] {
				return true
			}
		}
		return false
	}
	enqueue := func(action string, input map[string]any) error {
		job, err := s.enqueueAgentActionJob(ctx, user, action, &tenant.ID, input)
		if err == nil {
			queued[action] = job.ID
		}
		return err
	}
	if changed("max_disk_mb") {
		if err := enqueue("set_disk_quota", map[string]any{}); err != nil {
			return nil, err
		}
	}
	containersChanged := changed("max_sites", "max_cpu_cores", "max_memory_mb", "max_pids", "total_cpu_cores", "total_memory_mb", "total_pids")
	dbChanged := changed("max_database_size_mb")
	if tenant.Status == "suspended" && (containersChanged || dbChanged) {
		if err := s.store.Plans().DeferUntilResume(ctx, tenant.ID); err != nil {
			return nil, err
		}
	}
	if containersChanged && tenant.Status != "suspended" {
		if err := enqueue("set_container_limits", jobs.PlanContainerInput()); err != nil {
			return nil, err
		}
	}
	if dbChanged {
		databases, err := s.store.ManagedDatabases().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return nil, err
		}
		for _, db := range databases {
			if db.Status != "active" && db.Status != "over_quota" {
				continue
			}
			if tenant.Status == "suspended" && db.Engine == "mysql" {
				continue
			}
			if err := enqueue(jobs.PlanDatabaseQuotaAction, map[string]any{"database_id": db.ID}); err != nil {
				return nil, err
			}
		}
	}
	if changed("mailcow_mailbox_quota_mb", "mailcow_quota_mb", "mailcow_mailboxes", "mailcow_aliases") {
		domains, err := s.store.MailcowDomains().ListByTenantID(ctx, tenant.ID)
		if err != nil {
			return nil, err
		}
		for _, domain := range domains {
			if !domain.MailcowActive {
				continue
			}
			if err := enqueue(jobs.PlanMailQuotaAction, map[string]any{"domain_id": domain.ID}); err != nil {
				return nil, err
			}
		}
	}
	if s.cfg.BackupsEnabled && (tenant.Status == "active" || tenant.Status == "suspended") && changed(
		"backup_interval_days", "backup_start_minute_utc", "backup_window_minutes", "backup_keep_daily", "backup_keep_weekly", "backup_keep_monthly",
	) {
		job, err := jobs.EnqueueBackup(ctx, s.store, tenant, user.ID, nil, true, at)
		if err != nil && !errors.Is(err, jobs.ErrBackupBusy) {
			return nil, err
		}
		if job.ID != 0 {
			queued[repository.BackupRunJob] = job.ID
		}
	}

	return queued, nil
}

func (s *Server) handleBillingUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, ok := tenantPathID(w, r)
	if !ok {
		return
	}
	const day = "2006-01-02"
	from, errFrom := time.Parse(day, r.URL.Query().Get("from"))
	to, errTo := time.Parse(day, r.URL.Query().Get("to"))
	if errFrom != nil || errTo != nil || !from.Before(to) || to.After(from.AddDate(2, 0, 0)) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "use a UTC date range of up to two years with from before to"})
		return
	}
	records, err := s.store.Billing().Usage(r.Context(), id, from.Format(day), to.Format(day))
	if writeQuotaError(w, err, "load billing usage failed") {
		return
	}
	if len(records) == 0 {
		if _, err := s.store.Tenants().ByID(r.Context(), id); writePlanError(w, err) {
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": id, "from": from.Format(day), "to": to.Format(day), "days": len(records), "records": records, "summary": summarizeUsage(records)})
}

type usageMetric struct {
	Samples int     `json:"samples"`
	Peak    int64   `json:"peak"`
	Average float64 `json:"average"`
}

func (s *Server) planOwner(ctx context.Context, planID int64) string {
	plans, err := s.store.Resellers().ListPlans(ctx, repository.OperatorResellerID)
	if err != nil {
		return repository.OperatorResellerID
	}
	for _, plan := range plans {
		if plan.ID == planID {
			return repository.OperatorResellerID
		}
	}
	return "reseller"
}

func (s *Server) operatorPlans(ctx context.Context, plans []repository.Plan) []repository.Plan {
	out := make([]repository.Plan, 0, len(plans))
	for _, plan := range plans {
		if s.planOwner(ctx, plan.ID) == repository.OperatorResellerID {
			out = append(out, plan)
		}
	}
	return out
}

func summarizeUsage(records []repository.UsageRecord) map[string]usageMetric {
	summary := make(map[string]usageMetric)
	for _, u := range records {
		for key, value := range map[string]*int64{"disk_bytes": u.DiskBytes, "mysql_bytes": u.MySQLBytes, "postgres_bytes": u.PostgresBytes, "mail_bytes": u.MailBytes, "backup_bytes": u.BackupBytes, "sites": &u.Sites, "domains": &u.Domains, "databases": &u.Databases, "mailboxes": &u.Mailboxes} {
			if value == nil {
				continue
			}
			metric := summary[key]
			metric.Samples++
			metric.Peak = max(metric.Peak, *value)
			metric.Average += (float64(*value) - metric.Average) / float64(metric.Samples)
			summary[key] = metric
		}
	}
	return summary
}

func (s *Server) auditPlanPrice(ctx context.Context, user *repository.User, plan repository.Plan) error {
	return s.audit(ctx, user, "billing.plan.price_linked", "plan:"+strconv.FormatInt(plan.ID, 10), "success", "{}")
}

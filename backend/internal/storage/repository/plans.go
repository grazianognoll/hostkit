package repository

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

type Limits map[string]int64
type LimitOverrides map[string]*int64

type limitDefinition struct {
	name              string
	initial, min, max int64
}

var limitDefinitions = []limitDefinition{
	{"max_sites", 10, 0, 256},
	{"max_cron_jobs", 10, 0, 1000},
	{"max_domains", 20, 0, 100000},
	{"max_databases", 5, 0, 100000},
	{"max_database_users", 10, 0, 100000},
	{"max_database_size_mb", 1000000, 1, 1000000},
	{"max_mailboxes", 2147483647, 0, 2147483647},
	{"mailcow_mailboxes", 10, 0, 100000},
	{"mailcow_mailbox_quota_mb", 256, 0, 1000000},
	{"mailcow_quota_mb", 1024, 0, 1000000},
	{"mailcow_aliases", 50, 0, 100000},
	{"max_disk_mb", 10240, 1, 1048576},
	{"max_cpu_cores", 2, 1, 128},
	{"max_memory_mb", 1024, 16, 262144},
	{"max_pids", 256, 16, 4096},
	{"total_cpu_cores", 8, 1, 128},
	{"total_memory_mb", 5120, 16, 262144},
	{"total_pids", 1280, 16, 4096},
	{"backup_interval_days", 1, 1, 30},
	{"backup_start_minute_utc", 120, 0, 1439},
	{"backup_window_minutes", 180, 1, 1440},
	{"backup_keep_daily", 7, 1, 365},
	{"backup_keep_weekly", 4, 0, 365},
	{"backup_keep_monthly", 6, 0, 365},
}

func DefaultLimits() Limits {
	result := make(Limits, len(limitDefinitions))
	for _, d := range limitDefinitions {
		result[d.name] = d.initial
	}
	return result
}

func IsPlanLimit(name string) bool {
	return slices.ContainsFunc(limitDefinitions, func(d limitDefinition) bool { return d.name == name })
}

func ValidateOverrides(overrides LimitOverrides) error {
	for name, value := range overrides {
		i := slices.IndexFunc(limitDefinitions, func(d limitDefinition) bool { return d.name == name })
		if i < 0 {
			return fmt.Errorf("unknown limit %q", name)
		}
		d := limitDefinitions[i]
		if value != nil && (*value < d.min || *value > d.max) {
			return fmt.Errorf("%s must be between %d and %d", name, d.min, d.max)
		}
	}
	return nil
}

func (limits Limits) Get(name string) int {
	return int(limits[name])
}

type Plan struct {
	StripePriceID string `json:"stripe_price_id"`
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Slug          string `json:"slug"`
	Active        bool   `json:"active"`
	PriceCents    int64  `json:"price_cents"`
	Currency      string `json:"currency"`
	Interval      string `json:"interval"`
	Limits        Limits `json:"limits"`
	ResellerID    string `json:"reseller_id,omitempty"`
}

type TenantPlan struct {
	Plan      Plan           `json:"plan"`
	Overrides LimitOverrides `json:"overrides"`
	Effective Limits         `json:"effective_limits"`
}

type PlanRepository interface {
	List(context.Context) ([]Plan, error)
	ByID(context.Context, int64) (Plan, error)
	ByStripePrice(context.Context, string) (Plan, error)
	ReserveStripeSync(context.Context, int64, string) (string, error)
	Save(context.Context, Plan) (Plan, error)
	Delete(context.Context, int64) (bool, error)
	ForTenant(context.Context, int64) (TenantPlan, error)
	Assign(context.Context, int64, int64) error
	SetOverrides(context.Context, int64, LimitOverrides) error
	TenantIDs(context.Context, int64) ([]int64, error)
	DeferUntilResume(context.Context, int64) error
	TakeDeferred(context.Context, int64) (bool, error)
	WithCatalogTransaction(context.Context, func(context.Context) error) error
}

type SQLPlans struct {
	DB       *sql.DB
	Postgres bool
}

const planFields = "name,slug,active,price_cents,currency,billing_interval,stripe_price_id"

var limitFields = func() []string {
	fields := make([]string, 0, len(limitDefinitions))
	for _, d := range limitDefinitions {
		fields = append(fields, d.name)
	}
	return fields
}()

func readPlan(scanner interface{ Scan(...any) error }, overrides bool) (TenantPlan, error) {
	var result TenantPlan
	p := &result.Plan
	values := make([]int64, len(limitFields))
	nullable := make([]sql.NullInt64, len(limitFields))
	dest := []any{&p.ID, &p.Name, &p.Slug, &p.Active, &p.PriceCents, &p.Currency, &p.Interval, &p.StripePriceID}
	for i := range values {
		dest = append(dest, &values[i])
	}
	if overrides {
		for i := range nullable {
			dest = append(dest, &nullable[i])
		}
	}
	if err := scanner.Scan(dest...); err != nil {
		return result, err
	}
	p.Limits = make(Limits, len(values))
	result.Effective = make(Limits, len(values))
	result.Overrides = make(LimitOverrides)
	for i, d := range limitDefinitions {
		p.Limits[d.name] = values[i]
		effective := values[i]
		if nullable[i].Valid {
			v := nullable[i].Int64
			result.Overrides[d.name] = &v
			// Previous backup settings outside the supported range were ignored.
			if !strings.HasPrefix(d.name, "backup_") || (v >= d.min && v <= d.max) {
				effective = v
			}
		}
		if strings.HasPrefix(d.name, "total_") || d.name == "max_cpu_cores" || d.name == "max_memory_mb" || d.name == "max_pids" || d.name == "max_disk_mb" || d.name == "max_database_size_mb" {
			effective = max(d.min, min(effective, d.max))
		} else {
			// Keep legacy negative count limits as a disabled allocation and bound
			// values before converting to int or using them in a host request.
			effective = max(0, min(effective, 2147483647))
		}
		result.Effective[d.name] = effective
	}
	result.Effective["backup_window_minutes"] = min(result.Effective["backup_window_minutes"], 1440-result.Effective["backup_start_minute_utc"])
	return result, nil
}

func (r SQLPlans) List(ctx context.Context) ([]Plan, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT id,"+planFields+","+strings.Join(limitFields, ",")+" FROM plans ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]Plan, 0)
	for rows.Next() {
		item, err := readPlan(rows, false)
		if err != nil {
			return nil, err
		}
		result = append(result, item.Plan)
	}
	return result, rows.Err()
}

func (r SQLPlans) ByID(ctx context.Context, id int64) (Plan, error) {
	item, err := readPlan(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT id,"+planFields+","+strings.Join(limitFields, ",")+" FROM plans WHERE id=$1", id), false)
	return item.Plan, err
}

func (r SQLPlans) Save(ctx context.Context, p Plan) (Plan, error) {
	fields := append(strings.Split(planFields, ","), limitFields...)
	args := []any{p.Name, p.Slug, p.Active, p.PriceCents, p.Currency, p.Interval, p.StripePriceID}
	for _, name := range limitFields {
		args = append(args, p.Limits[name])
	}
	parts := make([]string, len(fields))
	for i, field := range fields {
		parts[i] = fmt.Sprintf("$%d", i+1)
		if p.ID > 0 {
			parts[i] = field + "=" + parts[i]
		}
	}
	query := "INSERT INTO plans (" + strings.Join(fields, ",") + ") VALUES (" + strings.Join(parts, ",") + ")"
	if p.ID > 0 {
		args = append(args, p.ID)
		query = "UPDATE plans SET " + strings.Join(parts, ",") + fmt.Sprintf(" WHERE id=$%d", len(args))
	}
	item, err := readPlan(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, query+" RETURNING id,"+planFields+","+strings.Join(limitFields, ","), args...), false)
	if err != nil {
		return item.Plan, err
	}
	if p.ID == 0 && PlanResellerID(p) != OperatorResellerID {
		if _, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE plans SET reseller_id=$1 WHERE id=$2`, PlanResellerID(p), item.Plan.ID); err != nil {
			return item.Plan, err
		}
	}
	item.Plan.ResellerID = PlanResellerID(p)
	if item.Plan.ResellerID == OperatorResellerID {
		_ = DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT COALESCE(reseller_id,'operator') FROM plans WHERE id=$1`, item.Plan.ID).Scan(&item.Plan.ResellerID)
	}
	return item.Plan, nil
}

func (r SQLPlans) Delete(ctx context.Context, id int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM plans WHERE id=$1 AND id<>1 AND stripe_price_id='' AND NOT EXISTS (SELECT 1 FROM tenant_plans WHERE plan_id=plans.id)`, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r SQLPlans) ForTenant(ctx context.Context, id int64) (TenantPlan, error) {
	fields := "p.id,p." + strings.ReplaceAll(planFields, ",", ",p.") + ",p." + strings.Join(limitFields, ",p.") + ",tp." + strings.Join(limitFields, ",tp.")
	return readPlan(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+fields+" FROM tenants t LEFT JOIN tenant_plans tp ON tp.tenant_id=t.id JOIN plans p ON p.id=COALESCE(tp.plan_id,1) WHERE t.id=$1", id), true)
}

func (r SQLPlans) Assign(ctx context.Context, id, plan int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO tenant_plans (tenant_id,plan_id) VALUES ($1,$2) ON CONFLICT(tenant_id) DO UPDATE SET plan_id=excluded.plan_id`, id, plan)
	return err
}

func (r SQLPlans) SetOverrides(ctx context.Context, id int64, overrides LimitOverrides) error {
	if len(overrides) == 0 {
		return nil
	}
	fields, values, updates := []string{"tenant_id", "plan_id"}, []string{"$1", "1"}, []string{}
	args := []any{id}
	for _, name := range limitFields {
		if value, ok := overrides[name]; ok {
			fields = append(fields, name)
			args = append(args, value)
			values = append(values, fmt.Sprintf("$%d", len(args)))
			updates = append(updates, name+"=excluded."+name)
		}
	}
	if len(updates) != len(overrides) {
		return fmt.Errorf("unknown plan limit")
	}
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "INSERT INTO tenant_plans ("+strings.Join(fields, ",")+") VALUES ("+strings.Join(values, ",")+") ON CONFLICT(tenant_id) DO UPDATE SET "+strings.Join(updates, ","), args...)
	return err
}

func (r SQLPlans) TenantIDs(ctx context.Context, plan int64) ([]int64, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT t.id FROM tenants t LEFT JOIN tenant_plans tp ON t.id=tp.tenant_id WHERE COALESCE(tp.plan_id,1)=$1 ORDER BY t.id`, plan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r SQLPlans) WithCatalogTransaction(ctx context.Context, fn func(context.Context) error) error {
	return DatabaseTransaction(ctx, r.DB, 0, r.Postgres, func(ctx context.Context) error {
		if _, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "UPDATE plans SET price_cents=price_cents WHERE id=1"); err != nil {
			return err
		}
		return fn(ctx)
	})
}

// EffectiveLimits loads the assigned plan and applies nullable tenant overrides.
func EffectiveLimits(ctx context.Context, store Store, tenantID int64) (Limits, error) {
	p, err := store.Plans().ForTenant(ctx, tenantID)
	return p.Effective, err
}

// Mailcow represents quotas in whole MiB and requires a positive limit for
// existing resources. Panel admission still treats a zero plan cap as disabled.
func MailDomainLimits(domain MailcowDomain, limits Limits) (domainQuota, mailboxQuota, mailboxes, aliases int) {
	domainQuota = max(1, min(domain.QuotaMB, int(limits["mailcow_quota_mb"])))
	mailboxQuota = max(1, min(domainQuota, int(limits["mailcow_mailbox_quota_mb"])))
	mailboxes = max(1, min(domain.MaxMailboxes, int(limits["mailcow_mailboxes"])))
	aliases = max(0, min(domain.MaxAliases, int(limits["mailcow_aliases"])))
	return
}

func (r SQLPlans) DeferUntilResume(ctx context.Context, id int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO tenant_plans (tenant_id,plan_id,reapply_on_resume) VALUES ($1,1,TRUE)
 ON CONFLICT(tenant_id) DO UPDATE SET reapply_on_resume=TRUE`, id)
	return err
}

func (r SQLPlans) TakeDeferred(ctx context.Context, id int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE tenant_plans SET reapply_on_resume=FALSE WHERE tenant_id=$1 AND reapply_on_resume=TRUE`, id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// PlanMailboxQuotas preserves allocations that fit the domain cap. When a
// downgrade would overallocate the domain, it shares the remaining budget
// across the existing mailboxes with a floor of 1 MiB per mailbox.
func PlanMailboxQuotas(boxes []MailcowMailbox, domainQuota, mailboxQuota int) map[int64]int {
	ordered := slices.Clone(boxes)
	slices.SortFunc(ordered, func(a, b MailcowMailbox) int {
		if n := cmp.Compare(a.QuotaMB, b.QuotaMB); n != 0 {
			return n
		}
		return cmp.Compare(a.ID, b.ID)
	})
	remaining := max(domainQuota, len(ordered))
	result := make(map[int64]int, len(ordered))
	for i, box := range ordered {
		quota := max(1, min(box.QuotaMB, mailboxQuota, remaining/(len(ordered)-i)))
		result[box.ID] = quota
		remaining -= quota
	}
	return result
}

func (r SQLPlans) ByStripePrice(ctx context.Context, price string) (Plan, error) {
	item, err := readPlan(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT id,"+planFields+","+strings.Join(limitFields, ",")+" FROM plans WHERE stripe_price_id=$1 AND stripe_price_id<>''", price), false)
	return item.Plan, err
}

func (r SQLPlans) ReserveStripeSync(ctx context.Context, id int64, key string) (string, error) {
	var reserved string
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `UPDATE plans SET stripe_sync_key=COALESCE(stripe_sync_key,$2) WHERE id=$1 RETURNING stripe_sync_key`, id, key).Scan(&reserved)
	return reserved, err
}

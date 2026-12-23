package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const OperatorResellerID = "operator"

var (
	ErrResellerNotFound      = errors.New("reseller not found")
	ErrResellerSuspended     = errors.New("reseller is suspended")
	ErrAllocationExceeded    = errors.New("reseller allocation exceeded")
	ErrAllocationBelowCommit = errors.New("allocation is below outstanding commitments")
	ErrPlanCeiling           = errors.New("plan exceeds reseller ceilings")
	ErrForeignResellerObject = errors.New("reseller object not found")
)

type Reseller struct {
	ID                 string    `json:"id"`
	Slug               string    `json:"slug"`
	DisplayName        string    `json:"display_name"`
	Status             string    `json:"status"`
	MaxTenants         int64     `json:"max_tenants"`
	MaxSites           int64     `json:"max_sites"`
	MaxDiskMB          int64     `json:"max_disk_mb"`
	MaxDBMB            int64     `json:"max_db_mb"`
	MaxMailMB          int64     `json:"max_mail_mb"`
	MaxRAMMB           int64     `json:"max_ram_mb"`
	MaxCPUMillicores   int64     `json:"max_cpu_millicores"`
	AllowedFeatures    []string  `json:"allowed_features"`
	AllowedFeaturesRaw string    `json:"-"`
	BillingRef         string    `json:"billing_ref"`
	BrandingRef        string    `json:"branding_ref"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type ResellerMembership struct {
	ID         int64     `json:"id"`
	UserID     int64     `json:"user_id"`
	ResellerID string    `json:"reseller_id"`
	Role       string    `json:"role"`
	Username   string    `json:"username,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type AllocationUsage struct {
	Tenants       int64 `json:"tenants"`
	Sites         int64 `json:"sites"`
	DiskMB        int64 `json:"disk_mb"`
	DBMB          int64 `json:"db_mb"`
	MailMB        int64 `json:"mail_mb"`
	RAMMB         int64 `json:"ram_mb"`
	CPUMillicores int64 `json:"cpu_millicores"`
	CustomerCount int64 `json:"customer_count"`
}

type AllocationReservation struct {
	ID                    int64     `json:"id"`
	ResellerID            string    `json:"reseller_id"`
	TenantID              int64     `json:"tenant_id"`
	SitesReserved         int64     `json:"sites_reserved"`
	DiskMBReserved        int64     `json:"disk_mb_reserved"`
	DBMBReserved          int64     `json:"db_mb_reserved"`
	MailMBReserved        int64     `json:"mail_mb_reserved"`
	RAMMBReserved         int64     `json:"ram_mb_reserved"`
	CPUMillicoresReserved int64     `json:"cpu_millicores_reserved"`
	Status                string    `json:"status"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

type ResellerSummary struct {
	Reseller
	Usage         AllocationUsage `json:"usage"`
	CustomerCount int64           `json:"customer_count"`
}

type ResellerRepository interface {
	Create(context.Context, Reseller) (Reseller, error)
	Update(context.Context, Reseller) (Reseller, error)
	ByID(context.Context, string) (Reseller, error)
	BySlug(context.Context, string) (Reseller, error)
	List(context.Context) ([]Reseller, error)
	AddMember(context.Context, ResellerMembership) (ResellerMembership, error)
	RemoveMember(ctx context.Context, resellerID string, userID int64) error
	Members(context.Context, string) ([]ResellerMembership, error)
	MembershipForUser(context.Context, int64) (ResellerMembership, Reseller, error)
	MemberUserIDs(context.Context, string) ([]int64, error)
	Usage(context.Context, string) (AllocationUsage, error)
	Reserve(ctx context.Context, resellerID string, tenantID int64, plan Plan) (AllocationReservation, error)
	Release(ctx context.Context, tenantID int64) error
	Reservation(ctx context.Context, tenantID int64) (AllocationReservation, error)
	WithLock(ctx context.Context, resellerID string, fn func(context.Context) error) error
	ListPlans(context.Context, string) ([]Plan, error)
	PlanByID(ctx context.Context, resellerID string, planID int64) (Plan, error)
	SavePlan(ctx context.Context, resellerID string, plan Plan) (Plan, error)
	ListTenants(context.Context, string) ([]Tenant, error)
	TenantByID(ctx context.Context, resellerID string, tenantID int64) (Tenant, error)
}

type SQLResellers struct {
	DB       *sql.DB
	Postgres bool
}

const resellerColumns = "id,slug,display_name,status,max_tenants,max_sites,max_disk_mb,max_db_mb,max_mail_mb,max_ram_mb,max_cpu_millicores,allowed_features_json,billing_ref,branding_ref,created_at,updated_at"

func scanReseller(row interface{ Scan(...any) error }) (Reseller, error) {
	var item Reseller
	err := row.Scan(&item.ID, &item.Slug, &item.DisplayName, &item.Status, &item.MaxTenants, &item.MaxSites, &item.MaxDiskMB, &item.MaxDBMB, &item.MaxMailMB, &item.MaxRAMMB, &item.MaxCPUMillicores, &item.AllowedFeaturesRaw, &item.BillingRef, &item.BrandingRef, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		return Reseller{}, err
	}
	item.AllowedFeatures = parseFeatures(item.AllowedFeaturesRaw)
	return item, nil
}

func parseFeatures(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}
	}
	var features []string
	if json.Unmarshal([]byte(raw), &features) != nil {
		return []string{}
	}
	return features
}

func encodeFeatures(features []string) string {
	if features == nil {
		features = []string{}
	}
	raw, err := json.Marshal(features)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func TenantResellerID(t Tenant) string {
	if strings.TrimSpace(t.ResellerID) == "" {
		return OperatorResellerID
	}
	return t.ResellerID
}

func PlanResellerID(p Plan) string {
	if strings.TrimSpace(p.ResellerID) == "" {
		return OperatorResellerID
	}
	return p.ResellerID
}

func FiniteLimit(limit int64) bool { return limit > 0 }

func PlanCommitment(plan Plan) AllocationReservation {
	limits := plan.Limits
	if limits == nil {
		limits = DefaultLimits()
	}
	cpu := limits["max_cpu_cores"]
	if cpu <= 0 {
		cpu = limits["total_cpu_cores"]
	}
	ram := limits["max_memory_mb"]
	if ram <= 0 {
		ram = limits["total_memory_mb"]
	}
	return AllocationReservation{
		SitesReserved:         limits["max_sites"],
		DiskMBReserved:        limits["max_disk_mb"],
		DBMBReserved:          limits["max_database_size_mb"],
		MailMBReserved:        limits["mailcow_quota_mb"],
		RAMMBReserved:         ram,
		CPUMillicoresReserved: cpu * 1000,
	}
}

func (r SQLResellers) Create(ctx context.Context, item Reseller) (Reseller, error) {
	if item.Status == "" {
		item.Status = "active"
	}
	item.AllowedFeaturesRaw = encodeFeatures(item.AllowedFeatures)
	return scanReseller(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `INSERT INTO resellers
		(id,slug,display_name,status,max_tenants,max_sites,max_disk_mb,max_db_mb,max_mail_mb,max_ram_mb,max_cpu_millicores,allowed_features_json,billing_ref,branding_ref)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING `+resellerColumns,
		item.ID, item.Slug, item.DisplayName, item.Status, item.MaxTenants, item.MaxSites, item.MaxDiskMB, item.MaxDBMB, item.MaxMailMB, item.MaxRAMMB, item.MaxCPUMillicores, item.AllowedFeaturesRaw, item.BillingRef, item.BrandingRef))
}

func (r SQLResellers) Update(ctx context.Context, item Reseller) (Reseller, error) {
	item.AllowedFeaturesRaw = encodeFeatures(item.AllowedFeatures)
	return scanReseller(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `UPDATE resellers SET
		display_name=$1,status=$2,max_tenants=$3,max_sites=$4,max_disk_mb=$5,max_db_mb=$6,max_mail_mb=$7,max_ram_mb=$8,max_cpu_millicores=$9,allowed_features_json=$10,billing_ref=$11,branding_ref=$12,updated_at=CURRENT_TIMESTAMP
		WHERE id=$13 RETURNING `+resellerColumns,
		item.DisplayName, item.Status, item.MaxTenants, item.MaxSites, item.MaxDiskMB, item.MaxDBMB, item.MaxMailMB, item.MaxRAMMB, item.MaxCPUMillicores, item.AllowedFeaturesRaw, item.BillingRef, item.BrandingRef, item.ID))
}

func (r SQLResellers) ByID(ctx context.Context, id string) (Reseller, error) {
	item, err := scanReseller(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT `+resellerColumns+` FROM resellers WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Reseller{}, ErrResellerNotFound
	}
	return item, err
}

func (r SQLResellers) BySlug(ctx context.Context, slug string) (Reseller, error) {
	item, err := scanReseller(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT `+resellerColumns+` FROM resellers WHERE slug=$1`, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Reseller{}, ErrResellerNotFound
	}
	return item, err
}

func (r SQLResellers) List(ctx context.Context) ([]Reseller, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT `+resellerColumns+` FROM resellers ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Reseller, 0)
	for rows.Next() {
		item, err := scanReseller(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r SQLResellers) AddMember(ctx context.Context, item ResellerMembership) (ResellerMembership, error) {
	if item.Role == "" {
		item.Role = "admin"
	}
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `INSERT INTO reseller_memberships (user_id,reseller_id,role) VALUES ($1,$2,$3) RETURNING id,user_id,reseller_id,role,created_at`,
		item.UserID, item.ResellerID, item.Role).Scan(&item.ID, &item.UserID, &item.ResellerID, &item.Role, &item.CreatedAt)
	return item, err
}

func (r SQLResellers) RemoveMember(ctx context.Context, resellerID string, userID int64) error {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM reseller_memberships WHERE reseller_id=$1 AND user_id=$2`, resellerID, userID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r SQLResellers) Members(ctx context.Context, resellerID string) ([]ResellerMembership, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT m.id,m.user_id,m.reseller_id,m.role,u.username,m.created_at
		FROM reseller_memberships m JOIN users u ON u.id=m.user_id WHERE m.reseller_id=$1 ORDER BY m.id`, resellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ResellerMembership, 0)
	for rows.Next() {
		var item ResellerMembership
		if err := rows.Scan(&item.ID, &item.UserID, &item.ResellerID, &item.Role, &item.Username, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r SQLResellers) MembershipForUser(ctx context.Context, userID int64) (ResellerMembership, Reseller, error) {
	var membership ResellerMembership
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT id,user_id,reseller_id,role,created_at FROM reseller_memberships WHERE user_id=$1 ORDER BY id LIMIT 1`, userID).
		Scan(&membership.ID, &membership.UserID, &membership.ResellerID, &membership.Role, &membership.CreatedAt)
	if err != nil {
		return ResellerMembership{}, Reseller{}, err
	}
	reseller, err := r.ByID(ctx, membership.ResellerID)
	return membership, reseller, err
}

func (r SQLResellers) MemberUserIDs(ctx context.Context, resellerID string) ([]int64, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT user_id FROM reseller_memberships WHERE reseller_id=$1`, resellerID)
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

func (r SQLResellers) Usage(ctx context.Context, resellerID string) (AllocationUsage, error) {
	var usage AllocationUsage
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT
		COALESCE(COUNT(*),0), COALESCE(SUM(sites_reserved),0), COALESCE(SUM(disk_mb_reserved),0), COALESCE(SUM(db_mb_reserved),0),
		COALESCE(SUM(mail_mb_reserved),0), COALESCE(SUM(ram_mb_reserved),0), COALESCE(SUM(cpu_millicores_reserved),0)
		FROM reseller_allocation_reservations WHERE reseller_id=$1 AND status='active'`, resellerID).
		Scan(&usage.Tenants, &usage.Sites, &usage.DiskMB, &usage.DBMB, &usage.MailMB, &usage.RAMMB, &usage.CPUMillicores)
	if err != nil {
		return usage, err
	}
	err = DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT COUNT(*) FROM tenants WHERE reseller_id=$1 AND status<>'deleted'`, resellerID).Scan(&usage.CustomerCount)
	return usage, err
}

func exceeds(limit, used, add int64) bool {
	return FiniteLimit(limit) && used+add > limit
}

func (r SQLResellers) Reserve(ctx context.Context, resellerID string, tenantID int64, plan Plan) (AllocationReservation, error) {
	var reserved AllocationReservation
	err := r.WithLock(ctx, resellerID, func(ctx context.Context) error {
		reseller, err := r.ByID(ctx, resellerID)
		if err != nil {
			return err
		}
		if reseller.Status != "active" {
			return ErrResellerSuspended
		}
		usage, err := r.Usage(ctx, resellerID)
		if err != nil {
			return err
		}
		commit := PlanCommitment(plan)
		if exceeds(reseller.MaxTenants, usage.Tenants, 1) ||
			exceeds(reseller.MaxSites, usage.Sites, commit.SitesReserved) ||
			exceeds(reseller.MaxDiskMB, usage.DiskMB, commit.DiskMBReserved) ||
			exceeds(reseller.MaxDBMB, usage.DBMB, commit.DBMBReserved) ||
			exceeds(reseller.MaxMailMB, usage.MailMB, commit.MailMBReserved) ||
			exceeds(reseller.MaxRAMMB, usage.RAMMB, commit.RAMMBReserved) ||
			exceeds(reseller.MaxCPUMillicores, usage.CPUMillicores, commit.CPUMillicoresReserved) {
			return ErrAllocationExceeded
		}
		if _, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE reseller_allocation_reservations SET status='released', updated_at=CURRENT_TIMESTAMP WHERE tenant_id=$1 AND status='active'`, tenantID); err != nil {
			return err
		}
		return DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `INSERT INTO reseller_allocation_reservations
			(reseller_id,tenant_id,sites_reserved,disk_mb_reserved,db_mb_reserved,mail_mb_reserved,ram_mb_reserved,cpu_millicores_reserved,status)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'active')
			RETURNING id,reseller_id,tenant_id,sites_reserved,disk_mb_reserved,db_mb_reserved,mail_mb_reserved,ram_mb_reserved,cpu_millicores_reserved,status,created_at,updated_at`,
			resellerID, tenantID, commit.SitesReserved, commit.DiskMBReserved, commit.DBMBReserved, commit.MailMBReserved, commit.RAMMBReserved, commit.CPUMillicoresReserved).
			Scan(&reserved.ID, &reserved.ResellerID, &reserved.TenantID, &reserved.SitesReserved, &reserved.DiskMBReserved, &reserved.DBMBReserved, &reserved.MailMBReserved, &reserved.RAMMBReserved, &reserved.CPUMillicoresReserved, &reserved.Status, &reserved.CreatedAt, &reserved.UpdatedAt)
	})
	return reserved, err
}

func (r SQLResellers) Release(ctx context.Context, tenantID int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE reseller_allocation_reservations SET status='released', updated_at=CURRENT_TIMESTAMP WHERE tenant_id=$1 AND status='active'`, tenantID)
	return err
}

func (r SQLResellers) Reservation(ctx context.Context, tenantID int64) (AllocationReservation, error) {
	var item AllocationReservation
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT id,reseller_id,tenant_id,sites_reserved,disk_mb_reserved,db_mb_reserved,mail_mb_reserved,ram_mb_reserved,cpu_millicores_reserved,status,created_at,updated_at
		FROM reseller_allocation_reservations WHERE tenant_id=$1 AND status='active'`, tenantID).
		Scan(&item.ID, &item.ResellerID, &item.TenantID, &item.SitesReserved, &item.DiskMBReserved, &item.DBMBReserved, &item.MailMBReserved, &item.RAMMBReserved, &item.CPUMillicoresReserved, &item.Status, &item.CreatedAt, &item.UpdatedAt)
	return item, err
}

func (r SQLResellers) WithLock(ctx context.Context, resellerID string, fn func(context.Context) error) error {
	return DatabaseTransaction(ctx, r.DB, 0, r.Postgres, func(ctx context.Context) error {
		query := `SELECT id FROM resellers WHERE id=$1`
		if r.Postgres {
			query += ` FOR UPDATE`
		}
		var id string
		if err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, query, resellerID).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrResellerNotFound
			}
			return err
		}
		return fn(ctx)
	})
}

func (r SQLResellers) ListPlans(ctx context.Context, resellerID string) ([]Plan, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT id,"+planFields+","+strings.Join(limitFields, ",")+" FROM plans WHERE reseller_id=$1 ORDER BY id", resellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Plan, 0)
	for rows.Next() {
		item, err := readPlan(rows, false)
		if err != nil {
			return nil, err
		}
		item.Plan.ResellerID = resellerID
		out = append(out, item.Plan)
	}
	return out, rows.Err()
}

func (r SQLResellers) PlanByID(ctx context.Context, resellerID string, planID int64) (Plan, error) {
	item, err := readPlan(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT id,"+planFields+","+strings.Join(limitFields, ",")+" FROM plans WHERE id=$1 AND reseller_id=$2", planID, resellerID), false)
	if errors.Is(err, sql.ErrNoRows) {
		return Plan{}, ErrForeignResellerObject
	}
	item.Plan.ResellerID = resellerID
	return item.Plan, err
}

func (r SQLResellers) SavePlan(ctx context.Context, resellerID string, p Plan) (Plan, error) {
	p.ResellerID = resellerID
	fields := append(strings.Split(planFields, ","), limitFields...)
	fields = append(fields, "reseller_id")
	args := []any{p.Name, p.Slug, p.Active, p.PriceCents, p.Currency, p.Interval, p.StripePriceID}
	for _, name := range limitFields {
		args = append(args, p.Limits[name])
	}
	args = append(args, resellerID)
	parts := make([]string, len(fields))
	for i, field := range fields {
		parts[i] = fmt.Sprintf("$%d", i+1)
		if p.ID > 0 {
			parts[i] = field + "=" + parts[i]
		}
	}
	query := "INSERT INTO plans (" + strings.Join(fields, ",") + ") VALUES (" + strings.Join(parts, ",") + ")"
	if p.ID > 0 {
		args = append(args, p.ID, resellerID)
		query = "UPDATE plans SET " + strings.Join(parts, ",") + fmt.Sprintf(" WHERE id=$%d AND reseller_id=$%d", len(args)-1, len(args))
	}
	item, err := readPlan(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, query+" RETURNING id,"+planFields+","+strings.Join(limitFields, ","), args...), false)
	if errors.Is(err, sql.ErrNoRows) {
		return Plan{}, ErrForeignResellerObject
	}
	item.Plan.ResellerID = resellerID
	return item.Plan, err
}

func scanOwnedTenant(scanner interface{ Scan(...any) error }) (Tenant, error) {
	var item Tenant
	var agentID sql.NullInt64
	if err := scanner.Scan(&item.ID, &item.ClientName, &item.SystemID, &item.UnixUID, &item.Status, &item.ServiceStatusJobID, &agentID, &item.CreatedAt, &item.UpdatedAt, &item.ResellerID); err != nil {
		return Tenant{}, err
	}
	if agentID.Valid {
		item.AgentID = &agentID.Int64
	}
	item.LinuxUser = item.SystemID
	item.BasePath = TenantBasePath(item.SystemID)
	if item.ResellerID == "" {
		item.ResellerID = OperatorResellerID
	}
	return item, nil
}

const ownedTenantColumns = "id, client_name, system_id, unix_uid, status, service_status_job_id, agent_id, created_at, updated_at, reseller_id"

func (r SQLResellers) ListTenants(ctx context.Context, resellerID string) ([]Tenant, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT `+ownedTenantColumns+` FROM tenants WHERE reseller_id=$1 AND status<>'deleted' ORDER BY id DESC`, resellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Tenant, 0)
	for rows.Next() {
		item, err := scanOwnedTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r SQLResellers) TenantByID(ctx context.Context, resellerID string, tenantID int64) (Tenant, error) {
	item, err := scanOwnedTenant(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT `+ownedTenantColumns+` FROM tenants WHERE id=$1 AND reseller_id=$2`, tenantID, resellerID))
	if errors.Is(err, sql.ErrNoRows) {
		return Tenant{}, ErrForeignResellerObject
	}
	return item, err
}

func AllocationFits(reseller Reseller, usage AllocationUsage) error {
	if exceeds(reseller.MaxTenants, 0, usage.Tenants) ||
		exceeds(reseller.MaxSites, 0, usage.Sites) ||
		exceeds(reseller.MaxDiskMB, 0, usage.DiskMB) ||
		exceeds(reseller.MaxDBMB, 0, usage.DBMB) ||
		exceeds(reseller.MaxMailMB, 0, usage.MailMB) ||
		exceeds(reseller.MaxRAMMB, 0, usage.RAMMB) ||
		exceeds(reseller.MaxCPUMillicores, 0, usage.CPUMillicores) {
		return ErrAllocationBelowCommit
	}
	return nil
}

func PlanWithinReseller(reseller Reseller, plan Plan) error {
	commit := PlanCommitment(plan)
	if FiniteLimit(reseller.MaxSites) && (commit.SitesReserved <= 0 || commit.SitesReserved > reseller.MaxSites) {
		return ErrPlanCeiling
	}
	if FiniteLimit(reseller.MaxDiskMB) && (commit.DiskMBReserved <= 0 || commit.DiskMBReserved > reseller.MaxDiskMB) {
		return ErrPlanCeiling
	}
	if FiniteLimit(reseller.MaxDBMB) && (commit.DBMBReserved <= 0 || commit.DBMBReserved > reseller.MaxDBMB) {
		return ErrPlanCeiling
	}
	if FiniteLimit(reseller.MaxMailMB) && (commit.MailMBReserved <= 0 || commit.MailMBReserved > reseller.MaxMailMB) {
		return ErrPlanCeiling
	}
	if FiniteLimit(reseller.MaxRAMMB) && (commit.RAMMBReserved <= 0 || commit.RAMMBReserved > reseller.MaxRAMMB) {
		return ErrPlanCeiling
	}
	if FiniteLimit(reseller.MaxCPUMillicores) && (commit.CPUMillicoresReserved <= 0 || commit.CPUMillicoresReserved > reseller.MaxCPUMillicores) {
		return ErrPlanCeiling
	}
	return nil
}

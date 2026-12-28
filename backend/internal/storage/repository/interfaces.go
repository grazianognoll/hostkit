package repository

import (
	"context"
	"errors"
	"time"
)

// Store groups repository interfaces so implementations can be swapped.
type Store interface {
	WordPress() WordPressRepository
	Deletions() DeletionRepository
	Notifications() NotificationRepository
	Cron() CronRepository
	APIIdempotency() APIIdempotencyRepository
	APIKeys() APIKeyRepository
	Users() UserRepository
	OIDC() OIDCRepository
	WithCredentialSession(ctx context.Context, userID int64, passwordHash, token string, fn func(context.Context) error) error
	ChangePassword(ctx context.Context, userID int64, previousHash, newHash, keepToken, resetToken string) error
	Tenants() TenantRepository
	Sessions() SessionRepository
	AuthFactors() AuthFactorRepository
	SFTPSettings() SFTPSettingRepository
	SSHKeys() SSHKeyRepository
	Sites() SiteRepository
	Deployments() DeploymentRepository
	SiteEnvironment() SiteEnvironmentRepository
	DNSZones() DNSZoneRepository
	Domains() DomainRepository
	EmailForwardRules() EmailForwardRuleRepository
	Jobs() JobRepository
	AuditLogs() AuditLogRepository
	Drift() DriftRepository
	Operations() OperationsRepository
	Plans() PlanRepository
	Resellers() ResellerRepository
	Billing() BillingRepository
	FeatureToggles() FeatureToggleRepository
	MailcowDomains() MailcowDomainRepository
	MailcowMailboxes() MailcowMailboxRepository
	WebmailSSO() WebmailSSORepository
	PasswordResetTokens() PasswordResetTokenRepository
	RecoveryCodes() RecoveryCodeRepository
	Agents() AgentRepository
	Placements() PlacementRepository
	Migrations() MigrationRepository
	WithDatabaseTransaction(context.Context, int64, func(context.Context) error) error
	DatabaseOperation(context.Context, string, int64, int64) (DatabaseOperation, error)
	SetDatabaseOperation(context.Context, string, int64, int64, DatabaseOperation) error
	ManagedDatabases() ManagedDatabaseRepository
	PostgresCleanup() CleanupRepository
	ManagedDatabaseUsers() ManagedDatabaseUserRepository
	ManagedDatabaseGrants() ManagedDatabaseGrantRepository
	ResourceUsages() ResourceUsageRepository
	Webhooks() WebhookRepository
	BackupLogs() BackupLogRepository
	Backups() BackupRepository
	CPanelImports() CPanelImports
	CPanelSources() CPanelSources
	Setup() SetupRepository
	PanelSettings() PanelSettingsRepository
}

type UserRepository interface {
	Create(context.Context, User) (User, error)
	Update(context.Context, User) (User, error)
	UpdatePasswordHash(ctx context.Context, userID int64, previousHash, newHash string) (bool, error)
	ByID(context.Context, int64) (User, error)
	ByUsername(context.Context, string) (User, error)
	ListByTenantID(context.Context, int64) ([]User, error)
}

type TenantRepository interface {
	Create(context.Context, Tenant) (Tenant, error)
	Update(context.Context, Tenant) (Tenant, error)
	ConfirmServiceStatus(ctx context.Context, tenantID, jobID int64, status string) error
	ActivateProvisioned(ctx context.Context, tenantID int64) error
	ByID(context.Context, int64) (Tenant, error)
	ByClientName(context.Context, string) (Tenant, error)
	List(context.Context) ([]Tenant, error)
	ListByReseller(context.Context, string) ([]Tenant, error)
}

type SessionRepository interface {
	Create(context.Context, Session) (Session, error)
	ByTokenID(context.Context, string) (Session, error)
	TouchByTokenID(context.Context, string) error
	DeleteByTokenID(context.Context, string) error
	DeleteByUserID(context.Context, int64) error
	DeleteExpired(context.Context) (int64, error)
}

type AuthFactorRepository interface {
	Create(context.Context, AuthFactor) (AuthFactor, error)
	ByID(context.Context, int64) (AuthFactor, error)
	ListByUserID(context.Context, int64) ([]AuthFactor, error)
	SetEnabled(context.Context, int64, bool) error
	EnableFirstFactor(ctx context.Context, userID, factorID int64) (bool, error)
}

type SFTPSettingRepository interface {
	ByTenantID(context.Context, int64) (SFTPSetting, error)
	Upsert(context.Context, SFTPSetting) (SFTPSetting, error)
}

type SSHKeyRepository interface {
	Create(context.Context, SSHKey) (SSHKey, error)
	ByID(context.Context, int64) (SSHKey, error)
	DeleteByID(context.Context, int64) error
	ListByTenantID(context.Context, int64) ([]SSHKey, error)
}

type SiteRepository interface {
	PHPSettings(ctx context.Context, tenantID, siteID int64) (version, settings string, err error)
	SetPHPSettings(ctx context.Context, tenantID, siteID int64, settings string) error
	ConfirmDeployment(ctx context.Context, tenantID, siteID int64, status string) error
	DeleteConfirmed(ctx context.Context, tenantID, siteID int64) error
	DueRouting(ctx context.Context, now int64) ([]Site, error)
	ClaimRouting(ctx context.Context, siteID, now, retry int64) error
	UpdateRuntime(ctx context.Context, tenantID, siteID int64, runtime, version string) error
	Create(context.Context, Site) (Site, error)
	ByID(context.Context, int64) (Site, error)
	ListByTenantID(context.Context, int64) ([]Site, error)
}

type DomainRepository interface {
	DueChecks(ctx context.Context, pendingCutoff, verifiedCutoff, graceCutoff int64) ([]Domain, error)
	ClaimCheck(context.Context, int64, int64, int64, int64, string) error
	FinishCheck(ctx context.Context, id, checkedAt int64, expected, status, pointing string, matched bool) error
	VerifiedApexToken(ctx context.Context, siteID int64, apex string) (string, error)
	ConfirmRouting(ctx context.Context, id, revision int64) error
	SetRouting(context.Context, int64, string) error
	Retire(context.Context, int64) (bool, error)

	SetVerified(ctx context.Context, id int64, verified bool) error
	Create(context.Context, Domain) (Domain, error)
	ByID(context.Context, int64) (Domain, error)
	ListBySiteID(context.Context, int64) ([]Domain, error)
	DeleteByID(context.Context, int64) error
	UpdateDNSStatus(context.Context, int64, string) error
}

type EmailForwardRuleRepository interface {
	Create(context.Context, EmailForwardRule) (EmailForwardRule, error)
	ByID(context.Context, int64) (EmailForwardRule, error)
	Update(context.Context, EmailForwardRule) (EmailForwardRule, error)
	DeleteByID(context.Context, int64) error
	ListByTenantID(context.Context, int64) ([]EmailForwardRule, error)
}

type JobRepository interface {
	Create(context.Context, Job) (Job, error)
	ByID(context.Context, int64) (Job, error)
	ClaimNextPending(context.Context) (Job, error)
	ClaimTenantDeletion(context.Context) (Job, error)
	ClaimBackup(context.Context) (Job, error)
	ClaimCPanelImport(context.Context) (Job, error)
	ClaimCPanelPull(context.Context) (Job, error)
	Heartbeat(context.Context, Job) error
	ChangeJob(context.Context, Job, JobStatus, string) error
	Finish(context.Context, int64, JobStatus, string, *string) error
	MarkRetry(context.Context, int64, int, time.Duration, *string) error
	ListRecent(context.Context, int) ([]Job, error)
	TenantJob(context.Context, int64, int64) (Job, error)
	ListTenantBefore(context.Context, int64, int64, int) ([]Job, error)
}

type AuditLogRepository interface {
	Create(context.Context, AuditLog) (AuditLog, error)
	ListRecent(context.Context, int) ([]AuditLog, error)
	List(context.Context, AuditFilter) ([]AuditLog, error)
	DeleteOlderThanDays(context.Context, int) (int64, error)
}

type FeatureToggleRepository interface {
	ListByTenantID(context.Context, int64) ([]FeatureToggle, error)
	Upsert(context.Context, FeatureToggle) (FeatureToggle, error)
	DeleteByTenantIDAndFeature(context.Context, int64, string) error
}

type AgentRepository interface {
	Create(context.Context, Agent) (Agent, error)
	Update(context.Context, Agent) (Agent, error)
	ByID(context.Context, int64) (Agent, error)
	List(context.Context) ([]Agent, error)
	DeleteByID(context.Context, int64) error
	TouchLastSeen(context.Context, int64) error
	LockByID(context.Context, int64) (Agent, error)
	ReserveCapacity(ctx context.Context, id, cpu, ram, disk, tenants int64) (bool, error)
	ReleaseCapacity(ctx context.Context, id, cpu, ram, disk, tenants int64) error
	UpdateHeartbeat(ctx context.Context, id int64, build, protocol, capabilities, hostMode, arch string) error
}

type PlacementRepository interface {
	Upsert(context.Context, TenantPlacement) (TenantPlacement, error)
	ByTenantID(context.Context, int64) (TenantPlacement, error)
	DeleteByTenantID(context.Context, int64) error
}

type MigrationRepository interface {
	Create(context.Context, TenantMigration) (TenantMigration, error)
	Update(context.Context, TenantMigration) (TenantMigration, error)
	ByID(context.Context, int64) (TenantMigration, error)
	ByIdempotencyKey(context.Context, string) (TenantMigration, error)
	ActiveByTenantID(context.Context, int64) (TenantMigration, error)
	List(context.Context, int) ([]TenantMigration, error)
}

var ErrDatabaseLimit = errors.New("database limit reached")

type ManagedDatabaseRepository interface {
	TenantIDByName(context.Context, string) (int64, error)
	Create(context.Context, ManagedDatabase) (ManagedDatabase, error)
	CreateWithinLimit(context.Context, ManagedDatabase, int) (ManagedDatabase, error)
	ByID(context.Context, int64) (ManagedDatabase, error)
	ListByTenantID(context.Context, int64) ([]ManagedDatabase, error)
	// Update persists the size limit, measured usage, quota status and block limit.
	Update(context.Context, ManagedDatabase) (ManagedDatabase, error)
	DeleteByID(context.Context, int64) error
}

type ManagedDatabaseUserRepository interface {
	ClearCredentialReset(context.Context, int64, int64) error
	SetRemoteCIDRs(context.Context, int64, string) error
	TenantIDByName(context.Context, string) (int64, error)
	Create(context.Context, ManagedDatabaseUser) (ManagedDatabaseUser, error)
	ByID(context.Context, int64) (ManagedDatabaseUser, error)
	ListByTenantID(context.Context, int64) ([]ManagedDatabaseUser, error)
	DeleteByID(context.Context, int64) error
}

type ManagedDatabaseGrantRepository interface {
	ByID(context.Context, int64) (ManagedDatabaseGrant, error)
	Create(context.Context, ManagedDatabaseGrant) (ManagedDatabaseGrant, error)
	ListByDatabaseID(context.Context, int64) ([]ManagedDatabaseGrant, error)
	ListByUserID(context.Context, int64) ([]ManagedDatabaseGrant, error)
	DeleteByID(context.Context, int64) error
}

type ResourceUsageRepository interface {
	// Create stores the disk limit effective when the usage was measured.
	Create(context.Context, ResourceUsage) (ResourceUsage, error)
	LatestByTenantID(context.Context, int64) (ResourceUsage, error)
	DeleteOlderThanDays(context.Context, int) (int64, error)
}

type WebhookRepository interface {
	Create(context.Context, Webhook) (Webhook, error)
	ByID(context.Context, int64) (Webhook, error)
	ListByTenantID(context.Context, int64) ([]Webhook, error)
	ListByEvent(context.Context, string) ([]Webhook, error)
	Update(context.Context, Webhook) (Webhook, error)
	DeleteByID(context.Context, int64) error
}

type BackupLogRepository interface {
	Create(context.Context, BackupLog) (BackupLog, error)
	ListRecent(context.Context, int) ([]BackupLog, error)
}

type PasswordResetTokenRepository interface {
	Create(context.Context, PasswordResetToken) (PasswordResetToken, error)
	ByToken(context.Context, string) (PasswordResetToken, error)
	DeleteExpired(context.Context) (int64, error)
}

type RecoveryCodeRepository interface {
	CreateBatch(context.Context, int64, []string) error // userID, codeHashes
	ListUnusedByUserID(context.Context, int64) ([]RecoveryCode, error)
	MarkUsed(context.Context, int64) error
	DeleteByUserID(context.Context, int64) error
}

type MailcowDomainRepository interface {
	SetDNSSettings(ctx context.Context, domainID, tenantID int64, provider, token string) error
	VerifiedOwnership(ctx context.Context, tenantID int64, hostname string, fresh bool) (bool, error)
	ManagedAliases(ctx context.Context, domainID int64) (map[string]int, error)
	SaveManagedAliases(ctx context.Context, tenantID, domainID int64, aliases map[string]int) error
	ReplaceManagedAlias(ctx context.Context, tenantID, domainID int64, source string, providerID int) error
	Create(context.Context, MailcowDomain) (MailcowDomain, error)
	Update(context.Context, MailcowDomain) (MailcowDomain, error)
	ByID(context.Context, int64) (MailcowDomain, error)
	ByDomainName(context.Context, string) (MailcowDomain, error)
	ListByTenantID(context.Context, int64) ([]MailcowDomain, error)
	DeleteByID(context.Context, int64) error
}

type MailcowMailboxRepository interface {
	SetCredentialReset(ctx context.Context, tenantID, mailboxID int64, required bool) error
	ConfirmProvisioned(ctx context.Context, tenantID, domainID, mailboxID int64) error
	ConfirmedLocalParts(ctx context.Context, tenantID, domainID int64) ([]string, error)
	Create(context.Context, MailcowMailbox) (MailcowMailbox, error)
	Update(context.Context, MailcowMailbox) (MailcowMailbox, error)
	ByID(context.Context, int64) (MailcowMailbox, error)
	ListByDomainID(context.Context, int64) ([]MailcowMailbox, error)
	ListByTenantID(context.Context, int64) ([]MailcowMailbox, error)
	CountByTenantID(context.Context, int64) (int64, error)
	DeleteByID(context.Context, int64) error
}

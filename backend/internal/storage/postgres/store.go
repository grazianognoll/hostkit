package postgres

import (
	"context"
	"database/sql"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

// Store implements repository.Store for PostgreSQL.
type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

func (s *Store) Users() repository.UserRepository               { return &userRepo{db: s.db} }
func (s *Store) OIDC() repository.OIDCRepository                { return repository.SQLOIDC{DB: s.db} }
func (s *Store) Tenants() repository.TenantRepository           { return &tenantRepo{db: s.db} }
func (s *Store) Sessions() repository.SessionRepository         { return repository.SQLSessions{DB: s.db} }
func (s *Store) AuthFactors() repository.AuthFactorRepository   { return &authFactorRepo{db: s.db} }
func (s *Store) SFTPSettings() repository.SFTPSettingRepository { return &sftpSettingRepo{db: s.db} }
func (s *Store) SSHKeys() repository.SSHKeyRepository           { return &sshKeyRepo{db: s.db} }
func (s *Store) Sites() repository.SiteRepository               { return &siteRepo{db: s.db} }
func (s *Store) Domains() repository.DomainRepository           { return &domainRepo{db: s.db} }
func (s *Store) EmailForwardRules() repository.EmailForwardRuleRepository {
	return &emailForwardRuleRepo{db: s.db}
}
func (s *Store) Jobs() repository.JobRepository { return repository.SQLJobs{DB: s.db, Postgres: true} }
func (s *Store) AuditLogs() repository.AuditLogRepository {
	return repository.SQLAudit{DB: s.db, Postgres: true}
}
func (s *Store) FeatureToggles() repository.FeatureToggleRepository {
	return &featureToggleRepo{db: s.db}
}
func (s *Store) MailcowDomains() repository.MailcowDomainRepository {
	return &mailcowDomainRepo{db: s.db}
}
func (s *Store) MailcowMailboxes() repository.MailcowMailboxRepository {
	return &mailcowMailboxRepo{db: s.db}
}
func (s *Store) WebmailSSO() repository.WebmailSSORepository {
	return repository.SQLWebmailSSO{DB: s.db}
}
func (s *Store) PasswordResetTokens() repository.PasswordResetTokenRepository {
	return repository.SQLResetTokens{DB: s.db}
}
func (s *Store) RecoveryCodes() repository.RecoveryCodeRepository {
	return &recoveryCodeRepo{db: s.db}
}
func (s *Store) ManagedDatabases() repository.ManagedDatabaseRepository {
	return &managedDatabaseRepo{db: s.db}
}
func (s *Store) ManagedDatabaseUsers() repository.ManagedDatabaseUserRepository {
	return &managedDatabaseUserRepo{db: s.db}
}
func (s *Store) ManagedDatabaseGrants() repository.ManagedDatabaseGrantRepository {
	return &managedDatabaseGrantRepo{db: s.db}
}
func (s *Store) ResourceUsages() repository.ResourceUsageRepository {
	return &resourceUsageRepo{db: s.db}
}
func (s *Store) Webhooks() repository.WebhookRepository     { return &webhookRepo{db: s.db} }
func (s *Store) BackupLogs() repository.BackupLogRepository { return &backupLogRepo{db: s.db} }
func (s *Store) Agents() repository.AgentRepository {
	return repository.SQLAgents{DB: s.db, Postgres: true}
}
func (s *Store) Placements() repository.PlacementRepository {
	return repository.SQLPlacements{DB: s.db}
}

func (s *Store) Migrations() repository.MigrationRepository {
	return repository.SQLMigrations{DB: s.db, Postgres: true}
}

type userRepo struct{ db *sql.DB }
type agentRepo struct{ db *sql.DB }
type tenantRepo struct{ db *sql.DB }
type authFactorRepo struct{ db *sql.DB }
type sftpSettingRepo struct{ db *sql.DB }
type sshKeyRepo struct{ db *sql.DB }
type siteRepo struct{ db *sql.DB }
type domainRepo struct{ db *sql.DB }
type emailForwardRuleRepo struct{ db *sql.DB }
type featureToggleRepo struct{ db *sql.DB }
type mailcowDomainRepo struct{ db *sql.DB }
type mailcowMailboxRepo struct{ db *sql.DB }
type recoveryCodeRepo struct{ db *sql.DB }
type managedDatabaseRepo struct{ db *sql.DB }
type managedDatabaseUserRepo struct{ db *sql.DB }
type managedDatabaseGrantRepo struct{ db *sql.DB }
type resourceUsageRepo struct{ db *sql.DB }
type webhookRepo struct{ db *sql.DB }
type backupLogRepo struct{ db *sql.DB }

func (s *Store) WithDatabaseTransaction(ctx context.Context, tenantID int64, fn func(context.Context) error) error {
	return repository.DatabaseTransaction(ctx, s.db, tenantID, true, fn)
}

func (s *Store) DatabaseOperation(ctx context.Context, kind string, tenantID, id int64) (repository.DatabaseOperation, error) {
	return repository.ReadDatabaseOperation(ctx, s.db, kind, tenantID, id)
}

func (s *Store) SetDatabaseOperation(ctx context.Context, kind string, tenantID, id int64, op repository.DatabaseOperation) error {
	return repository.WriteDatabaseOperation(ctx, s.db, kind, tenantID, id, op)
}

func (s *Store) Backups() repository.BackupRepository {
	return repository.SQLBackups{DB: s.db}
}

func (s *Store) Drift() repository.DriftRepository { return repository.SQLDrift{DB: s.db} }

func (s *Store) Operations() repository.OperationsRepository {
	return repository.SQLOperations{DB: s.db, Postgres: true}
}

func (s *Store) Plans() repository.PlanRepository {
	return repository.SQLPlans{DB: s.db, Postgres: true}
}

func (s *Store) Resellers() repository.ResellerRepository {
	return repository.SQLResellers{DB: s.db, Postgres: true}
}

func (s *Store) Billing() repository.BillingRepository { return repository.SQLBilling{DB: s.db} }

func (s *Store) ChangePassword(ctx context.Context, userID int64, previousHash, newHash, keepToken, resetToken string) error {
	return repository.ChangePassword(ctx, s.db, userID, previousHash, newHash, keepToken, resetToken)
}

func (s *Store) WithCredentialSession(ctx context.Context, userID int64, passwordHash, token string, fn func(context.Context) error) error {
	return repository.WithCredentialSession(ctx, s.db, userID, passwordHash, token, fn)
}

func (s *Store) PostgresCleanup() repository.CleanupRepository {
	return repository.SQLCleanup{DB: s.db}
}

func (s *Store) CPanelImports() repository.CPanelImports {
	return repository.SQLCPanelImports{DB: s.db}
}

func (s *Store) APIKeys() repository.APIKeyRepository {
	return repository.SQLAPIKeys{DB: s.db, Postgres: true}
}

func (s *Store) APIIdempotency() repository.APIIdempotencyRepository {
	return repository.SQLAPIIdempotency{DB: s.db}
}

func (s *Store) SiteEnvironment() repository.SiteEnvironmentRepository {
	return repository.SQLSiteEnvironment{DB: s.db}
}

func (s *Store) DNSZones() repository.DNSZoneRepository {
	return repository.SQLDNSZones{DB: s.db}
}

func (s *Store) Deployments() repository.DeploymentRepository {
	return repository.SQLDeployments{DB: s.db}
}

func (s *Store) CPanelSources() repository.CPanelSources {
	return repository.SQLCPanelSources{DB: s.db}
}

func (s *Store) Deletions() repository.DeletionRepository {
	return repository.SQLDeletion{DB: s.db, Postgres: true}
}
func (s *Store) Notifications() repository.NotificationRepository {
	return repository.SQLNotifications{DB: s.db, Postgres: true}
}
func (s *Store) Cron() repository.CronRepository { return repository.SQLCron{DB: s.db} }

func (s *Store) WordPress() repository.WordPressRepository {
	return repository.SQLWordPress{DB: s.db}
}

func (s *Store) Setup() repository.SetupRepository {
	return repository.SQLSetup{DB: s.db, Postgres: true}
}

func (s *Store) PanelSettings() repository.PanelSettingsRepository {
	return repository.SQLPanelSettings{DB: s.db, Postgres: true}
}

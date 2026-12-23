package sqlite

import (
	"context"
	"database/sql"

	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type Store struct {
	db *sql.DB
}

func NewStore(db *sql.DB) *Store {
	return &Store{db: db}
}

func (s *Store) Users() repository.UserRepository {
	return &userRepository{db: s.db}
}

func (s *Store) OIDC() repository.OIDCRepository {
	return repository.SQLOIDC{DB: s.db}
}

func (s *Store) Tenants() repository.TenantRepository {
	return &tenantRepository{db: s.db}
}

func (s *Store) Sessions() repository.SessionRepository {
	return repository.SQLSessions{DB: s.db}
}

func (s *Store) AuthFactors() repository.AuthFactorRepository {
	return &authFactorRepository{db: s.db}
}

func (s *Store) SFTPSettings() repository.SFTPSettingRepository {
	return &sftpSettingRepository{db: s.db}
}

func (s *Store) SSHKeys() repository.SSHKeyRepository {
	return &sshKeyRepository{db: s.db}
}

func (s *Store) Sites() repository.SiteRepository {
	return &siteRepository{db: s.db}
}

func (s *Store) Domains() repository.DomainRepository {
	return &domainRepository{db: s.db}
}

func (s *Store) EmailForwardRules() repository.EmailForwardRuleRepository {
	return &emailForwardRuleRepository{db: s.db}
}

func (s *Store) Jobs() repository.JobRepository {
	return repository.SQLJobs{DB: s.db, Postgres: false}
}

func (s *Store) AuditLogs() repository.AuditLogRepository {
	return repository.SQLAudit{DB: s.db, Postgres: false}
}

func (s *Store) FeatureToggles() repository.FeatureToggleRepository {
	return &featureToggleRepository{db: s.db}
}

func (s *Store) Agents() repository.AgentRepository {
	return repository.SQLAgents{DB: s.db, Postgres: false}
}

func (s *Store) Placements() repository.PlacementRepository {
	return repository.SQLPlacements{DB: s.db}
}

func (s *Store) Migrations() repository.MigrationRepository {
	return repository.SQLMigrations{DB: s.db, Postgres: false}
}

func (s *Store) ManagedDatabases() repository.ManagedDatabaseRepository {
	return &managedDatabaseRepository{db: s.db}
}

func (s *Store) ManagedDatabaseUsers() repository.ManagedDatabaseUserRepository {
	return &managedDatabaseUserRepository{db: s.db}
}

func (s *Store) ManagedDatabaseGrants() repository.ManagedDatabaseGrantRepository {
	return &managedDatabaseGrantRepository{db: s.db}
}

func (s *Store) ResourceUsages() repository.ResourceUsageRepository {
	return &resourceUsageRepository{db: s.db}
}

func (s *Store) Webhooks() repository.WebhookRepository {
	return &webhookRepository{db: s.db}
}

func (s *Store) BackupLogs() repository.BackupLogRepository {
	return &backupLogRepository{db: s.db}
}

func (s *Store) PasswordResetTokens() repository.PasswordResetTokenRepository {
	return repository.SQLResetTokens{DB: s.db}
}

func (s *Store) RecoveryCodes() repository.RecoveryCodeRepository {
	return &recoveryCodeRepository{db: s.db}
}

func (s *Store) MailcowDomains() repository.MailcowDomainRepository {
	return &mailcowDomainRepository{db: s.db}
}

func (s *Store) MailcowMailboxes() repository.MailcowMailboxRepository {
	return &mailcowMailboxRepository{db: s.db}
}

func (s *Store) WebmailSSO() repository.WebmailSSORepository {
	return repository.SQLWebmailSSO{DB: s.db}
}

type userRepository struct{ db *sql.DB }
type tenantRepository struct{ db *sql.DB }
type authFactorRepository struct{ db *sql.DB }
type sftpSettingRepository struct{ db *sql.DB }
type sshKeyRepository struct{ db *sql.DB }
type siteRepository struct{ db *sql.DB }
type domainRepository struct{ db *sql.DB }
type emailForwardRuleRepository struct{ db *sql.DB }
type featureToggleRepository struct{ db *sql.DB }
type agentRepository struct{ db *sql.DB }
type managedDatabaseRepository struct{ db *sql.DB }
type managedDatabaseUserRepository struct{ db *sql.DB }
type managedDatabaseGrantRepository struct{ db *sql.DB }
type resourceUsageRepository struct{ db *sql.DB }
type webhookRepository struct{ db *sql.DB }
type backupLogRepository struct{ db *sql.DB }
type recoveryCodeRepository struct{ db *sql.DB }
type mailcowDomainRepository struct{ db *sql.DB }
type mailcowMailboxRepository struct{ db *sql.DB }

func (s *Store) WithDatabaseTransaction(ctx context.Context, tenantID int64, fn func(context.Context) error) error {
	return repository.DatabaseTransaction(ctx, s.db, tenantID, false, fn)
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
	return repository.SQLOperations{DB: s.db, Postgres: false}
}

func (s *Store) Plans() repository.PlanRepository {
	return repository.SQLPlans{DB: s.db, Postgres: false}
}

func (s *Store) Resellers() repository.ResellerRepository {
	return repository.SQLResellers{DB: s.db, Postgres: false}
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
	return repository.SQLAPIKeys{DB: s.db, Postgres: false}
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
	return repository.SQLDeletion{DB: s.db, Postgres: false}
}
func (s *Store) Notifications() repository.NotificationRepository {
	return repository.SQLNotifications{DB: s.db}
}
func (s *Store) Cron() repository.CronRepository { return repository.SQLCron{DB: s.db} }

func (s *Store) WordPress() repository.WordPressRepository {
	return repository.SQLWordPress{DB: s.db}
}

func (s *Store) Setup() repository.SetupRepository {
	return repository.SQLSetup{DB: s.db}
}

func (s *Store) PanelSettings() repository.PanelSettingsRepository {
	return repository.SQLPanelSettings{DB: s.db}
}

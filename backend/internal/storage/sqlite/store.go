package sqlite

import (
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

func (s *Store) Tenants() repository.TenantRepository {
	return &tenantRepository{db: s.db}
}

func (s *Store) Sessions() repository.SessionRepository {
	return &sessionRepository{db: s.db}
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
	return &jobRepository{db: s.db}
}

func (s *Store) AuditLogs() repository.AuditLogRepository {
	return &auditLogRepository{db: s.db}
}

func (s *Store) FeatureToggles() repository.FeatureToggleRepository {
	return &featureToggleRepository{db: s.db}
}

func (s *Store) MailcowDomains() repository.MailcowDomainRepository {
	return &mailcowDomainRepository{db: s.db}
}

func (s *Store) MailcowMailboxes() repository.MailcowMailboxRepository {
	return &mailcowMailboxRepository{db: s.db}
}

type userRepository struct{ db *sql.DB }
type tenantRepository struct{ db *sql.DB }
type sessionRepository struct{ db *sql.DB }
type authFactorRepository struct{ db *sql.DB }
type sftpSettingRepository struct{ db *sql.DB }
type sshKeyRepository struct{ db *sql.DB }
type siteRepository struct{ db *sql.DB }
type domainRepository struct{ db *sql.DB }
type emailForwardRuleRepository struct{ db *sql.DB }
type jobRepository struct{ db *sql.DB }
type auditLogRepository struct{ db *sql.DB }
type featureToggleRepository struct{ db *sql.DB }
type mailcowDomainRepository struct{ db *sql.DB }
type mailcowMailboxRepository struct{ db *sql.DB }

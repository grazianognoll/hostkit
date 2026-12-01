package postgres

import (
	"context"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (r *mailcowDomainRepo) VerifiedOwnership(ctx context.Context, tenantID int64, hostname string, fresh bool) (bool, error) {
	return repository.VerifiedMailOwnership(ctx, r.db, tenantID, hostname, fresh)
}

func (r *mailcowDomainRepo) ManagedAliases(ctx context.Context, domainID int64) (map[string]int, error) {
	return repository.ReadManagedMailAliases(ctx, r.db, domainID)
}

func (r *mailcowDomainRepo) SaveManagedAliases(ctx context.Context, tenantID, domainID int64, aliases map[string]int) error {
	return repository.WriteManagedMailAliases(ctx, r.db, tenantID, domainID, aliases)
}

func (r *mailcowDomainRepo) SetDNSSettings(ctx context.Context, domainID, tenantID int64, provider, token string) error {
	return repository.WriteMailDNSSettings(ctx, r.db, domainID, tenantID, provider, token)
}

func (r *mailcowMailboxRepo) ConfirmProvisioned(ctx context.Context, tenantID, domainID, mailboxID int64) error {
	return repository.ConfirmMailProvision(ctx, r.db, tenantID, domainID, mailboxID)
}

func (r *mailcowMailboxRepo) ConfirmedLocalParts(ctx context.Context, tenantID, domainID int64) ([]string, error) {
	return repository.ConfirmedMailLocalParts(ctx, r.db, tenantID, domainID)
}

func (r *mailcowDomainRepo) ReplaceManagedAlias(ctx context.Context, tenantID, domainID int64, source string, providerID int) error {
	return repository.ReplaceManagedMailAlias(ctx, r.db, tenantID, domainID, source, providerID)
}

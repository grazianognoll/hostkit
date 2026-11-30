package postgres

import (
	"context"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (r *mailcowDomainRepo) VerifiedOwnership(ctx context.Context, tenantID int64, hostname string) (bool, error) {
	return repository.VerifiedMailOwnership(ctx, r.db, tenantID, hostname)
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

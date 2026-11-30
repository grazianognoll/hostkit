package sqlite

import (
	"context"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func (r *mailcowDomainRepository) VerifiedOwnership(ctx context.Context, tenantID int64, hostname string) (bool, error) {
	return repository.VerifiedMailOwnership(ctx, r.db, tenantID, hostname)
}

func (r *mailcowDomainRepository) ManagedAliases(ctx context.Context, domainID int64) (map[string]int, error) {
	return repository.ReadManagedMailAliases(ctx, r.db, domainID)
}

func (r *mailcowDomainRepository) SaveManagedAliases(ctx context.Context, tenantID, domainID int64, aliases map[string]int) error {
	return repository.WriteManagedMailAliases(ctx, r.db, tenantID, domainID, aliases)
}

func (r *mailcowDomainRepository) SetDNSSettings(ctx context.Context, domainID, tenantID int64, provider, token string) error {
	return repository.WriteMailDNSSettings(ctx, r.db, domainID, tenantID, provider, token)
}

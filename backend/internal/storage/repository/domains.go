package repository

import "context"

func ActiveTenantDomains(ctx context.Context, store Store, tenantID int64) ([]string, error) {
	sites, err := store.Sites().ListByTenantID(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, site := range sites {
		domains, err := store.Domains().ListBySiteID(ctx, site.ID)
		if err != nil {
			return nil, err
		}
		for _, domain := range domains {
			if domain.Active {
				out = append(out, domain.Hostname)
			}
		}
	}
	return out, nil
}

package actions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (d *dmsBackend) backupPaths(ctx context.Context, tenant string, asset backupAsset) ([]string, error) {
	var paths []string
	err := d.withDomain(ctx, asset.Name, func(f dmsFiles, state *dmsDomain) error {
		if asset.ID < 1 || state.Marker != inventoryDomainMarker(tenant, asset.ID) {
			return ErrScope
		}
		if err := trustedBackupDir(filepath.Dir(d.data)); err != nil {
			return err
		}
		info, err := os.Lstat(d.data)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("invalid DMS mail data mount")
		}
		info, err = os.Lstat(filepath.Join(d.data, asset.Name))
		if errors.Is(err, os.ErrNotExist) && (asset.AllowEmpty || len(state.Boxes) == 0) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return fmt.Errorf("invalid or missing DMS domain mail directory")
		}
		for address, box := range state.Boxes {
			if err := f.requireLine(dmsAccounts, address, dmsAccountLine(address, box, state.Active)); err != nil {
				return err
			}
			local, _, _ := strings.Cut(address, "@")
			path := filepath.Join(asset.Name, local)
			info, err := os.Lstat(filepath.Join(d.data, path))
			if errors.Is(err, os.ErrNotExist) && (!box.Active || asset.AllowEmpty) {
				continue
			}
			if err != nil || !info.IsDir() {
				return fmt.Errorf("invalid or missing DMS mailbox directory for %s", address)
			}
			paths = append(paths, path)
		}
		sort.Strings(paths)
		return nil
	})
	return paths, err
}

func (d *dmsBackend) verifyImport(ctx context.Context, asset backupAsset, locals []string) error {
	tenant, _ := ctx.Value(dmsTenantKey{}).(string)
	return d.withDomain(ctx, asset.Name, func(f dmsFiles, state *dmsDomain) error {
		if asset.ID < 1 || state.Marker != inventoryDomainMarker(tenant, asset.ID) || !state.Active {
			return ErrScope
		}
		if err := d.verifyMounts(ctx); err != nil {
			return err
		}
		for _, local := range locals {
			address := local + "@" + asset.Name
			box, exists := state.Boxes[address]
			if !exists || !box.Active {
				return fmt.Errorf("%w: import requires an active managed DMS mailbox", ErrScope)
			}
			if err := f.requireLine(dmsAccounts, address, dmsAccountLine(address, box, state.Active)); err != nil {
				return err
			}
		}
		return nil
	})
}

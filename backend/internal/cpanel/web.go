package cpanel

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

var ErrWebFiles = errors.New("could not prepare cPanel website files")

func validTenantID(value string) bool {
	return len(value) == 17 && value[0] == 't' && strings.Trim(value[1:], "0123456789abcdef") == ""
}

// PrepareWeb writes a link-free delivery for the read-only agent mount.
func PrepareWeb(ctx context.Context, tenant, id, account string, websites map[int64]string, diskBytes int64, restore ...Plan) error {
	if !validTenantID(tenant) || !ValidID(id) || !accountName.MatchString(account) || len(websites) == 0 || len(websites) > 256 || diskBytes <= 0 {
		return ErrWebFiles
	}
	dir, limits, err := Config()
	if err != nil {
		return err
	}
	staging, err := privateStage(dir)
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrWebFiles
	}
	defer root.Close()
	archive, err := root.Open(filepath.Join(id, "archive"))
	if err != nil {
		return ErrWebFiles
	}
	defer archive.Close()
	for _, folder := range []string{"deliveries", "deliveries/" + tenant} {
		if err := root.Mkdir(folder, 0700); err != nil && !os.IsExist(err) {
			return ErrWebFiles
		}
		info, err := root.Lstat(folder)
		if err != nil || !info.IsDir() || !ownedSpool(info) || info.Mode().Perm() != 0700 {
			return ErrWebFiles
		}
	}
	destination := "deliveries/" + tenant + "/" + id
	if ready, err := root.Lstat(destination); err == nil && ready.IsDir() && ownedSpool(ready) && ready.Mode().Perm() == 0700 {
		return nil
	}
	files, err := root.OpenRoot(filepath.Base(staging))
	if err != nil {
		return ErrWebFiles
	}
	defer files.Close()
	targets := make(map[string][]string)
	for site, source := range websites {
		name := strconv.FormatInt(site, 10)
		if site <= 0 || docroot("", source) != source || blockedWebRoot(source) {
			return ErrWebFiles
		}
		if err := files.Mkdir(name, 0700); err != nil {
			return ErrWebFiles
		}
		targets["homedir/"+source] = append(targets["homedir/"+source], name)
	}
	var wrapper string
	var plan Plan
	if len(restore) > 0 {
		plan = restore[0]
	}
	var databaseInventory []string
	if plan.RestoreMySQL {
		databaseInventory = append([]string{}, plan.Databases...)
	}
	mailboxes, mailDomains := make(map[string]bool), make(map[string]bool)
	if plan.RestoreMail {
		if err := files.Mkdir("mail", 0700); err != nil {
			return ErrWebFiles
		}
		for _, box := range plan.Mailboxes {
			if box.Maildir {
				local, domain, _ := strings.Cut(box.Address, "@")
				if address(local, domain) != box.Address {
					return ErrWebFiles
				}
				mailboxes[box.Address] = true
				if err := files.MkdirAll(filepath.Join("mail/messages", domain, local), 0700); err != nil {
					return ErrWebFiles
				}
			}
		}
		for _, domain := range plan.MailDomains() {
			mailDomains[domain] = true
		}
	}
	dumps := make(map[string]string)
	for _, database := range databaseInventory {
		if !sqlName.MatchString(database) {
			return ErrWebFiles
		}
		name := "mysql/" + database + ".sql"
		dumps[name] = name
	}
	if databaseInventory != nil {
		if err := files.Mkdir("mysql", 0700); err != nil {
			return ErrWebFiles
		}
		dumps["mysql.sql"] = "mysql/accounts"
	}
	tlsFiles := make(map[string]string)
	for _, candidate := range plan.TLSCandidates() {
		for source, target := range candidate.Files {
			tlsFiles[source] = target
		}
	}
	stagedDumps := make(map[string]bool)
	found := make(map[string]bool)
	var cron []byte
	var copiedEntries int
	err = readArchive(ctx, archive, limits, func(name string, h *tar.Header, data io.Reader) error {
		if name == "." {
			return nil
		}
		first, tail, _ := strings.Cut(name, "/")
		if wrapper == "" {
			wrapper = first
			if rootMember(first) {
				wrapper = "."
			}
		}
		if wrapper != "." {
			name = tail
		}
		if target, ok := tlsFiles[name]; ok {
			if h.Typeflag != tar.TypeReg || h.Size <= 0 || h.Size > 1<<20 || h.Size > diskBytes {
				return ErrWebFiles
			}
			diskBytes -= h.Size
			return writeWebsiteFile(files, []string{target}, data, h.Size)
		}
		if target, ok := mailDelivery(name, mailboxes, mailDomains); ok {
			if h.Typeflag != tar.TypeReg || h.Size > diskBytes ||
				(strings.HasPrefix(target, "mail/shadow/") && h.Size > 4<<20) {
				return ErrWebFiles
			}
			diskBytes -= h.Size
			return writeWebsiteFile(files, []string{target}, data, h.Size)
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir {
			return nil
		}
		if target, ok := dumps[name]; ok {
			if h.Typeflag != tar.TypeReg || stagedDumps[name] || h.Size > diskBytes ||
				(name == "mysql.sql" && h.Size > 4<<20) {
				return ErrWebFiles
			}
			stagedDumps[name] = true
			diskBytes -= h.Size
			return writeWebsiteFile(files, []string{target}, data, h.Size)
		}
		if name == "cron/"+account {
			// A cron filename is never used as a filesystem destination.
			if h.Typeflag != tar.TypeReg || h.Size > 1<<20 || cron != nil {
				return ErrWebFiles
			}
			var err error
			cron, err = io.ReadAll(data)
			return err
		}
		if !strings.HasPrefix(name, "homedir/") {
			return nil
		}
		var paths []string
		for parent := name; parent != "." && parent != "homedir"; parent = path.Dir(parent) {
			for _, site := range targets[parent] {
				found[site] = true
				relative := strings.TrimPrefix(strings.TrimPrefix(name, parent), "/")
				if relative == "" && h.Typeflag != tar.TypeDir {
					return ErrWebFiles
				}
				if relative != "" {
					paths = append(paths, site+"/"+relative)
				}
			}
		}
		if len(paths) == 0 {
			return nil
		}
		copiedEntries += len(paths)
		if copiedEntries > limits.Entries {
			return ErrLimit
		}
		if h.Typeflag == tar.TypeDir {
			for _, name := range paths {
				if files.MkdirAll(name, 0700) != nil {
					return ErrWebFiles
				}
			}
			return nil
		}
		if h.Size > diskBytes/int64(len(paths)) {
			return ErrLimit
		}
		diskBytes -= h.Size * int64(len(paths))
		return writeWebsiteFile(files, paths, data, h.Size)
	})
	if err != nil {
		return err
	}
	for _, database := range databaseInventory {
		if !stagedDumps["mysql/"+database+".sql"] {
			return ErrWebFiles
		}
	}
	if len(found) != len(websites) {
		return ErrWebFiles
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if cron != nil {
		name := filepath.Join(id, "crontab")
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		switch {
		case os.IsExist(err):
			info, err := root.Lstat(name)
			if err != nil || !info.Mode().IsRegular() || !ownedSpool(info) || info.Mode().Perm() != 0600 {
				return ErrWebFiles
			}
		case err != nil:
			return ErrWebFiles
		default:
			_, writeErr := file.Write(cron)
			if errors.Join(writeErr, file.Sync(), file.Close()) != nil {
				_ = root.Remove(name)
				return ErrWebFiles
			}
		}
	}
	if err := root.Rename(filepath.Base(staging), destination); err != nil {
		// Another retry may have prepared the same immutable delivery.
		info, statErr := root.Lstat(destination)
		if statErr != nil || !info.IsDir() || !ownedSpool(info) || info.Mode().Perm() != 0700 {
			return ErrWebFiles
		}
	}
	return nil
}

func blockedWebRoot(root string) bool {
	first, _, _ := strings.Cut(root, "/")
	return first == "mail" || first == "etc" || first == "ssl" || strings.HasPrefix(first, ".")
}

func writeWebsiteFile(root *os.Root, paths []string, data io.Reader, size int64) error {
	outputs := make([]io.Writer, 0, len(paths))
	for _, name := range paths {
		if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
			return ErrWebFiles
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return ErrWebFiles
		}
		defer file.Close()
		outputs = append(outputs, file)
	}
	if _, err := io.CopyN(io.MultiWriter(outputs...), data, size); err != nil {
		return ErrWebFiles
	}
	return nil
}

// RemoveTenantImport removes only the stored archive and delivery for a
// validated import belonging to the caller's tenant.
func RemoveTenantImport(tenant, id string) error {
	if !validTenantID(tenant) || !ValidID(id) {
		return ErrStage
	}
	dir, _, err := Config()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return nil
	}
	if err := validateSpool(dir); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrStage
	}
	defer root.Close()
	for _, folder := range []string{"deliveries", filepath.Join("deliveries", tenant)} {
		info, err := root.Lstat(folder)
		if os.IsNotExist(err) {
			return RemoveStage(dir, id)
		}
		if err != nil || !info.IsDir() || !ownedSpool(info) || info.Mode().Perm() != 0700 {
			return ErrStage
		}
	}
	if err := root.RemoveAll(filepath.Join("deliveries", tenant, id)); err != nil {
		return err
	}
	return RemoveStage(dir, id)
}

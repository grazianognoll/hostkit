package actions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/emanuele/hostkit/agent/internal/mailcow"
)

const ActionCPanelImportMailbox = "cpanel_import_mailbox"

var errCPanelMail = errors.New("cPanel mail restore failed; review mailbox provisioning and staging")

var (
	cpanelSHA512 = regexp.MustCompile(`^\$6\$(rounds=[0-9]{1,5}\$)?[./a-zA-Z0-9]{1,16}\$[./a-zA-Z0-9]{86}$`)
	cpanelMD5    = regexp.MustCompile(`^\$1\$[./a-zA-Z0-9]{1,8}\$[./a-zA-Z0-9]{22}$`)
	cpanelBcrypt = regexp.MustCompile(`^\$2[aby]\$(0[4-9]|1[0-4])\$[./a-zA-Z0-9]{53}$`)
)

func dovecotArchivedHash(value string) string {
	switch {
	case cpanelSHA512.MatchString(value):
		return "{SHA512-CRYPT}" + value
	case cpanelMD5.MatchString(value):
		return "{MD5-CRYPT}" + value
	case cpanelBcrypt.MatchString(value):
		return "{BLF-CRYPT}" + value
	default:
		return ""
	}
}

func (e *Executor) importCPanelMailbox(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var in struct {
		cpanelWebInput
		Domain    string `json:"domain"`
		DomainID  int64  `json:"domain_id"`
		LocalPart string `json:"local_part"`
		MailboxID int64  `json:"mailbox_id"`
		Source    string `json:"source"`
		Maildir   bool   `json:"maildir"`
		Hash      string `json:"hash"`
		QuotaMB   int    `json:"quota_mb"`
	}
	if json.Unmarshal(payload, &in) != nil || in.Tenant != tenant || !cpanelTenant.MatchString(tenant) ||
		!cpanelImportID.MatchString(in.ID) || in.DomainID < 1 || in.MailboxID < 1 || in.QuotaMB < 1 ||
		in.QuotaMB > 2147483647 || validateMailboxAddress(in.Source) != nil {
		return "", ErrScope
	}
	if _, err := in.uid(); err != nil {
		return "", ErrScope
	}
	sourceLocal, sourceHost, _ := strings.Cut(in.Source, "@")
	address := in.LocalPart + "@" + in.Domain
	expectedLocal := tenant + "_" + strings.TrimSuffix(sourceLocal[:min(len(sourceLocal), 46)], ".")
	if sourceHost != in.Domain || in.LocalPart != expectedLocal || validateMailboxAddress(address) != nil {
		return "", ErrScope
	}
	if _, err := e.ownedMailDomain(ctx, tenant, in.Domain, in.DomainID, false); err != nil {
		return "", errCPanelMail
	}

	tree, uid, err := openCPanelDelivery(tenant, in.ID, "mail", in.UID)
	if err != nil {
		return "", errCPanelMail
	}
	defer tree.Close()
	var stage string
	var root *os.Root
	if in.Maildir {
		stage, root, err = e.stageCPanelMaildir(ctx, tree, uid, in.Domain, sourceLocal, in.LocalPart)
		if err != nil {
			return "", errCPanelMail
		}
		defer os.RemoveAll(stage)
		defer root.Close()
	}

	stateKey := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", in.ID, in.MailboxID, address)))
	marker := fmt.Sprintf(".hostkit/cpanel-mailbox-%x", stateKey)
	status, err := e.cpanelRestoreMarker(marker)
	if err != nil {
		return "", errCPanelMail
	}
	switch status {
	case "complete", "reset required":
	case "":
		reader, ok := e.mailcow.(mailInventoryReader)
		if !ok {
			return "", errCPanelMail
		}
		current, err := reader.MailboxState(ctx, address)
		if err != nil || current.Exists {
			return "", errCPanelMail
		}
		hash := dovecotArchivedHash(in.Hash)
		req := mailcow.AddMailboxRequest{LocalPart: in.LocalPart, Domain: in.Domain, Quota: in.QuotaMB, Active: 1}
		status = "complete"
		if hash == "" {
			req.Password = rand.Text() + "a1!"
			status = "reset required"
		}
		if err := atomicWrite(e.files, marker, []byte("started"), 0600); err != nil {
			return "", errCPanelMail
		}
		if dms, ok := e.mailcow.(*dmsBackend); ok && hash != "" {
			err = dms.addMailbox(ctx, req, in.Domain, hash)
		} else {
			if hash != "" {
				req.Password = hash
			}
			err = e.mailcow.AddMailbox(ctx, req)
		}
		if err != nil || atomicWrite(e.files, marker, []byte(status), 0600) != nil {
			return "", errCPanelMail
		}
	default:
		return "", errCPanelMail
	}

	if in.Maildir {
		if err := e.cpanelDovecotReady(ctx, address); err != nil {
			return "", errCPanelMail
		}
		data, err := e.importBackupMail(ctx, tenant, stage, root, e.files, backupInput{
			Target: "cpanel", Snapshot: in.ID, Asset: backupAsset{Kind: "mail", Name: in.Domain, ID: in.DomainID},
			Mailboxes: []string{in.LocalPart}, MailboxIDs: map[string]int64{in.LocalPart: in.MailboxID},
		})
		var result mailImportResult
		if err != nil || json.Unmarshal([]byte(data), &result) != nil || result.Error != "" || len(result.Mailboxes) != 1 {
			return "", errCPanelMail
		}
	}
	return status, nil
}

func (e *Executor) cpanelDovecotReady(ctx context.Context, address string) error {
	if dms, ok := e.mailcow.(*dmsBackend); ok {
		_, err := dms.exec(ctx, "doveadm", "user", address)
		return err
	}
	container := os.Getenv("BACKUP_MAIL_DOVECOT_CONTAINER")
	if !backupSegment.MatchString(container) {
		return errCPanelMail
	}
	_, err := e.host.run(ctx, "", nil, nil, "docker", "exec", "--", container, "doveadm", "user", address)
	return err
}

// stageCPanelMaildir publishes only message files to the same private mount
// used by regular backup imports. Indexes, filters and control files stay out.
func (e *Executor) stageCPanelMaildir(ctx context.Context, tree *os.Root, uid uint32, domain, sourceLocal, local string) (string, *os.Root, error) {
	sourcePath := filepath.Join(domain, sourceLocal)
	for _, path := range []string{"messages", "messages/" + domain, "messages/" + sourcePath} {
		info, err := tree.Lstat(path)
		if err != nil || !info.IsDir() || !cpanelOwner(info, uid, 0700) {
			return "", nil, errCPanelMail
		}
	}
	source, err := tree.OpenRoot("messages/" + sourcePath)
	if err != nil {
		return "", nil, errCPanelMail
	}
	defer source.Close()
	parent := os.Getenv("BACKUP_MAIL_IMPORT_ROOT")
	subdir := os.Getenv("BACKUP_MAILDIR_SUB")
	if _, ok := e.mailcow.(*dmsBackend); ok {
		subdir = ""
	}
	if trustedBackupDir(parent) != nil || subdir != "" && !backupSegment.MatchString(subdir) {
		return "", nil, errCPanelMail
	}
	stage, err := os.MkdirTemp(parent, ".cpanel-mail-")
	if err != nil {
		return "", nil, errCPanelMail
	}
	root, err := os.OpenRoot(stage)
	if err != nil {
		os.RemoveAll(stage)
		return "", nil, errCPanelMail
	}
	base := filepath.Join("data", domain, local, subdir)
	maildir := func(path string) error {
		for _, sub := range []string{"cur", "new", "tmp"} {
			if err := root.MkdirAll(filepath.Join(path, sub), 0700); err != nil {
				return err
			}
		}
		return nil
	}
	copyMessages := func() error {
		if err := maildir(base); err != nil {
			return err
		}
		return fs.WalkDir(source.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			mode := os.FileMode(0600)
			if entry.IsDir() {
				mode = 0700
			}
			info, err := entry.Info()
			if err != nil || !cpanelOwner(info, uid, mode) {
				return errCPanelMail
			}
			if entry.IsDir() {
				return nil
			}
			parts := strings.Split(name, "/")
			if !info.Mode().IsRegular() || (len(parts) != 2 && len(parts) != 3) ||
				(len(parts) == 3 && !strings.HasPrefix(parts[0], ".")) ||
				(parts[len(parts)-2] != "cur" && parts[len(parts)-2] != "new") {
				return errCPanelMail
			}
			if len(parts) == 3 {
				if err := maildir(filepath.Join(base, parts[0])); err != nil {
					return err
				}
			}
			return copyCPanelFile(ctx, source, root, name, filepath.Join(base, name), info.Size())
		})
	}
	err = copyMessages()
	if err == nil {
		err = fs.WalkDir(root.FS(), "data", func(name string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			return e.host.chown(root, name, 5000, 5000)
		})
	}
	if err != nil {
		root.Close()
		os.RemoveAll(stage)
		return "", nil, errCPanelMail
	}
	return stage, root, nil
}

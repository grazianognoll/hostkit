package actions

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const ActionSiteFiles = "site_files"

const fileBytes = 2 << 20

type siteFileRequest struct {
	SiteID      int64  `json:"site_id"`
	UID         int64  `json:"unix_uid"`
	Operation   string `json:"operation"`
	Path        string `json:"path"`
	Destination string `json:"destination"`
	Data        string `json:"data"`
	Confirm     bool   `json:"confirm"`
	Mode        string `json:"mode"`
}

type siteFileRunner interface {
	runSiteFiles(context.Context, *os.File, uint32, siteFileRequest) (string, error)
}

func validFilePath(name string, rootAllowed bool) bool {
	if name == "." {
		return rootAllowed
	}
	if name == "" || len(name) > 4095 || !utf8.ValidString(name) ||
		strings.Contains(name, "\\") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || part == ".hostkit" || strings.HasPrefix(part, ".hostkit-file-") || len(part) > 255 {
			return false
		}
	}
	return true
}

func validFileText(value string) bool {
	return utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) == -1
}

func (in siteFileRequest) validate() error {
	if !validFilePath(in.Path, in.Operation == "list") {
		return fmt.Errorf("invalid file path")
	}
	switch in.Operation {
	case "list", "read", "download", "mkdir":
	case "edit", "create", "upload":
		body, err := base64.StdEncoding.DecodeString(in.Data)
		if err != nil || len(body) > fileBytes || (in.Operation != "upload" && !validFileText(string(body))) {
			return fmt.Errorf("invalid UTF-8 text or size")
		}
	case "chmod":
		switch in.Mode {
		case "0600", "0640", "0644", "0700", "0750", "0755":
		default:
			return fmt.Errorf("unsupported file permissions")
		}
	case "delete":
		if !in.Confirm {
			return fmt.Errorf("deletion requires confirmation")
		}
	case "move", "copy":
		if !validFilePath(in.Destination, false) || in.Path == in.Destination {
			return fmt.Errorf("invalid destination")
		}
	default:
		return fmt.Errorf("unsupported file operation")
	}
	return nil
}

func (e *Executor) siteFiles(ctx context.Context, tenant string, payload json.RawMessage) (string, error) {
	var in siteFileRequest
	if err := json.Unmarshal(payload, &in); err != nil {
		return "", err
	}
	if in.SiteID <= 0 || in.UID < 20000 || in.UID == 65534 || in.UID > 2147483647 {
		return "", fmt.Errorf("invalid site identity")
	}
	if err := in.validate(); err != nil {
		return "", err
	}
	active, err := activeSitePublic(e.files, in.SiteID)
	if err != nil {
		return "", err
	}
	if active != sitePublicPath(in.SiteID) {
		return "", fmt.Errorf("file manager requires release 0")
	}
	before, err := e.files.Lstat(active)
	if err != nil || !before.IsDir() {
		return "", fmt.Errorf("site webroot unavailable")
	}
	base, err := e.files.Open(active)
	if err != nil {
		return "", err
	}
	defer base.Close()
	info, err := base.Stat()
	if err != nil || !os.SameFile(before, info) {
		return "", fmt.Errorf("site webroot changed")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(in.UID) || stat.Gid != uint32(in.UID) {
		return "", fmt.Errorf("%w: site webroot ownership mismatch", ErrScope)
	}
	if err := e.requireAccount(ctx, AccountInput{Tenant: tenant, UID: in.UID}); err != nil {
		return "", err
	}
	switch in.Operation {
	case "create", "edit", "copy", "upload", "mkdir":
		if containerMode() {
			if !e.tenantHasLoopImage(tenant) {
				return "", fmt.Errorf("file writes require an enforced tenant quota")
			}
		} else {
			quota, err := configuredQuota()
			marker, markerErr := e.files.ReadFile(".hostkit/quota-uid")
			if _, ok := quota.(linuxQuota); err != nil || !ok || markerErr != nil || string(marker) != strconv.FormatInt(in.UID, 10) {
				return "", fmt.Errorf("file writes require an enforced tenant quota")
			}
		}
	}
	return e.siteFileHost.runSiteFiles(ctx, base, uint32(in.UID), in)
}

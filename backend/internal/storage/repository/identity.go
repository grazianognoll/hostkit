package repository

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"strconv"
)

func NewTenantIdentity() (systemID string, minUID, maxUID int64, err error) {
	minUID, maxUID = 20000, 59999
	for name, value := range map[string]*int64{"TENANT_UID_MIN": &minUID, "TENANT_UID_MAX": &maxUID} {
		if raw := os.Getenv(name); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 32)
			if err != nil || parsed < 1000 {
				return "", 0, 0, fmt.Errorf("invalid %s", name)
			}
			*value = parsed
		}
	}
	if minUID > maxUID {
		return "", 0, 0, fmt.Errorf("tenant UID range is reversed")
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", 0, 0, err
	}
	return "t" + hex.EncodeToString(random[:]), minUID, maxUID, nil
}

func TenantBasePath(systemID string) string {
	root := os.Getenv("CLIENTS_ROOT")
	if root == "" {
		root = "/srv/clients"
	}
	return path.Join(root, systemID)
}

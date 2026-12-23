package actions

import (
	"bufio"
	"os"
	"strings"
	"sync"
)

var runtimeEnvMu sync.Mutex

var runtimeEnvAllowlist = map[string]bool{
	"HOSTKIT_MAIL_HOST":    true,
	"HOSTKIT_WEBMAIL_HOST": true,
	"HOSTKIT_MAIL_BACKEND": true,
	"BACKUP_S3_ENDPOINT":   true,
	"BACKUP_S3_BUCKET":     true,
	"BACKUP_S3_REGION":     true,
	"BACKUP_S3_ACCESS_KEY": true,
	"BACKUP_S3_SECRET_KEY": true,
	"BACKUP_S3_PREFIX":     true,
}

func ApplyRuntimeEnv() { applyRuntimeEnv() }

func applyRuntimeEnv() {
	path := os.Getenv("HOSTKIT_RUNTIME_ENV")
	if path == "" {
		return
	}
	runtimeEnvMu.Lock()
	defer runtimeEnvMu.Unlock()
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || key == "" || !runtimeEnvAllowlist[key] || os.Getenv(key) != "" {
			continue
		}
		_ = os.Setenv(key, value)
	}
}

func runtimeGetenv(key string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	applyRuntimeEnv()
	return os.Getenv(key)
}

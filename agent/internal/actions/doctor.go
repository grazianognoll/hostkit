package actions

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const ActionDoctor = "host_prerequisites"
const ActionQuotaReadiness = "quota_readiness"

func (e *Executor) prerequisites(ctx context.Context, payload json.RawMessage) (string, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil || fields == nil || len(fields) != 0 {
		return "", fmt.Errorf("expected empty diagnostics object")
	}
	result := map[string]string{
		"mysql_tls":    caStatus("HOSTKIT_MYSQL_ADMIN_CA"),
		"postgres_tls": caStatus("HOSTKIT_CUSTOMER_PG_CA"),
	}
	if result["mysql_tls"] == "ok" {
		if _, err := e.mysqlExecContext(ctx, "SELECT 1;"); err != nil {
			result["mysql_tls"] = "verified_connection_failed"
		}
	}
	if result["postgres_tls"] == "ok" {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		session, err := e.postgres.connect(ctx, "postgres")
		if err != nil {
			result["postgres_tls"] = "verified_connection_failed"
		} else {
			session.close(ctx)
		}
	}
	for name, args := range map[string][]string{
		"docker": {"info", "--format", "{{.ServerVersion}}"},
		"mysql":  {"--version"}, "mysqldump": {"--version"}, "pg_dump": {"--version"},
		"pg_restore": {"--version"}, "psql": {"--version"},
	} {
		result[name] = "ok"
		if _, err := e.host.run(ctx, "", nil, nil, name, args...); err != nil {
			result[name] = "unavailable"
		}
	}
	result["docker_compose"] = "ok"
	if _, err := e.host.run(ctx, "", nil, nil, "docker", "compose", "version"); err != nil {
		result["docker_compose"] = "unavailable"
	}
	result["restic"] = "ok"
	if err := e.checkRestic(ctx); err != nil {
		result["restic"] = err.Error()
	}
	result["host_mode"] = HostMode()
	result["quota"] = e.checkQuotaMount(ctx)
	if containerMode() {
		for name, status := range e.containerReadiness() {
			result[name] = status
		}
	}
	result["backup_targets"] = "not_configured"
	if root := os.Getenv("BACKUP_ROOT"); root != "" {
		result["backup_targets"] = "ok"
		if err := trustedBackupDir(root); err != nil {
			result["backup_targets"] = "invalid local backup root"
		}
	}
	if endpoint := os.Getenv("BACKUP_S3_ENDPOINT"); endpoint != "" {
		if _, err := s3BackupRepository(endpoint, "t0000000000000000"); err != nil {
			result["backup_targets"] = "invalid S3 backup configuration"
		} else if result["backup_targets"] == "not_configured" {
			result["backup_targets"] = "ok"
		}
	}
	encoded, err := json.Marshal(result)
	return string(encoded), err
}

func (e *Executor) checkQuotaMount(ctx context.Context) string {
	if containerMode() {
		if e.loops != nil && e.loops.status == "ok" {
			return "ok"
		}
		return "measurement_only"
	}
	backend, err := configuredQuota()
	if err != nil {
		return err.Error()
	}
	quota, ok := backend.(linuxQuota)
	if !ok {
		if os.Getenv("HOSTKIT_ALLOW_UNQUOTAED") == "1" {
			return "measurement_only"
		}
		return "hard_quota_required"
	}
	root, err := filepath.Abs(e.clientsRoot)
	if err != nil || !quotaPath.MatchString(root) {
		return "invalid clients root"
	}
	output, err := e.host.run(ctx, "", nil, nil, "findmnt", "-nro", "TARGET,FSTYPE,OPTIONS", "--target", root)
	mount := strings.Fields(string(output))
	if err != nil || len(mount) != 3 || mount[0] != quota.mount || mount[1] != quota.filesystem {
		return "clients root is outside the configured quota filesystem"
	}
	options := strings.Split(mount[2], ",")
	if quota.filesystem == "xfs" {
		if !slices.Contains(options, "prjquota") && !slices.Contains(options, "pquota") {
			return "XFS project quota mount option is missing"
		}
		output, err := e.host.run(ctx, "", nil, []string{"LC_ALL=C"}, "xfs_quota", "-x", "-c", "state -p", "--", quota.mount)
		if err != nil || !strings.Contains(string(output), "Enforcement: ON") {
			return "XFS project quota enforcement is unavailable"
		}
	} else {
		if !slices.Contains(options, "usrquota") && !slices.Contains(options, "quota") {
			return "ext4 user quota mount option is missing"
		}
		output, err := e.host.run(ctx, "", nil, []string{"LC_ALL=C"}, "quotaon", "-p", "-u", "--", quota.mount)
		if err != nil || !strings.Contains(string(output), " is on") {
			return "ext4 user quota enforcement is unavailable"
		}
	}
	return "ok"
}

func (e *Executor) containerReadiness() map[string]string {
	result := map[string]string{
		"host_mode": HostMode(), "quota_backend": "measure", "quota": "measurement_only",
		"mount_propagation": "false", "sftp": "unavailable",
	}
	if e.loops != nil {
		result["mount_propagation"] = strconv.FormatBool(e.loops.propagation)
		if e.loops.unavailable > 0 {
			result["volumes_unavailable_at_startup"] = strconv.Itoa(e.loops.unavailable)
		}
		if e.loops.status == "ok" {
			result["quota"], result["quota_backend"] = "ok", "loop"
		} else {
			result["quota_detail"] = e.loops.status
		}
	}
	if root, err := sftpRoot(); err == nil {
		defer root.Close()
		version, err := currentSFTPGeneration(root)
		if err == nil && sftpHealthy(version) {
			result["sftp"] = "ok"
		}
	}
	return result
}

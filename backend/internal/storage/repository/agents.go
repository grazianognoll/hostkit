package repository

import (
	"context"
	"database/sql"
	"time"
)

type SQLAgents struct {
	DB       *sql.DB
	Postgres bool
}

const agentColumns = `id,name,url,token,status,state,region,arch,host_mode,public_ipv4,public_ipv6,ingress_endpoint,backup_target_json,capabilities_json,
	capacity_cpu_millicores,capacity_ram_mb,capacity_disk_mb,capacity_max_tenants,
	reserved_cpu_millicores,reserved_ram_mb,reserved_disk_mb,reserved_tenants,
	agent_build,protocol_version,tls_san,spki_pins_json,signing_key_id,secondary_signing_key_id,secondary_token_enc,
	last_seen_at,created_at,updated_at`

func scanAgent(row interface{ Scan(...any) error }) (Agent, error) {
	var a Agent
	var lastSeen sql.NullTime
	err := row.Scan(&a.ID, &a.Name, &a.URL, &a.Token, &a.Status, &a.State, &a.Region, &a.Arch, &a.HostMode,
		&a.PublicIPv4, &a.PublicIPv6, &a.IngressEndpoint, &a.BackupTargetJSON, &a.CapabilitiesJSON,
		&a.CapacityCPUMillicores, &a.CapacityRAMMB, &a.CapacityDiskMB, &a.CapacityMaxTenants,
		&a.ReservedCPUMillicores, &a.ReservedRAMMB, &a.ReservedDiskMB, &a.ReservedTenants,
		&a.AgentBuild, &a.ProtocolVersion, &a.TLSSAN, &a.SPKIPinsJSON, &a.SigningKeyID, &a.SecondarySigningKeyID, &a.SecondaryTokenEnc,
		&lastSeen, &a.CreatedAt, &a.UpdatedAt)
	if lastSeen.Valid {
		a.LastSeenAt = &lastSeen.Time
	}
	if a.State == "" {
		a.State = "enabled"
	}
	if a.Region == "" {
		a.Region = "default"
	}
	if a.CapabilitiesJSON == "" {
		a.CapabilitiesJSON = "[]"
	}
	if a.SPKIPinsJSON == "" {
		a.SPKIPinsJSON = "[]"
	}
	return a, err
}

func agentStatusForState(state, status string) string {
	switch state {
	case "quarantined":
		return "inactive"
	case "enabled", "draining":
		return "active"
	}
	if status == "" {
		return "active"
	}
	return status
}

func normalizeAgent(a Agent) Agent {
	if a.State == "" {
		if a.Status == "inactive" {
			a.State = "quarantined"
		} else {
			a.State = "enabled"
		}
	}
	a.Status = agentStatusForState(a.State, a.Status)
	if a.Region == "" {
		a.Region = "default"
	}
	if a.CapabilitiesJSON == "" {
		a.CapabilitiesJSON = "[]"
	}
	if a.SPKIPinsJSON == "" {
		a.SPKIPinsJSON = "[]"
	}
	return a
}

func (r SQLAgents) Create(ctx context.Context, a Agent) (Agent, error) {
	a = normalizeAgent(a)
	db := DatabaseConn(ctx, r.DB)
	if r.Postgres {
		return scanAgent(db.QueryRowContext(ctx, `INSERT INTO agents (name,url,token,status,state,region,arch,host_mode,public_ipv4,public_ipv6,ingress_endpoint,backup_target_json,capabilities_json,
			capacity_cpu_millicores,capacity_ram_mb,capacity_disk_mb,capacity_max_tenants,tls_san,spki_pins_json,signing_key_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
			RETURNING `+agentColumns,
			a.Name, a.URL, a.Token, a.Status, a.State, a.Region, a.Arch, a.HostMode, a.PublicIPv4, a.PublicIPv6, a.IngressEndpoint, a.BackupTargetJSON, a.CapabilitiesJSON,
			a.CapacityCPUMillicores, a.CapacityRAMMB, a.CapacityDiskMB, a.CapacityMaxTenants, a.TLSSAN, a.SPKIPinsJSON, a.SigningKeyID))
	}
	res, err := db.ExecContext(ctx, `INSERT INTO agents (name,url,token,status,state,region,arch,host_mode,public_ipv4,public_ipv6,ingress_endpoint,backup_target_json,capabilities_json,
		capacity_cpu_millicores,capacity_ram_mb,capacity_disk_mb,capacity_max_tenants,tls_san,spki_pins_json,signing_key_id,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		a.Name, a.URL, a.Token, a.Status, a.State, a.Region, a.Arch, a.HostMode, a.PublicIPv4, a.PublicIPv6, a.IngressEndpoint, a.BackupTargetJSON, a.CapabilitiesJSON,
		a.CapacityCPUMillicores, a.CapacityRAMMB, a.CapacityDiskMB, a.CapacityMaxTenants, a.TLSSAN, a.SPKIPinsJSON, a.SigningKeyID)
	if err != nil {
		return Agent{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Agent{}, err
	}
	return r.ByID(ctx, id)
}

func (r SQLAgents) Update(ctx context.Context, a Agent) (Agent, error) {
	a = normalizeAgent(a)
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE agents SET name=$1,url=$2,token=$3,status=$4,state=$5,region=$6,arch=$7,host_mode=$8,
		public_ipv4=$9,public_ipv6=$10,ingress_endpoint=$11,backup_target_json=$12,capabilities_json=$13,capacity_cpu_millicores=$14,capacity_ram_mb=$15,capacity_disk_mb=$16,capacity_max_tenants=$17,
		tls_san=$18,spki_pins_json=$19,signing_key_id=$20,secondary_signing_key_id=$21,secondary_token_enc=$22,updated_at=CURRENT_TIMESTAMP WHERE id=$23`,
		a.Name, a.URL, a.Token, a.Status, a.State, a.Region, a.Arch, a.HostMode, a.PublicIPv4, a.PublicIPv6, a.IngressEndpoint, a.BackupTargetJSON, a.CapabilitiesJSON,
		a.CapacityCPUMillicores, a.CapacityRAMMB, a.CapacityDiskMB, a.CapacityMaxTenants, a.TLSSAN, a.SPKIPinsJSON, a.SigningKeyID,
		a.SecondarySigningKeyID, a.SecondaryTokenEnc, a.ID)
	if err != nil {
		return Agent{}, err
	}
	return r.ByID(ctx, a.ID)
}

func (r SQLAgents) ByID(ctx context.Context, id int64) (Agent, error) {
	return scanAgent(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT "+agentColumns+" FROM agents WHERE id=$1", id))
}

func (r SQLAgents) LockByID(ctx context.Context, id int64) (Agent, error) {
	query := "SELECT " + agentColumns + " FROM agents WHERE id=$1"
	if r.Postgres {
		query += " FOR UPDATE"
	}
	return scanAgent(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, query, id))
}

func (r SQLAgents) List(ctx context.Context) ([]Agent, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, "SELECT "+agentColumns+" FROM agents ORDER BY name ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Agent, 0)
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (r SQLAgents) DeleteByID(ctx context.Context, id int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "DELETE FROM agents WHERE id=$1", id)
	return err
}

func (r SQLAgents) TouchLastSeen(ctx context.Context, id int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "UPDATE agents SET last_seen_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP WHERE id=$1", id)
	return err
}

func (r SQLAgents) UpdateHeartbeat(ctx context.Context, id int64, build, protocol, capabilities, hostMode, arch string) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE agents SET last_seen_at=CURRENT_TIMESTAMP, updated_at=CURRENT_TIMESTAMP,
		agent_build=CASE WHEN $2='' THEN agent_build ELSE $2 END,
		protocol_version=CASE WHEN $3='' THEN protocol_version ELSE $3 END,
		capabilities_json=CASE WHEN $4='' THEN capabilities_json ELSE $4 END,
		host_mode=CASE WHEN $5='' THEN host_mode ELSE $5 END,
		arch=CASE WHEN $6='' THEN arch ELSE $6 END
		WHERE id=$1`, id, build, protocol, capabilities, hostMode, arch)
	return err
}

func (r SQLAgents) ReserveCapacity(ctx context.Context, id, cpu, ram, disk, tenants int64) (bool, error) {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE agents SET
		reserved_cpu_millicores=reserved_cpu_millicores+$2,
		reserved_ram_mb=reserved_ram_mb+$3,
		reserved_disk_mb=reserved_disk_mb+$4,
		reserved_tenants=reserved_tenants+$5,
		updated_at=CURRENT_TIMESTAMP
		WHERE id=$1 AND state='enabled'
		AND (capacity_cpu_millicores=0 OR reserved_cpu_millicores+$2<=capacity_cpu_millicores)
		AND (capacity_ram_mb=0 OR reserved_ram_mb+$3<=capacity_ram_mb)
		AND (capacity_disk_mb=0 OR reserved_disk_mb+$4<=capacity_disk_mb)
		AND (capacity_max_tenants=0 OR reserved_tenants+$5<=capacity_max_tenants)`,
		id, cpu, ram, disk, tenants)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (r SQLAgents) ReleaseCapacity(ctx context.Context, id, cpu, ram, disk, tenants int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE agents SET
		reserved_cpu_millicores=CASE WHEN reserved_cpu_millicores>$2 THEN reserved_cpu_millicores-$2 ELSE 0 END,
		reserved_ram_mb=CASE WHEN reserved_ram_mb>$3 THEN reserved_ram_mb-$3 ELSE 0 END,
		reserved_disk_mb=CASE WHEN reserved_disk_mb>$4 THEN reserved_disk_mb-$4 ELSE 0 END,
		reserved_tenants=CASE WHEN reserved_tenants>$5 THEN reserved_tenants-$5 ELSE 0 END,
		updated_at=CURRENT_TIMESTAMP WHERE id=$1`, id, cpu, ram, disk, tenants)
	return err
}

type SQLPlacements struct{ DB *sql.DB }

func scanPlacement(row interface{ Scan(...any) error }) (TenantPlacement, error) {
	var p TenantPlacement
	var web, dbNode, mail sql.NullInt64
	err := row.Scan(&p.TenantID, &web, &dbNode, &mail, &p.Generation, &p.Pinned, &p.State, &p.CreatedAt, &p.UpdatedAt)
	if web.Valid {
		p.WebNodeID = &web.Int64
	}
	if dbNode.Valid {
		p.DBNodeID = &dbNode.Int64
	}
	if mail.Valid {
		p.MailNodeID = &mail.Int64
	}
	return p, err
}

func (r SQLPlacements) Upsert(ctx context.Context, p TenantPlacement) (TenantPlacement, error) {
	if p.Generation < 1 {
		p.Generation = 1
	}
	if p.State == "" {
		p.State = "active"
	}
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO tenant_placements
		(tenant_id,web_node_id,db_node_id,mail_node_id,generation,pinned,state,created_at,updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)
		ON CONFLICT(tenant_id) DO UPDATE SET web_node_id=$2,db_node_id=$3,mail_node_id=$4,generation=$5,pinned=$6,state=$7,updated_at=CURRENT_TIMESTAMP`,
		p.TenantID, p.WebNodeID, p.DBNodeID, p.MailNodeID, p.Generation, p.Pinned, p.State)
	if err != nil {
		return TenantPlacement{}, err
	}
	return r.ByTenantID(ctx, p.TenantID)
}

func (r SQLPlacements) ByTenantID(ctx context.Context, tenantID int64) (TenantPlacement, error) {
	return scanPlacement(DatabaseConn(ctx, r.DB).QueryRowContext(ctx,
		`SELECT tenant_id,web_node_id,db_node_id,mail_node_id,generation,pinned,state,created_at,updated_at FROM tenant_placements WHERE tenant_id=$1`, tenantID))
}

func (r SQLPlacements) DeleteByTenantID(ctx context.Context, tenantID int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "DELETE FROM tenant_placements WHERE tenant_id=$1", tenantID)
	return err
}

func HeartbeatFresh(seen *time.Time, now time.Time, window time.Duration) bool {
	return seen != nil && now.Sub(*seen) <= window
}

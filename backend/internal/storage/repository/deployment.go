package repository

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrDeployInProgress = errors.New("deployment in progress")
	ErrDeployRate       = errors.New("deployment rate limit")
)

type SiteRelease struct {
	GitURL, GitRef, GitCommit, TriggerKind string
	Number                                 int64  `json:"number"`
	Source                                 string `json:"source"`
	ArtifactSHA256                         string `json:"artifact_sha256,omitempty"`
	Status                                 string `json:"status"`
	CreatedAt                              int64  `json:"created_at"`
	ActivatedAt                            *int64 `json:"activated_at"`
	Size                                   int64  `json:"size_bytes"`
	DeploymentID                           *int64 `json:"-"`
	TriggeredBy                            *int64 `json:"triggered_by_api_key_id,omitempty"`
	Pruned                                 bool   `json:"pruned"`
}

type SiteDeployment struct {
	GitURL, GitRef, GitSubdir, BuildOverride string
	JobID                                    int64     `json:"id"`
	SiteID                                   int64     `json:"site_id"`
	Number                                   int64     `json:"release_number"`
	Operation                                string    `json:"operation"`
	Format                                   string    `json:"-"`
	ArtifactRef                              string    `json:"-"`
	CreatedAt                                int64     `json:"created_at"`
	Status                                   JobStatus `json:"status"`
	PhasesJSON                               string    `json:"-"`
	Digest                                   string    `json:"-"`
}

type DeploymentSettings struct {
	Keep       int    `json:"retain_releases"`
	Preset     string `json:"build_preset"`
	WorkingDir string `json:"working_dir"`
	OutputDir  string `json:"output_dir"`
}

type DeploymentRepository interface {
	Credential(context.Context, int64, int64) (DeployCredential, error)
	SetCredential(context.Context, int64, int64, DeployCredential) error
	DeleteCredential(context.Context, int64, int64) error
	Hook(context.Context, int64, int64, string) (DeployHook, error)
	SetHook(context.Context, DeployHook) error
	DeleteHook(context.Context, int64, int64) error
	RecordHookDelivery(context.Context, int64, string, int64, int64) error
	SetGitCommit(context.Context, SiteDeployment, string) error
	Admit(context.Context, int64, int64, int64) error
	Reserve(context.Context, int64, SiteRelease) (int64, error)
	Create(context.Context, SiteDeployment) error
	Get(context.Context, int64, int64, int64) (SiteDeployment, error)
	List(context.Context, int64, int64, int64, int) ([]SiteDeployment, error)
	Releases(context.Context, int64, int64, int64, int) ([]SiteRelease, error)
	RollbackTarget(context.Context, int64, int64, *int64) (int64, error)
	Settings(context.Context, int64) (DeploymentSettings, error)
	ActiveNumber(context.Context, int64) (int64, error)
	PlanRetention(context.Context, int64) (int, error)
	SetSettings(context.Context, int64, DeploymentSettings) error
	SetPhases(context.Context, int64, string) error
	Activate(context.Context, SiteDeployment, int64, int64, []int64, int64) error
}

type SQLDeployments struct{ DB *sql.DB }

func (r SQLDeployments) Admit(ctx context.Context, tenant, site, since int64) error {
	var same, pending, recent int
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT
		COUNT(CASE WHEN d.site_id=$1 AND j.status IN ('pending','running') THEN 1 END),
		COUNT(CASE WHEN j.status IN ('pending','running') THEN 1 END),
		COUNT(CASE WHEN d.created_at >= $2 THEN 1 END)
		FROM site_deployments d JOIN jobs j ON j.id=d.job_id JOIN sites s ON s.id=d.site_id
		WHERE s.tenant_id=$3`, site, since, tenant).Scan(&same, &pending, &recent)
	if err != nil {
		return err
	}
	if same > 0 {
		return ErrDeployInProgress
	}
	if pending >= 2 || recent >= 10 {
		return ErrDeployRate
	}
	return nil
}

func (r SQLDeployments) Reserve(ctx context.Context, site int64, release SiteRelease) (int64, error) {
	db := DatabaseConn(ctx, r.DB)
	if _, err := db.ExecContext(ctx, `INSERT INTO site_releases(site_id,number,source,status,created_at)
		VALUES ($1,0,'manual','active',$2) ON CONFLICT (site_id,number) DO NOTHING`, site, release.CreatedAt); err != nil {
		return 0, err
	}
	if release.Source == "" {
		release.Source = "tarball"
	}
	var number int64
	err := db.QueryRowContext(ctx, `INSERT INTO site_releases(site_id,number,status,artifact_sha256,created_at,triggered_by,source,git_url,git_ref,trigger_kind)
		SELECT $1,MAX(number)+1,'building',$2,$3,$4,$5,$6,$7,$8 FROM site_releases WHERE site_id=$1 RETURNING number`,
		site, release.ArtifactSHA256, release.CreatedAt, release.TriggeredBy, release.Source, release.GitURL, release.GitRef, release.TriggerKind).Scan(&number)
	return number, err
}

func (r SQLDeployments) Create(ctx context.Context, d SiteDeployment) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO site_deployments
		(job_id,site_id,release_number,operation,artifact_format,artifact_ref,created_at,git_subdir,build_override) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		d.JobID, d.SiteID, d.Number, d.Operation, d.Format, d.ArtifactRef, d.CreatedAt, d.GitSubdir, d.BuildOverride)
	return err
}

const deploymentSelect = `SELECT d.job_id,d.site_id,d.release_number,d.operation,d.artifact_format,d.artifact_ref,d.created_at,j.status,r.artifact_sha256,d.phases_json,COALESCE(r.git_url,''),COALESCE(r.git_ref,''),d.git_subdir,d.build_override
	FROM site_deployments d JOIN jobs j ON j.id=d.job_id JOIN sites s ON s.id=d.site_id
	JOIN site_releases r ON r.site_id=d.site_id AND r.number=d.release_number`

func scanDeployment(row interface{ Scan(...any) error }) (SiteDeployment, error) {
	var d SiteDeployment
	err := row.Scan(&d.JobID, &d.SiteID, &d.Number, &d.Operation, &d.Format, &d.ArtifactRef, &d.CreatedAt, &d.Status, &d.Digest, &d.PhasesJSON, &d.GitURL, &d.GitRef, &d.GitSubdir, &d.BuildOverride)
	return d, err
}

func (r SQLDeployments) Get(ctx context.Context, tenant, site, job int64) (SiteDeployment, error) {
	return scanDeployment(DatabaseConn(ctx, r.DB).QueryRowContext(ctx, deploymentSelect+" WHERE s.tenant_id=$1 AND d.site_id=$2 AND d.job_id=$3", tenant, site, job))
}

func (r SQLDeployments) List(ctx context.Context, tenant, site, before int64, limit int) ([]SiteDeployment, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, deploymentSelect+` WHERE s.tenant_id=$1 AND d.site_id=$2
		AND d.job_id<$3 ORDER BY d.job_id DESC LIMIT $4`, tenant, site, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SiteDeployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, d)
	}
	return items, rows.Err()
}

func (r SQLDeployments) Releases(ctx context.Context, tenant, site, before int64, limit int) ([]SiteRelease, error) {
	rows, err := DatabaseConn(ctx, r.DB).QueryContext(ctx, `SELECT r.number,r.source,r.artifact_sha256,COALESCE(r.git_url,''),COALESCE(r.git_ref,''),COALESCE(r.git_commit,''),r.trigger_kind,
		CASE WHEN r.status='building' AND EXISTS (
			SELECT 1 FROM site_deployments d JOIN jobs j ON j.id=d.job_id
			WHERE d.site_id=r.site_id AND d.release_number=r.number AND d.operation='deploy' AND j.status IN ('failed','dead','canceled')
		) THEN 'failed' ELSE r.status END,r.created_at,r.activated_at,r.size_bytes,r.triggered_by,r.pruned,
		(SELECT d.job_id FROM site_deployments d WHERE d.site_id=r.site_id AND d.release_number=r.number AND d.operation='deploy' LIMIT 1)
		FROM site_releases r JOIN sites s ON s.id=r.site_id WHERE s.tenant_id=$1 AND r.site_id=$2 AND r.number<$3
		ORDER BY r.number DESC LIMIT $4`, tenant, site, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []SiteRelease{}
	for rows.Next() {
		var item SiteRelease
		if err := rows.Scan(&item.Number, &item.Source, &item.ArtifactSHA256, &item.GitURL, &item.GitRef, &item.GitCommit, &item.TriggerKind, &item.Status, &item.CreatedAt, &item.ActivatedAt, &item.Size, &item.TriggeredBy, &item.Pruned, &item.DeploymentID); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r SQLDeployments) RollbackTarget(ctx context.Context, tenant, site int64, requested *int64) (int64, error) {
	var number int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT r.number FROM site_releases r JOIN sites s ON s.id=r.site_id
		WHERE s.tenant_id=$1 AND s.id=$2 AND r.status IN ('superseded','rolled_back') AND NOT r.pruned
		AND (CAST($3 AS BIGINT) IS NULL OR r.number=$3) ORDER BY COALESCE(r.activated_at,0) DESC,r.number DESC LIMIT 1`, tenant, site, requested).Scan(&number)
	return number, err
}

func (r SQLDeployments) Settings(ctx context.Context, site int64) (DeploymentSettings, error) {
	var settings DeploymentSettings
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT retain_releases,build_preset,working_dir,output_dir
		FROM site_deployment_settings WHERE site_id=$1`, site).
		Scan(&settings.Keep, &settings.Preset, &settings.WorkingDir, &settings.OutputDir)
	if errors.Is(err, sql.ErrNoRows) {
		return DeploymentSettings{Preset: "none"}, nil
	}
	return settings, err
}

func (r SQLDeployments) SetSettings(ctx context.Context, site int64, settings DeploymentSettings) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO site_deployment_settings(site_id,retain_releases,build_preset,working_dir,output_dir)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (site_id) DO UPDATE SET retain_releases=excluded.retain_releases,
		build_preset=excluded.build_preset,working_dir=excluded.working_dir,output_dir=excluded.output_dir`,
		site, settings.Keep, settings.Preset, settings.WorkingDir, settings.OutputDir)
	return err
}

func (r SQLDeployments) Activate(ctx context.Context, d SiteDeployment, previous, size int64, pruned []int64, now int64) error {
	db := DatabaseConn(ctx, r.DB)
	status := "superseded"
	if d.Operation == "rollback" {
		status = "rolled_back"
	}
	if previous != d.Number {
		result, err := db.ExecContext(ctx, "UPDATE site_releases SET status=$1,activated_at=COALESCE(activated_at,$2) WHERE site_id=$3 AND number=$4 AND status='active'", status, now, d.SiteID, previous)
		if err := jobUpdated(result, err); err != nil {
			return err
		}
	}
	result, err := db.ExecContext(ctx, `UPDATE site_releases SET status='active',activated_at=$1,
		size_bytes=CASE WHEN $2='deploy' THEN $3 ELSE size_bytes END WHERE site_id=$4 AND number=$5 AND NOT pruned`,
		now, d.Operation, size, d.SiteID, d.Number)
	if err := jobUpdated(result, err); err != nil {
		return err
	}
	for _, number := range pruned {
		if _, err := db.ExecContext(ctx, "UPDATE site_releases SET pruned=TRUE WHERE site_id=$1 AND number=$2 AND status<>'active'", d.SiteID, number); err != nil {
			return err
		}
	}
	return nil
}

func (r SQLDeployments) SetPhases(ctx context.Context, jobID int64, phases string) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, "UPDATE site_deployments SET phases_json=$1 WHERE job_id=$2", phases, jobID)
	return err
}

func (r SQLDeployments) ActiveNumber(ctx context.Context, site int64) (int64, error) {
	var number int64
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, "SELECT number FROM site_releases WHERE site_id=$1 AND status='active'", site).Scan(&number)
	return number, err
}

func (r SQLDeployments) PlanRetention(ctx context.Context, tenantID int64) (int, error) {
	var keep int
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT retain_releases FROM site_deployment_plan_settings
		WHERE plan_id=COALESCE((SELECT plan_id FROM tenant_plans WHERE tenant_id=$1),1)`, tenantID).Scan(&keep)
	if errors.Is(err, sql.ErrNoRows) {
		return 5, nil
	}
	return keep, err
}

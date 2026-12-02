package repository

import "context"

type DeployCredential struct {
	Kind      string `json:"kind"`
	URL       string `json:"url"`
	PublicKey string `json:"public_key,omitempty"`
	Envelope  string `json:"-"`
}

type DeployHook struct {
	SiteID   int64
	TenantID int64
	ActorID  int64
	TokenID  string
	Envelope string
	URL      string
	Branch   string
	Provider string
}

func (r SQLDeployments) Credential(ctx context.Context, tenant, site int64) (DeployCredential, error) {
	var c DeployCredential
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT c.kind,c.git_url,c.public_key,c.envelope FROM deploy_credentials c
		JOIN sites s ON s.id=c.site_id WHERE s.tenant_id=$1 AND s.id=$2`, tenant, site).Scan(&c.Kind, &c.URL, &c.PublicKey, &c.Envelope)
	return c, err
}

func (r SQLDeployments) SetCredential(ctx context.Context, tenant, site int64, c DeployCredential) error {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO deploy_credentials(site_id,kind,git_url,public_key,envelope)
		SELECT id,$3,$4,$5,$6 FROM sites WHERE tenant_id=$1 AND id=$2
		ON CONFLICT(site_id) DO UPDATE SET kind=excluded.kind,git_url=excluded.git_url,public_key=excluded.public_key,envelope=excluded.envelope`,
		tenant, site, c.Kind, c.URL, c.PublicKey, c.Envelope)
	return jobUpdated(result, err)
}

func (r SQLDeployments) DeleteCredential(ctx context.Context, tenant, site int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM deploy_credentials WHERE site_id IN (SELECT id FROM sites WHERE tenant_id=$1 AND id=$2)`, tenant, site)
	return err
}

func (r SQLDeployments) Hook(ctx context.Context, tenant, site int64, token string) (DeployHook, error) {
	var h DeployHook
	err := DatabaseConn(ctx, r.DB).QueryRowContext(ctx, `SELECT h.site_id,s.tenant_id,h.actor_id,h.token_id,h.envelope,h.git_url,h.branch,h.provider
		FROM deploy_hooks h JOIN sites s ON s.id=h.site_id
		WHERE ($3<>'' AND h.token_id=$3) OR ($3='' AND h.site_id=$2 AND s.tenant_id=$1)`, tenant, site, token).
		Scan(&h.SiteID, &h.TenantID, &h.ActorID, &h.TokenID, &h.Envelope, &h.URL, &h.Branch, &h.Provider)
	return h, err
}

func (r SQLDeployments) SetHook(ctx context.Context, h DeployHook) error {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `INSERT INTO deploy_hooks(site_id,token_id,envelope,git_url,branch,provider,actor_id)
		SELECT id,$3,$4,$5,$6,$7,$8 FROM sites WHERE tenant_id=$1 AND id=$2
		ON CONFLICT(site_id) DO UPDATE SET token_id=excluded.token_id,envelope=excluded.envelope,git_url=excluded.git_url,branch=excluded.branch,provider=excluded.provider,actor_id=excluded.actor_id`,
		h.TenantID, h.SiteID, h.TokenID, h.Envelope, h.URL, h.Branch, h.Provider, h.ActorID)
	return jobUpdated(result, err)
}

func (r SQLDeployments) DeleteHook(ctx context.Context, tenant, site int64) error {
	_, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `DELETE FROM deploy_hooks WHERE site_id IN (SELECT id FROM sites WHERE tenant_id=$1 AND id=$2)`, tenant, site)
	return err
}

func (r SQLDeployments) RecordHookDelivery(ctx context.Context, site int64, digest string, now, expires int64) error {
	db := DatabaseConn(ctx, r.DB)
	if _, err := db.ExecContext(ctx, `DELETE FROM deploy_hook_deliveries WHERE site_id=$1 AND expires_at<$2`, site, now); err != nil {
		return err
	}
	result, err := db.ExecContext(ctx, `INSERT INTO deploy_hook_deliveries(site_id,digest,expires_at) VALUES ($1,$2,$3)
		ON CONFLICT DO NOTHING`, site, digest, expires)
	return jobUpdated(result, err)
}

func (r SQLDeployments) SetGitCommit(ctx context.Context, d SiteDeployment, commit string) error {
	result, err := DatabaseConn(ctx, r.DB).ExecContext(ctx, `UPDATE site_releases SET git_commit=$1 WHERE site_id=$2 AND number=$3 AND source='git'`, commit, d.SiteID, d.Number)
	return jobUpdated(result, err)
}

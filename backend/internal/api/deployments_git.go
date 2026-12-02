package api

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/auth"
	"github.com/emanuele/hostkit/backend/internal/deployments"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
	"golang.org/x/crypto/ssh"
)

func (s *Server) handleGitDeployment(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	site, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.ownsDeploymentSite(r.Context(), *p.User.TenantID, site); err != nil {
		writeDeploymentError(w, err)
		return
	}
	var input struct {
		Source      deployments.GitSource `json:"source"`
		BuildPreset string                `json:"build_preset"`
	}
	if decodeJSON(r, s.cfg.MaxBodyBytes, &input) != nil || !input.Source.Normalize() ||
		(input.BuildPreset != "" && input.BuildPreset != "none" && input.BuildPreset != "npm" && input.BuildPreset != "composer") {
		writeJSON(w, 400, map[string]string{"code": "validation_failed"})
		return
	}
	d := repository.SiteDeployment{SiteID: site, Operation: "deploy", Format: "git", GitURL: input.Source.URL,
		GitRef: input.Source.Ref, GitSubdir: input.Source.Subdir, BuildOverride: input.BuildPreset}
	if err := s.queueDeployment(r.Context(), p.User, deploymentKeyID(p), &d, nil); err != nil {
		writeDeploymentError(w, err)
		return
	}
	writeJSON(w, 202, map[string]any{"id": d.JobID, "job_id": d.JobID, "site_id": site, "release_number": d.Number, "links": deploymentView(d)["links"]})
}

func (s *Server) handleDeployCredential(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tenant := *principalFromContext(ctx).User.TenantID
	site, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.ownsDeploymentSite(ctx, tenant, site); err != nil {
		writeDeploymentError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	repo := s.store.Deployments()
	switch r.Method {
	case GET:
		c, err := repo.Credential(ctx, tenant, site)
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 200, map[string]any{"configured": false})
		} else if err != nil {
			writeDeploymentError(w, err)
		} else {
			writeJSON(w, 200, map[string]any{"configured": true, "kind": c.Kind, "url": c.URL, "public_key": c.PublicKey})
		}
	case DELETE:
		if err := repo.DeleteCredential(ctx, tenant, site); err != nil {
			writeDeploymentError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"configured": false})
	case PUT:
		var input struct {
			Kind       string `json:"kind"`
			URL        string `json:"url"`
			Token      string `json:"token"`
			PrivateKey string `json:"private_key"`
		}
		err := decodeJSON(r, s.cfg.MaxBodyBytes, &input)
		u, ok := deployments.ParseGitURL(input.URL)
		if err != nil || !ok || (input.Kind != "ssh" && input.Kind != "https") || u.Scheme != input.Kind {
			writeJSON(w, 400, map[string]string{"code": "validation_failed"})
			return
		}
		c := repository.DeployCredential{Kind: input.Kind, URL: u.String()}
		secret := input.Token
		if c.Kind == "ssh" {
			if len(input.PrivateKey) > 8192 || input.Token != "" {
				writeJSON(w, 400, map[string]string{"code": "validation_failed"})
				return
			}
			secret, c.PublicKey, err = deploySSHKey(input.PrivateKey)
		} else if input.PrivateKey != "" || len(secret) > 2048 || !gitToken.MatchString(secret) {
			err = errors.New("invalid token")
		}
		if err != nil {
			writeJSON(w, 400, map[string]string{"code": "validation_failed"})
			return
		}
		c.Envelope, err = s.cfg.JobSecrets.Seal([]byte(secret), deployments.CredentialAAD(tenant, site, c.Kind, c.URL))
		if err == nil {
			err = repo.SetCredential(ctx, tenant, site, c)
		}
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		writeJSON(w, 200, c)
	}
}

var gitToken = regexp.MustCompile(`^[!-~]+$`)

func deploySSHKey(input string) (string, string, error) {
	var key any
	if input == "" {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return "", "", err
		}
		key = private
	} else {
		private, err := ssh.ParseRawPrivateKey([]byte(input))
		if err != nil {
			return "", "", err
		}
		switch private := private.(type) {
		case *ed25519.PrivateKey:
			key = *private
		case ed25519.PrivateKey:
			key = private
		default:
			return "", "", errors.New("expected ed25519")
		}
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(key, "hostkit deploy")
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))), nil
}

func hookAAD(h repository.DeployHook) []byte {
	return []byte(fmt.Sprintf("deploy-hook:%d:%d:%d:%s:%s:%s:%s", h.TenantID, h.SiteID, h.ActorID, h.TokenID, h.URL, h.Branch, h.Provider))
}

func (s *Server) handleDeployHookConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := principalFromContext(ctx).User
	tenant := *user.TenantID
	site, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.ownsDeploymentSite(ctx, tenant, site); err != nil {
		writeDeploymentError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	repo := s.store.Deployments()
	view := func(h repository.DeployHook) map[string]any {
		return map[string]any{"enabled": true, "path": "/hooks/deploy/" + h.TokenID, "url": h.URL, "branch": h.Branch, "provider": h.Provider}
	}
	switch r.Method {
	case GET:
		h, err := repo.Hook(ctx, tenant, site, "")
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, 200, map[string]bool{"enabled": false})
		} else if err != nil {
			writeDeploymentError(w, err)
		} else {
			writeJSON(w, 200, view(h))
		}
	case DELETE:
		err := s.store.WithDatabaseTransaction(ctx, tenant, func(ctx context.Context) error {
			return repo.DeleteHook(ctx, tenant, site)
		})
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"enabled": false})
	case PUT:
		var input struct {
			URL      string `json:"url"`
			Branch   string `json:"branch"`
			Provider string `json:"provider"`
		}
		err := decodeJSON(r, s.cfg.MaxBodyBytes, &input)
		u, ok := deployments.ParseGitURL(input.URL)
		if err != nil || !ok || !deployments.ValidGitRef("refs/heads/"+input.Branch) ||
			(input.Provider != "github" && input.Provider != "gitlab") {
			writeJSON(w, 400, map[string]string{"code": "validation_failed"})
			return
		}
		token, err := auth.NewToken(24)
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		secret, err := auth.NewToken(32)
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		h := repository.DeployHook{SiteID: site, TenantID: tenant, ActorID: user.ID, TokenID: token, URL: u.String(), Branch: input.Branch, Provider: input.Provider}
		h.Envelope, err = s.cfg.JobSecrets.Seal([]byte(secret), hookAAD(h))
		if err == nil {
			err = s.store.WithDatabaseTransaction(ctx, tenant, func(ctx context.Context) error {
				return repo.SetHook(ctx, h)
			})
		}
		if err != nil {
			writeDeploymentError(w, err)
			return
		}
		out := view(h)
		out["secret"] = secret
		writeJSON(w, 200, out)
	}
}

var hookID = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
var webhookCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
var incomingDeployHooks = make(chan struct{}, 16)
var incomingDeployHookRate = auth.NewAPIRateLimiter(60, 2)

func (s *Server) handleDeployHook(w http.ResponseWriter, r *http.Request) {
	reject := func() { http.NotFound(w, r) }
	if !incomingDeployHookRate.Allow(s.clientIP(r), time.Now()) {
		reject()
		return
	}
	select {
	case incomingDeployHooks <- struct{}{}:
		defer func() { <-incomingDeployHooks }()
	default:
		reject()
		return
	}
	token := r.PathValue("token")
	if !hookID.MatchString(token) || r.URL.RawQuery != "" {
		reject()
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		reject()
		return
	}
	ctx := r.Context()
	repo := s.store.Deployments()
	h, err := repo.Hook(ctx, 0, 0, token)
	if err != nil {
		reject()
		return
	}
	secret, err := s.cfg.JobSecrets.Open(h.Envelope, hookAAD(h))
	delivery, ok := verifyDeployHook(r, h.Provider, body, secret)
	if err != nil || !ok {
		reject()
		return
	}
	now := time.Now()
	commit, ok := deployHookCommit(body, h, r.Header.Get("webhook-timestamp"), now)
	if !ok {
		reject()
		return
	}
	d := repository.SiteDeployment{SiteID: h.SiteID, Operation: "deploy", Format: "git", GitURL: h.URL, GitRef: commit, CreatedAt: now.Unix()}
	err = s.store.WithDatabaseTransaction(ctx, h.TenantID, func(ctx context.Context) error {
		current, err := repo.Hook(ctx, h.TenantID, h.SiteID, "")
		if err != nil || current.TokenID != h.TokenID {
			return sql.ErrNoRows
		}
		// Digest the payload as well as the ID because provider delivery headers
		// are outside the GitHub signature.
		for _, key := range []string{fmt.Sprintf("id:%x", sha256.Sum256([]byte(delivery))), fmt.Sprintf("body:%x", sha256.Sum256(body))} {
			if err := repo.RecordHookDelivery(ctx, h.SiteID, key, now.Unix(), now.Add(24*time.Hour).Unix()); err != nil {
				return err
			}
		}
		tenant, err := s.store.Tenants().ByID(ctx, h.TenantID)
		if err != nil || tenant.Status != "active" {
			return sql.ErrNoRows
		}
		user, err := s.store.Users().ByID(ctx, current.ActorID)
		if err != nil || user.Status != "active" || user.Role != repository.RoleClient || user.TenantID == nil || *user.TenantID != h.TenantID {
			return sql.ErrNoRows
		}
		return s.queueDeploymentTx(ctx, user, 0, &d, nil, "webhook")
	})
	if err != nil {
		reject()
		return
	}
	w.WriteHeader(202)
}

func verifyDeployHook(r *http.Request, provider string, body, secret []byte) (string, bool) {
	if len(secret) == 0 {
		return "", false
	}
	switch provider {
	case "github":
		id := r.Header.Get("X-GitHub-Delivery")
		signature, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
		raw, err := hex.DecodeString(signature)
		mac := hmac.New(sha256.New, secret)
		mac.Write(body)
		return id, ok && err == nil && hookID.MatchString(id) && r.Header.Get("X-GitHub-Event") == "push" && hmac.Equal(raw, mac.Sum(nil))
	case "gitlab":
		id := r.Header.Get("webhook-id")
		if id == "" {
			id = r.Header.Get("Idempotency-Key")
		}
		if id == "" {
			id = r.Header.Get("X-Gitlab-Event-UUID")
		}
		got := sha256.Sum256([]byte(r.Header.Get("X-Gitlab-Token")))
		want := sha256.Sum256(secret)
		return id, hookID.MatchString(id) && r.Header.Get("X-Gitlab-Event") == "Push Hook" && hmac.Equal(got[:], want[:])
	}
	return "", false
}

func deployHookCommit(body []byte, h repository.DeployHook, deliveryTime string, now time.Time) (string, bool) {
	type pushCommit struct {
		ID        string `json:"id"`
		Timestamp string `json:"timestamp"`
	}
	type pushRepository struct {
		Clone    string          `json:"clone_url"`
		HTTP     string          `json:"git_http_url"`
		SSH      string          `json:"ssh_url"`
		GitSSH   string          `json:"git_ssh_url"`
		PushedAt json.RawMessage `json:"pushed_at"`
	}
	var push struct {
		Ref        string         `json:"ref"`
		After      string         `json:"after"`
		Deleted    bool           `json:"deleted"`
		Head       pushCommit     `json:"head_commit"`
		Commits    []pushCommit   `json:"commits"`
		Repository pushRepository `json:"repository"`
		Project    pushRepository `json:"project"`
	}
	if json.Unmarshal(body, &push) != nil || push.Deleted || push.Ref != "refs/heads/"+h.Branch ||
		!webhookCommit.MatchString(push.After) || strings.Trim(push.After, "0") == "" {
		return "", false
	}
	matched := false
	for _, repo := range []pushRepository{push.Repository, push.Project} {
		for _, candidate := range []string{repo.Clone, repo.HTTP, repo.SSH, repo.GitSSH} {
			if u, ok := deployments.ParseGitURL(candidate); ok && u.String() == h.URL {
				matched = true
			}
		}
	}
	if h.Provider == "gitlab" {
		for _, commit := range push.Commits {
			if commit.ID == push.After {
				push.Head = commit
				break
			}
		}
	}
	var timestamp time.Time
	var err error
	switch {
	case h.Provider == "github" && len(push.Repository.PushedAt) > 0 && string(push.Repository.PushedAt) != "null":
		timestamp, err = parseHookUnixTime(string(push.Repository.PushedAt))
		if err != nil {
			var value string
			if json.Unmarshal(push.Repository.PushedAt, &value) == nil {
				timestamp, err = time.Parse(time.RFC3339Nano, value)
			}
		}
	case h.Provider == "gitlab" && deliveryTime != "":
		timestamp, err = parseHookUnixTime(deliveryTime)
	default:
		if push.Head.ID != push.After {
			return "", false
		}
		timestamp, err = time.Parse(time.RFC3339Nano, push.Head.Timestamp)
		if err != nil && h.Provider == "gitlab" && strings.HasSuffix(push.Head.Timestamp, " UTC") {
			timestamp, err = time.Parse("2006-01-02 15:04:05 UTC", push.Head.Timestamp)
		}
	}
	return push.After, matched && err == nil && !timestamp.Before(now.Add(-15*time.Minute)) && !timestamp.After(now.Add(5*time.Minute))
}

func parseHookUnixTime(value string) (time.Time, error) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	return time.Unix(seconds, 0), err
}

func (s *Server) registerPanelDeployments(mux *routeMux) {
	panel := func(handler http.HandlerFunc) http.Handler {
		return s.withAuth(s.withCSRF(s.requireRoles(handler, repository.RoleClient)))
	}
	for pattern, handler := range map[string]http.HandlerFunc{
		"GET /api/me/sites/{id}/deployments":            s.handleSiteDeployment,
		"POST /api/me/sites/{id}/deployments":           s.handleGitDeployment,
		"GET /api/me/sites/{id}/deployments/{dep}/logs": s.handleSiteDeployment,
		"POST /api/me/sites/{id}/rollback":              s.handleSiteDeployment,
		"GET /api/me/sites/{id}/releases":               s.handleSiteDeployment,
		"GET /api/me/sites/{id}/deploy-credential":      s.handleDeployCredential,
		"PUT /api/me/sites/{id}/deploy-credential":      s.handleDeployCredential,
		"DELETE /api/me/sites/{id}/deploy-credential":   s.handleDeployCredential,
		"GET /api/me/sites/{id}/deploy-webhook":         s.handleDeployHookConfig,
		"PUT /api/me/sites/{id}/deploy-webhook":         s.handleDeployHookConfig,
		"DELETE /api/me/sites/{id}/deploy-webhook":      s.handleDeployHookConfig,
	} {
		mux.Handle(pattern, panel(handler), sessionOnly)
	}
}

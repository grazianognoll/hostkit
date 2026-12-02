package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func v1Tenant(r *http.Request) int64 { return *principalFromContext(r.Context()).User.TenantID }

func (s *Server) v1Index(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"id": "v1", "links": map[string]string{
		"self": v1Base + "/", "openapi": v1Base + "/openapi.json", "errors": v1Base + "/errors", "agent_guide": "/llms.txt",
		"account": v1Base + "/account", "usage": v1Base + "/usage",
	}})
}

func (s *Server) v1AdminAccount(w http.ResponseWriter, r *http.Request) {
	principal := principalFromContext(r.Context())
	key := principal.APIKey
	writeJSON(w, http.StatusOK, map[string]any{"key": map[string]any{
		"prefix": key.Prefix, "scopes": s.usableKeyScopes(r.Context(), principal), "expires_at": key.ExpiresAt,
	}})
}

func (s *Server) v1Account(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), v1Tenant(r)
	principal := principalFromContext(ctx)
	key := principal.APIKey
	scopes := s.usableKeyScopes(ctx, principal)
	keyInfo := map[string]any{"prefix": key.Prefix, "scopes": scopes, "expires_at": key.ExpiresAt}
	if !slices.Contains(scopes, apikeys.Read) {
		writeJSON(w, 200, map[string]any{"key": keyInfo})
		return
	}
	tenant, err := s.store.Tenants().ByID(ctx, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	limits, err := s.loadPlanLimits(ctx, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	plan, err := s.store.Plans().ForTenant(ctx, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	writeJSON(w, 200, map[string]any{"key": keyInfo, "plan": map[string]any{"id": plan.Plan.ID, "name": plan.Plan.Name, "slug": plan.Plan.Slug}, "name": tenant.ClientName, "status": tenant.Status, "system_id": tenant.SystemID,
		"created_at": tenant.CreatedAt, "limits": limits, "links": map[string]string{"self": v1Base + "/account", "usage": v1Base + "/usage"}})
}

type v1Quota struct {
	Limit     int64  `json:"limit"`
	Current   *int64 `json:"current"`
	Remaining *int64 `json:"remaining"`
}

func v1Capacity(limit, used int64) v1Quota {
	remaining := max(0, limit-used)
	return v1Quota{limit, &used, &remaining}
}

func (s *Server) v1Usage(w http.ResponseWriter, r *http.Request) {
	ctx, id := r.Context(), v1Tenant(r)
	limits, err := s.loadPlanLimits(ctx, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	counts, err := s.store.Billing().Counts(ctx, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	domains, err := repository.ActiveTenantDomains(ctx, s.store, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	sites, err := s.store.Sites().ListByTenantID(ctx, id)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	slots := min(min(256, limits.Get("max_sites"))*2, limits.SiteServiceCapacity())
	disk := v1Quota{Limit: limits["max_disk_mb"] * 1024 * 1024}
	containers := v1Quota{Limit: int64(slots)}
	var usage repository.ResourceUsage
	if s.cfg.AgentClient != nil {
		usage, err = s.measureTenantUsage(ctx, id)
	} else {
		usage, err = s.store.ResourceUsages().LatestByTenantID(ctx, id)
	}
	var measuredAt any
	if err == nil {
		disk = v1Capacity(usage.DiskLimitBytes, usage.DiskBytes)
		containers = v1Capacity(int64(slots), int64(usage.ContainerCount))
		measuredAt = usage.MeasuredAt
	}
	writeJSON(w, 200, map[string]any{"limits": limits, "sites": v1Capacity(min(256, limits["max_sites"]), counts.Sites),
		"domains": v1Capacity(limits["max_domains"], int64(len(domains))), "databases": v1Capacity(limits["max_databases"], counts.Databases),
		"mailboxes": v1Capacity(limits["max_mailboxes"], counts.Mailboxes), "disk_bytes": disk, "containers": containers,
		"runtime_services": v1Capacity(int64(slots), int64(repository.SiteServiceCount(sites))), "measured_at": measuredAt,
		"cpu_cores": v1Quota{Limit: limits["total_cpu_cores"]}, "memory_mb": v1Quota{Limit: limits["total_memory_mb"]}})
}

var v1QuotaLimit = regexp.MustCompile(`\(([0-9]+)(?: MiB)?\)`)

func (s *Server) v1QuotaDetails(ctx context.Context, tenantID int64, message string) map[string]any {
	details := map[string]any{"limit": nil, "current": nil}
	if match := v1QuotaLimit.FindStringSubmatch(message); match != nil {
		details["limit"], _ = strconv.ParseInt(match[1], 10, 64)
	}
	counts, err := s.store.Billing().Counts(ctx, tenantID)
	if err != nil {
		return details
	}
	switch {
	case strings.HasPrefix(message, "database limit"):
		details["current"] = counts.Databases
	case strings.HasPrefix(message, "database user limit"):
		if users, err := s.store.ManagedDatabaseUsers().ListByTenantID(ctx, tenantID); err == nil {
			details["current"] = len(users)
		}
	case strings.HasPrefix(message, "database size exceeds"):
		details["current"] = 0
	case message == "mailbox quota unavailable":
		if limits, err := s.loadPlanLimits(ctx, tenantID); err == nil {
			details["limit"] = limits["mailcow_mailbox_quota_mb"]
		}
		details["current"] = 0

	}
	return details
}

func (s *Server) v1Site(w http.ResponseWriter, r *http.Request) {
	data := s.v1CurrentResource(r.Context(), v1Tenant(r), "site", r.PathValue("id"))
	if data == nil {
		w.WriteHeader(404)
		return
	}
	writeJSON(w, 200, data)
}

func (s *Server) v1CurrentResource(ctx context.Context, tenantID int64, object, id string) map[string]any {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil
	}
	var value any
	switch object {
	case "site":
		site, err := s.store.Sites().ByID(ctx, n)
		if err != nil || site.TenantID != tenantID {
			return nil
		}
		value = site
	case "domain":
		domain, err := s.store.Domains().ByID(ctx, n)
		if err != nil || !domain.Active {
			return nil
		}
		site, err := s.store.Sites().ByID(ctx, domain.SiteID)
		if err != nil || site.TenantID != tenantID {
			return nil
		}
		value = domain
	case "database":
		db, err := s.store.ManagedDatabases().ByID(ctx, n)
		if err != nil || db.TenantID != tenantID {
			return nil
		}
		value = db
	case "database_user":
		user, err := s.store.ManagedDatabaseUsers().ByID(ctx, n)
		if err != nil || user.TenantID != tenantID {
			return nil
		}
		value = user
	case "database_grant":
		grant, err := s.store.ManagedDatabaseGrants().ByID(ctx, n)
		if err != nil {
			return nil
		}
		db, err := s.store.ManagedDatabases().ByID(ctx, grant.DatabaseID)
		if err != nil || db.TenantID != tenantID {
			return nil
		}
		value = grant
	case "mail_domain":
		domain, err := s.store.MailcowDomains().ByID(ctx, n)
		if err != nil || domain.TenantID != tenantID {
			return nil
		}
		value = domain
	case "mailbox":
		box, err := s.store.MailcowMailboxes().ByID(ctx, n)
		if err != nil || box.TenantID != tenantID {
			return nil
		}
		value = box
	case "forwarding_rule":
		rule, err := s.forwardingRuleForTenant(ctx, tenantID, n)
		if err != nil {
			return nil
		}
		value = rule
	default:
		return nil
	}
	raw, _ := json.Marshal(value)
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var decoded map[string]any
	if decoder.Decode(&decoded) != nil {
		return nil
	}
	return normalizeV1(decoded, false).(map[string]any)
}

func v1Duration(raw string) (time.Duration, error) {
	if raw == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 || d > time.Minute {
		return 0, errors.New("duration outside allowed range")
	}
	return d, nil
}

func v1JobState(id int64, status repository.JobStatus) map[string]any {
	key := strconv.FormatInt(id, 10)
	path := v1Base + "/jobs/" + key
	if status == repository.JobDead {
		status = repository.JobFailed
	}
	summaries := map[repository.JobStatus]string{
		repository.JobPending: "The operation is queued.", repository.JobRunning: "The operation is running.",
		repository.JobSucceeded: "The operation completed.", repository.JobFailed: "The operation failed.", repository.JobCanceled: "The operation was canceled.",
	}
	job := map[string]any{"id": key, "object": "job", "status": string(status), "summary": summaries[status],
		"done":  status == repository.JobSucceeded || status == repository.JobFailed || status == repository.JobCanceled,
		"links": map[string]any{"self": path, "wait": path + "/wait"}}
	if status == repository.JobFailed {
		failure := v1Errors["job_failed"]
		job["failure"] = map[string]any{"code": "job_failed", "message": failure.Message, "hint": failure.Hint}
	}
	return job
}

func v1JobView(job repository.Job) map[string]any {
	view := v1JobState(job.ID, job.Status)
	view["created_at"], view["updated_at"] = job.CreatedAt, job.UpdatedAt
	view["started_at"], view["finished_at"] = job.StartedAt, job.FinishedAt
	if job.Type == repository.BackupRunJob || job.Type == repository.BackupRestoreJob {
		if result := v1BackupResult(job.Error); len(result) != 0 {
			view["result"] = result
		}
	}
	return view
}

func (s *Server) v1ReadJob(ctx context.Context, tenantID, id int64) map[string]any {
	job, err := s.store.Jobs().TenantJob(ctx, tenantID, id)
	if err != nil {
		return nil
	}
	return v1JobView(job)
}

func (s *Server) v1PollJob(ctx context.Context, tenantID, id int64, wait time.Duration) map[string]any {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var last map[string]any
	for {
		current := s.v1ReadJob(ctx, tenantID, id)
		if current != nil {
			last = current
		}
		if current == nil || current["done"] == true {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-ticker.C:
		}
	}
}

func (s *Server) v1InlineWait(ctx context.Context, tenantID, jobID int64, timeout time.Duration, job map[string]any) map[string]any {
	if job != nil && job["done"] == true {
		return job
	}
	release, ok := s.v1AcquireWait(principalFromContext(ctx).APIKey.ID)
	if !ok {
		if job == nil {
			job = v1JobState(jobID, repository.JobPending)
		}
		job["wait_limited"] = true
		return job
	}
	defer release()
	if result := s.v1PollJob(ctx, tenantID, jobID, timeout); result != nil {
		return result
	}
	return job
}

func (s *Server) v1Job(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	tenantID := v1Tenant(r)
	job := s.v1ReadJob(r.Context(), tenantID, id)
	if job == nil {
		w.WriteHeader(404)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/wait") {
		timeout, err := v1Duration(r.URL.Query().Get("timeout"))
		if err != nil {
			writeJSON(w, 400, map[string]string{"code": "invalid_request"})
			return
		}
		if timeout == 0 {
			timeout = 30 * time.Second
		}
		if job["done"] != true {
			release, ok := s.v1AcquireWait(principalFromContext(r.Context()).APIKey.ID)
			if !ok {
				w.Header().Set("Retry-After", "1")
				writeJSON(w, 429, map[string]string{"code": "rate_limited"})
				return
			}
			defer release()
			if result := s.v1PollJob(r.Context(), tenantID, id, timeout); result != nil {
				job = result
			}
		}
	}
	writeJSON(w, 200, job)
}

func (s *Server) v1Jobs(w http.ResponseWriter, r *http.Request) {
	page := r.Context().Value(v1PageKey).(v1Page)
	jobs, err := s.store.Jobs().ListTenantBefore(r.Context(), v1Tenant(r), page.before(), page.limit+1)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	views := make([]map[string]any, 0, len(jobs))
	for _, job := range jobs {
		views = append(views, v1JobView(job))
	}
	writeJSON(w, 200, map[string]any{"items": views})
}

func (s *Server) v1Audit(w http.ResponseWriter, r *http.Request) {
	p := principalFromContext(r.Context())
	page := r.Context().Value(v1PageKey).(v1Page)
	before := page.before()
	entries, err := s.store.AuditLogs().List(r.Context(), repository.AuditFilter{TenantID: p.User.TenantID, ActorID: &p.User.ID, BeforeID: &before, Limit: page.limit + 1})
	if err != nil {
		w.WriteHeader(500)
		return
	}
	writeJSON(w, 200, map[string]any{"items": entries})
}

func (s *Server) v1BackupRun(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.BackupsEnabled {
		writeJSON(w, 403, map[string]string{"code": "feature_not_enabled"})
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	job, err := s.store.Jobs().ByID(r.Context(), id)
	if err != nil || job.TenantID == nil || *job.TenantID != v1Tenant(r) ||
		(job.Type != repository.BackupRunJob && job.Type != repository.BackupRestoreJob) {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, 200, v1JobView(job))
}

func (s *Server) v1BackupRuns(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.BackupsEnabled {
		writeJSON(w, 403, map[string]string{"code": "feature_not_enabled"})
		return
	}
	page := r.Context().Value(v1PageKey).(v1Page)
	runs, err := s.store.Backups().RecentBefore(r.Context(), v1Tenant(r), page.before(), page.limit+1)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	views := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		view := v1JobState(run.ID, run.Status)
		view["type"], view["created_at"], view["started_at"], view["finished_at"] = run.Type, run.CreatedAt, run.StartedAt, run.FinishedAt
		if result := v1BackupResult(run.Detail); len(result) != 0 {
			view["result"] = result
		}
		views = append(views, view)
	}
	writeJSON(w, 200, map[string]any{"runs": views})
}

var v1SnapshotID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var v1RestoreDestination = regexp.MustCompile(`^(restored-[0-9]+|sites/[1-9][0-9]*/public|t[0-9a-f]{16}_[a-z0-9_]+)$`)

// Return recognized backup outcomes while dropping provider messages and errors.
func v1BackupResult(detail *string) map[string]any {
	var result jobs.BackupResult
	if detail == nil || json.Unmarshal([]byte(*detail), &result) != nil {
		return nil
	}
	view := make(map[string]any)
	targets := make([]jobs.BackupTargetResult, 0, len(result.Targets))
	for _, target := range result.Targets {
		if (target.Target == "local" || target.Target == "s3") && v1SnapshotID.MatchString(target.Snapshot) &&
			target.SizeBytes >= 0 && target.RepositoryBytes >= 0 {
			targets = append(targets, target)
		}
	}
	if len(targets) > 0 {
		view["targets"] = targets
	}
	if v1RestoreDestination.MatchString(result.Destination) {
		view["destination"] = result.Destination
	}
	if result.Cutover != nil && (result.Cutover.Engine == "mysql" || result.Cutover.Engine == "postgres") &&
		v1RestoreDestination.MatchString(result.Cutover.Original) && v1RestoreDestination.MatchString(result.Cutover.Staging) {
		view["cutover"] = result.Cutover
	}
	mailboxes := make([]jobs.BackupMailboxResult, 0, len(result.Mailboxes))
	for _, mailbox := range result.Mailboxes {
		local, hostname, _ := strings.Cut(mailbox.Address, "@")
		if _, err := normalizeHostname(hostname); err != nil || !mailLocalPart.MatchString(local) {
			continue
		}
		switch mailbox.Status {
		case "completed", "already completed", "absent from snapshot", "needs operator review", "state unavailable":
			mailboxes = append(mailboxes, mailbox)
		}
	}
	if len(mailboxes) > 0 {
		view["mailboxes"] = mailboxes
	}
	return view
}

func (s *Server) v1AcquireWait(keyID int64) (func(), bool) {
	s.v1WaitMu.Lock()
	defer s.v1WaitMu.Unlock()
	if s.v1WaitCount >= 128 || s.v1Waiters[keyID] >= 4 {
		return nil, false
	}
	if s.v1Waiters == nil {
		s.v1Waiters = make(map[int64]int)
	}
	s.v1WaitCount++
	s.v1Waiters[keyID]++
	return func() {
		s.v1WaitMu.Lock()
		defer s.v1WaitMu.Unlock()
		s.v1WaitCount--
		s.v1Waiters[keyID]--
		if s.v1Waiters[keyID] == 0 {
			delete(s.v1Waiters, keyID)
		}
	}, true
}

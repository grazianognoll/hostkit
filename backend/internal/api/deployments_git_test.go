package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestGitDeploymentCredentialAndWebhook(t *testing.T) {
	for _, pg := range []bool{false, true} {
		name := "sqlite"
		if pg {
			name = "postgres"
		}
		t.Run(name, func(t *testing.T) { testGitDeploymentCredentialAndWebhook(t, pg) })
	}
}

func testGitDeploymentCredentialAndWebhook(t *testing.T, pg bool) {
	f := setupAPIKeyTest(t, pg)
	s := NewServer(f.store, Config{APIKeys: f.cfg, JobSecrets: jobTestKey(t)})
	f.handler = s.Handler()
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Deploy, apikeys.SitesWrite}, 300, nil)
	ctx := t.Context()
	tenant := *f.user.TenantID
	site, err := f.store.Sites().Create(ctx, repository.Site{TenantID: tenant, Name: "git-publish", Runtime: "static"})
	site = v1TestValue(t, site, err)
	base := fmt.Sprintf("/sites/%d", site.ID)
	gitURL := "https://git.example.com/org/repo.git"
	canary := "credential-canary-f35992"
	call := func(method, path, body string, status int) map[string]any {
		t.Helper()
		out := v1TestCall(f, method, base+path, key, body, "")
		if out.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, out.Code, out.Body.String())
		}
		if strings.Contains(out.Body.String(), canary) {
			t.Fatal("credential exposed in response")
		}
		data, _ := v1TestEnvelope(t, out)["data"].(map[string]any)
		return data
	}
	for _, source := range []string{
		`{"type":"url","url":"https://git.example.com/org/repo.git","ref":"main"}`,
		`{"type":"git","url":"https://user:secret@git.example.com/org/repo.git","ref":"main"}`,
		`{"type":"git","url":"https://git.example.com/org/repo.git","ref":"--upload-pack"}`,
		`{"type":"git","url":"https://git.example.com/org/repo.git","ref":"main","subdir":"../other"}`,
		`{"type":"git","url":"https://git.example.com/org/repo.git","ref":"main","tenant_id":2}`,
	} {
		call(POST, "/deployments", `{"source":`+source+`}`, 400)
	}
	call(PUT, "/deploy-credential", fmt.Sprintf(`{"kind":"https","url":%q,"token":%q}`, gitURL, canary), 200)
	record, err := f.store.Deployments().Credential(ctx, tenant, site.ID)
	if err != nil || record.Envelope == "" || strings.Contains(record.Envelope, canary) {
		t.Fatal("credential must be stored in an encrypted envelope")
	}
	if _, err := f.store.Deployments().Credential(ctx, *f.other.TenantID, site.ID); err == nil {
		t.Fatal("foreign tenant read the credential")
	}
	call(GET, "/deploy-credential", "", 200)
	body := fmt.Sprintf(`{"source":{"type":"git","url":%q,"ref":"main","subdir":"site"},"build_preset":"none"}`, gitURL)
	queued := v1TestCall(f, POST, base+"/deployments", key, body, "git-deploy-once")
	replay := v1TestCall(f, POST, base+"/deployments", key, body, "git-deploy-once")
	if queued.Code != 202 || replay.Code != 202 || replay.Header().Get("Idempotent-Replay") != "true" {
		t.Fatalf("failed to queue/replay: %s %s", queued.Body.String(), replay.Body.String())
	}
	d := v1TestEnvelope(t, queued)["data"].(map[string]any)
	id := d["id"].(string)
	jobID, _ := strconv.ParseInt(id, 10, 64)
	job, err := f.store.Jobs().ByID(ctx, jobID)
	if err != nil || strings.Contains(job.Payload, canary) || strings.Contains(job.Payload, record.Envelope) {
		t.Fatal("credential persisted in job")
	}
	commit := strings.Repeat("c", 40)
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input agentclient.ExecuteRequest
		if r.URL.Path != "/v1/deployment/git" || json.NewDecoder(r.Body).Decode(&input) != nil ||
			input.JobID != jobID || !strings.Contains(string(input.Payload), canary) || !strings.Contains(string(input.Payload), `"subdir":"site"`) ||
			!strings.Contains(string(input.Payload), `"preset":"none"`) {
			t.Error("unexpected signed agent request")
		}
		writeJSON(w, 200, agentclient.ExecuteResponse{Status: "ok", Output: fmt.Sprintf(`{"number":1,"previous":0,"size":8,"git_commit":%q}`, commit),
			Phases: []agentclient.DeploymentPhase{{Name: "clone", At: 1}, {Name: canary, At: 2}, {Name: "activate", At: 3}}})
	}))
	worker := jobs.NewWorker(f.store, agentclient.New(agent.URL, "test-agent-token"), slog.Default(), s.cfg.JobSecrets)
	if err := worker.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	log := call(GET, "/deployments/"+id+"/logs", "", 200)
	if log["done"] != true || len(log["entries"].([]any)) != 5 {
		t.Fatalf("unexpected deployment log: %+v", log)
	}
	releaseResponse := v1TestCall(f, GET, base+"/releases", key, "", "")
	if releaseResponse.Code != 200 || strings.Contains(releaseResponse.Body.String(), canary) {
		t.Fatalf("unexpected release response: %d", releaseResponse.Code)
	}
	releases := v1TestEnvelope(t, releaseResponse)["data"].([]any)
	active := releases[0].(map[string]any)
	if active["git_commit"] != commit || active["source"] != "git" || active["trigger_kind"] != "api_key" {
		t.Fatalf("unexpected release metadata: %+v", active)
	}
	call(DELETE, "/deploy-credential", "", 200)
	generated := call(PUT, "/deploy-credential", `{"kind":"ssh","url":"git@git.example.com:org/repo.git"}`, 200)
	if !strings.HasPrefix(fmt.Sprint(generated["public_key"]), "ssh-ed25519 ") {
		t.Fatal("missing generated public key")
	}
	if generated["private_key"] != nil || generated["envelope"] != nil {
		t.Fatal("private SSH key returned")
	}

	config := fmt.Sprintf(`{"url":%q,"branch":"main","provider":"github"}`, gitURL)
	rejected := v1TestCall(f, PUT, base+"/deploy-webhook", key, config, "cannot-replay-secret")
	expectKeyStatus(t, rejected, 400, "invalid_request")
	hook := call(PUT, "/deploy-webhook", config, 200)
	path, secret := hook["path"].(string), hook["secret"].(string)
	if result := call(GET, "/deploy-webhook", "", 200); result["secret"] != nil {
		t.Fatal("read returned webhook secret")
	}
	push := func(branch, repo string, timestamp time.Time) string {
		return fmt.Sprintf(`{"ref":"refs/heads/%s","after":%q,"head_commit":{"id":%q,"timestamp":%q},"repository":{"clone_url":%q}}`,
			branch, commit, commit, timestamp.Format(time.RFC3339), repo)
	}
	fire := func(path, secret, id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(POST, path, strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-GitHub-Delivery", id)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		req.Header.Set("X-Hub-Signature-256", fmt.Sprintf("sha256=%x", mac.Sum(nil)))
		out := httptest.NewRecorder()
		f.handler.ServeHTTP(out, req)
		return out
	}
	now := time.Now()
	valid := push("main", gitURL, now)
	missing := fire("/hooks/deploy/abcdefghijklmnopqrst", secret, "delivery-00000001", valid)
	for _, test := range []struct{ name, path, secret, body string }{
		{"bad secret", path, "wrong", valid},
		{"wrong branch", path, secret, push("dev", gitURL, now)},
		{"wrong repository", path, secret, push("main", "https://git.example.com/org/other.git", now)},
		{"stale timestamp", path, secret, push("main", gitURL, now.Add(-time.Hour))},
		{"future timestamp", path, secret, push("main", gitURL, now.Add(time.Hour))},
		{"oversized request", path, secret, strings.Repeat("x", 257<<10)},
	} {
		t.Run(test.name, func(t *testing.T) {
			out := fire(test.path, test.secret, "delivery-00000001", test.body)
			if out.Code != 404 || out.Body.String() != missing.Body.String() {
				t.Fatal("webhook leaked request outcome")
			}
		})
	}
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for range 2 {
		wg.Go(func() { statuses <- fire(path, secret, "delivery-00000001", valid).Code })
	}
	wg.Wait()
	close(statuses)
	accepted := 0
	for status := range statuses {
		if status == 202 {
			accepted++
		} else if status != 404 {
			t.Fatalf("webhook status %d", status)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d duplicate deliveries", accepted)
	}
	items, err := f.store.Deployments().List(ctx, tenant, site.ID, jobID+100, 20)
	items = v1TestValue(t, items, err)
	if len(items) != 2 || items[0].GitRef != commit {
		t.Fatal("webhook did not queue the immutable pushed commit")
	}
	hookJob, err := f.store.Jobs().ByID(ctx, items[0].JobID)
	hookJob = v1TestValue(t, hookJob, err)
	if err := f.store.Jobs().ChangeJob(ctx, hookJob, repository.JobCanceled, "{}"); err != nil {
		t.Fatal(err)
	}
	if out := fire(path, secret, "delivery-00000002", valid); out.Code != 404 {
		t.Fatal("signed payload replay with changed delivery ID")
	}
	rotated := call(PUT, "/deploy-webhook", config, 200)
	if rotated["path"] == path || rotated["secret"] == secret || fire(path, secret, "delivery-00000003", valid).Code != 404 {
		t.Fatal("rotation did not revoke previous credentials")
	}
	call(DELETE, "/deploy-webhook", "", 200)
	if out := fire(rotated["path"].(string), rotated["secret"].(string), "delivery-00000004", valid); out.Code != 404 {
		t.Fatal("disabled webhook accepted a delivery")
	}
}

func TestGitLabPushTokenAndTimestamps(t *testing.T) {
	now := time.Now().UTC()
	ref := strings.Repeat("a", 40)
	url := "https://gitlab.com/group/project.git"
	h := repository.DeployHook{Provider: "gitlab", URL: url, Branch: "main"}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05 UTC"} {
		body := []byte(fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"commits":[{"id":%q,"timestamp":%q}],"repository":{"git_http_url":%q}}`, ref, ref, now.Format(layout), url))
		if got, ok := deployHookCommit(body, h, "", now); !ok || got != ref {
			t.Fatalf("valid GitLab push rejected for %s", layout)
		}
		r := httptest.NewRequest(POST, "/hooks/deploy/abcdefghijklmnop", nil)
		r.Header.Set("X-Gitlab-Event", "Push Hook")
		r.Header.Set("X-Gitlab-Event-UUID", "delivery-00000001")
		r.Header.Set("X-Gitlab-Token", "right")
		if _, ok := verifyDeployHook(r, "gitlab", body, []byte("right")); !ok {
			t.Fatal("valid GitLab token rejected")
		}
		if _, ok := verifyDeployHook(r, "gitlab", body, []byte("wrong")); ok {
			t.Fatal("incorrect GitLab token accepted")
		}
	}
}

func TestDeployHookPrefersProviderPushTime(t *testing.T) {
	now := time.Now().UTC()
	sha := strings.Repeat("b", 40)
	gitURL := "https://git.example.com/org/repo.git"
	for _, tc := range []struct {
		provider, timestamp, pushedAt string
	}{
		{"github", "", strconv.FormatInt(now.Unix(), 10)},
		{"github", "", fmt.Sprintf("%q", now.Format(time.RFC3339))},
		{"gitlab", strconv.FormatInt(now.Unix(), 10), "null"},
	} {
		h := repository.DeployHook{Provider: tc.provider, Branch: "main", URL: gitURL}
		body := []byte(fmt.Sprintf(`{"ref":"refs/heads/main","after":%q,"repository":{"clone_url":%q,"pushed_at":%s}}`, sha, gitURL, tc.pushedAt))
		if got, ok := deployHookCommit(body, h, tc.timestamp, now); !ok || got != sha {
			t.Errorf("fresh push with no head commit details rejected for %s", tc.provider)
		}
		if _, ok := deployHookCommit(body, h, tc.timestamp, now.Add(20*time.Minute)); ok {
			t.Errorf("stale push accepted for %s", tc.provider)
		}
	}
}

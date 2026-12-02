package api

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/jobs"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestArtifactDeploymentLifecycle(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testArtifactDeploymentLifecycle(t, false) })
	t.Run("postgres", func(t *testing.T) { testArtifactDeploymentLifecycle(t, true) })
}

func testArtifactDeploymentLifecycle(t *testing.T, pg bool) {
	f := setupAPIKeyTest(t, pg)
	s := NewServer(f.store, Config{APIKeys: f.cfg, JobSecrets: jobTestKey(t)})
	f.handler = s.Handler()
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Deploy, apikeys.SitesWrite}, 300, nil)
	tenantID := *f.user.TenantID
	site, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: tenantID, Name: "release", Runtime: "static"})
	site = v1TestValue(t, site, err)
	tenant, err := f.store.Tenants().ByID(t.Context(), tenantID)
	tenant = v1TestValue(t, tenant, err)
	base := fmt.Sprintf("/sites/%d", site.ID)
	spool := filepath.Join(t.TempDir(), "spool")
	if err := os.Mkdir(spool, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOSTKIT_DEPLOY_SPOOL", spool)
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	entry, err := z.Create("dist/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = entry.Write([]byte("test-canary-artifact")); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	upload := func(path, keyID string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(PUT, v1Base+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/zip")
		req.Header.Set("Idempotency-Key", keyID)
		out := httptest.NewRecorder()
		f.handler.ServeHTTP(out, req)
		return out
	}
	settings := v1TestCall(f, PUT, base+"/deployment-settings", key, `{"retain_releases":3,"output_dir":"dist"}`, "")
	if settings.Code != 200 {
		t.Fatal(settings.Body.String())
	}
	for _, path := range []string{"../escape", "/absolute", "x\\y", "x/../y"} {
		out := v1TestCall(f, PUT, base+"/deployment-settings", key, fmt.Sprintf(`{"retain_releases":3,"output_dir":%q}`, path), "")
		expectKeyStatus(t, out, 400, "validation_failed")
	}
	foreign := upload(fmt.Sprintf("/sites/%d/deployments", f.foreignSite), "foreign", archive.Bytes())
	expectKeyStatus(t, foreign, 404, "not_found")
	t.Setenv("HOSTKIT_DEPLOY_UPLOAD_BYTES", "4")
	expectKeyStatus(t, upload(base+"/deployments", "large", archive.Bytes()), 413, "artifact_too_large")
	t.Setenv("HOSTKIT_DEPLOY_UPLOAD_BYTES", "")
	first := upload(base+"/deployments", "deploy-once", archive.Bytes())
	if first.Code != 202 {
		t.Fatalf("queue: %d %s", first.Code, first.Body.String())
	}
	view := v1TestEnvelope(t, first)["data"].(map[string]any)
	id := view["id"].(string)
	replay := upload(base+"/deployments", "deploy-once", archive.Bytes())
	if replay.Code != 202 || replay.Header().Get("Idempotent-Replay") != "true" {
		t.Fatalf("replay: %d %s", replay.Code, replay.Body.String())
	}
	expectKeyStatus(t, upload(base+"/deployments", "deploy-twice", archive.Bytes()), 409, "deploy_in_progress")
	other, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: tenantID, Name: "other-release", Runtime: "static"})
	other = v1TestValue(t, other, err)
	for _, operation := range []struct{ method, suffix string }{{GET, ""}, {GET, "/logs"}, {POST, "/cancel"}} {
		path := fmt.Sprintf("/sites/%d/deployments/%s%s", other.ID, id, operation.suffix)
		expectKeyStatus(t, v1TestCall(f, operation.method, path, key, "", ""), 404, "not_found")
	}
	calls := 0
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			metadata, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-Agent-Deployment"))
			body, bodyErr := io.ReadAll(r.Body)
			if err != nil || bodyErr != nil || r.URL.Path != "/v1/deployment" || !bytes.Equal(body, archive.Bytes()) ||
				!bytes.Contains(metadata, []byte(tenant.SystemID)) || !bytes.Contains(metadata, []byte(`"output_dir":"dist"`)) {
				t.Errorf("unexpected deployment request path or data")
			}
			writeJSON(w, 200, agentclient.ExecuteResponse{Status: "ok", Output: `{"number":1,"previous":0,"size":20}`, Phases: []agentclient.DeploymentPhase{{Name: "extract", At: 1}, {Name: "test-canary-artifact", At: 2}, {Name: "activate", At: 3}}})
		} else {
			if r.URL.Path != "/v1/execute" {
				t.Errorf("unexpected rollback path %s", r.URL.Path)
			}
			writeJSON(w, 200, agentclient.ExecuteResponse{Status: "ok", Output: `{"number":0,"previous":1,"size":0}`})
		}
	}))
	worker := jobs.NewWorker(f.store, agentclient.New(agent.URL, "test-agent-token"), slog.Default(), s.cfg.JobSecrets)
	if err := worker.ProcessOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	jobID, _ := strconv.ParseInt(id, 10, 64)
	job, err := f.store.Jobs().ByID(t.Context(), jobID)
	job = v1TestValue(t, job, err)
	if job.Status != repository.JobSucceeded || strings.Contains(job.Payload, "test-canary-artifact") {
		t.Fatalf("unexpected job: %s", job.Status)
	}
	entries, err := os.ReadDir(spool)
	if err != nil || len(entries) != 0 {
		t.Fatalf("spool: %v, %v", entries, err)
	}
	logs := v1TestCall(f, GET, base+"/deployments/"+id+"/logs?cursor=1", key, "", "")
	if logs.Code != 200 || !strings.Contains(logs.Body.String(), `"done":true`) || !strings.Contains(logs.Body.String(), `"phase":"activate"`) || strings.Contains(logs.Body.String(), "test-canary-artifact") {
		t.Fatalf("unexpected logs: %s", logs.Body.String())
	}
	rollback := v1TestCall(f, POST, base+"/rollback", key, "{}", "")
	if rollback.Code != 202 {
		t.Fatalf("rollback: %s", rollback.Body.String())
	}
	if err := worker.ProcessOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	releases, err := f.store.Deployments().Releases(t.Context(), tenantID, site.ID, 100, 10)
	if err != nil || len(releases) != 2 || releases[0].Status != "rolled_back" || releases[1].Status != "active" || calls != 2 {
		t.Fatalf("unexpected release history: %+v, %v", releases, err)
	}
	pending := upload(base+"/deployments", "cancel-next", archive.Bytes())
	if pending.Code != 202 {
		t.Fatal(pending.Body.String())
	}
	pendingID := v1TestEnvelope(t, pending)["data"].(map[string]any)["id"].(string)
	cancel := v1TestCall(f, POST, base+"/deployments/"+pendingID+"/cancel", key, "{}", "")
	if cancel.Code != 200 || !strings.Contains(cancel.Body.String(), "canceled") {
		t.Fatal(cancel.Body.String())
	}
}

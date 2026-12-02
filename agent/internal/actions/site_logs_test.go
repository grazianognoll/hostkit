package actions

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeDockerLogs func(string, url.Values) (io.ReadCloser, error)

func (f fakeDockerLogs) get(_ context.Context, path string, query url.Values) (io.ReadCloser, error) {
	return f(path, query)
}

func dockerLogFrame(stream byte, text string) []byte {
	header := []byte{stream, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(header[4:], uint32(len(text)))
	return append(header, []byte(text)...)
}

func TestSiteLogsRequireOwnedDockerMetadata(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, isolationTenant)
	path := filepath.Join(home, siteManifestPath(7))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("services: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), root, nil)
	payload := json.RawMessage(fmt.Sprintf(`{"tenant_linux_user":%q,"site_id":7,"tail":200,"stream":"all","since":"2026-01-01T00:00:00Z"}`, isolationTenant))
	id := strings.Repeat("a", 64)
	labels := map[string]string{
		"com.docker.compose.project": isolationTenant, "com.docker.compose.project.working_dir": home,
		"com.docker.compose.service": "site-7-web", "com.docker.compose.oneoff": "False",
	}
	for _, tc := range []struct {
		name, id, service, project string
		ok                         bool
	}{
		{"owned", id, "site-7-web", isolationTenant, true},
		{"same service name under another project", id, "site-7-web", "t0000000000000002", false},
		{"untrusted identifier", "../../containers/json", "site-7-web", isolationTenant, false},
		{"different site", id, "site-8-web", isolationTenant, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logsRead bool
			e.dockerLogs = fakeDockerLogs(func(path string, q url.Values) (io.ReadCloser, error) {
				var data []byte
				switch path {
				case "/containers/json":
					if !strings.Contains(q.Get("filters"), isolationTenant) {
						t.Fatal("Docker discovery lacked tenant filter")
					}
					listing := map[string]string{}
					for k, v := range labels {
						listing[k] = v
					}
					listing["com.docker.compose.service"] = tc.service
					data, _ = json.Marshal([]any{map[string]any{"Id": tc.id, "Labels": listing}})
				case "/containers/" + id + "/json":
					inspect := map[string]string{}
					for k, v := range labels {
						inspect[k] = v
					}
					inspect["com.docker.compose.project"] = tc.project
					data, _ = json.Marshal(map[string]any{"Id": id, "Config": map[string]any{"Labels": inspect, "Env": []string{"TOKEN=long-secret"}}})
				case "/containers/" + id + "/logs":
					logsRead = true
					if q.Get("tail") != "200" || q.Get("stdout") != "true" || q.Get("stderr") != "true" || q.Get("since") != "1767225600.000000000" {
						t.Fatal("invalid Docker log query")
					}
					data = append(dockerLogFrame(1, "GET / 200\nlong-"), dockerLogFrame(1, "secret\n")...)
				default:
					t.Fatalf("unexpected Docker path %q", path)
				}
				return io.NopCloser(bytes.NewReader(data)), nil
			})
			out, err := e.Execute(ActionSiteLogs, isolationTenant, payload)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected log error: %v", err)
			}
			if tc.name == "owned" {
				if !logsRead || out != "GET / 200\n[REDACTED]\n" {
					t.Fatal("owned logs not returned with redaction")
				}
			} else if logsRead {
				t.Fatal("a foreign container's logs were requested")
			}
		})
	}
	if _, err := e.Execute(ActionSiteLogs, "t0000000000000002", payload); err == nil {
		t.Fatal("foreign signature scope accepted")
	}
	for _, query := range []string{`"tail":5001,"stream":"all"`, `"tail":8,"stream":"../stderr"`, `"tail":8,"stream":"stderr","since":"../../../"`} {
		raw := fmt.Sprintf(`{"tenant_linux_user":%q,"site_id":7,%s}`, isolationTenant, query)
		if _, err := e.Execute(ActionSiteLogs, isolationTenant, []byte(raw)); err == nil {
			t.Fatal("invalid log parameter accepted")
		}
	}
}

func TestSiteLogLimits(t *testing.T) {
	if got := limitSiteLog(strings.Repeat("line\n", 5001), 5000); strings.Count(got, "\n") != 5000 {
		t.Fatal("log line limit failed")
	}
	if got := limitSiteLog(strings.Repeat("λ", siteLogLimit), 5000); len(got) != siteLogLimit {
		t.Fatal("log byte limit failed")
	}
	_, cut, err := readDockerFrames(bytes.NewReader(dockerLogFrame(1, strings.Repeat("a", 2*siteLogLimit))))
	if err != nil || !cut {
		t.Fatal("oversized Docker frame was not bounded")
	}
}

func TestSiteLogStreamsAndLiteralFilters(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, isolationTenant)
	path := filepath.Join(home, siteManifestPath(7))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("services: {}"), 0600); err != nil {
		t.Fatal(err)
	}
	e := NewExecutor(NewRegistry(), root, nil)
	webID, fpmID, foreignID := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	labels := func(service string) map[string]string {
		return map[string]string{
			"com.docker.compose.project": isolationTenant, "com.docker.compose.project.working_dir": home,
			"com.docker.compose.service": service, "com.docker.compose.oneoff": "False",
		}
	}
	for _, tc := range []struct{ stream, id, stdout, grep, want string }{
		{"access", webID, "true", "(a+)+$", "(a+)+$ [REDACTED]\n"},
		{"error", webID, "false", "only-in-fpm-environment", ""},
		{"php", fpmID, "false", "orm", "normal log\n"},
	} {
		t.Run(tc.stream, func(t *testing.T) {
			var reads int
			e.dockerLogs = fakeDockerLogs(func(path string, q url.Values) (io.ReadCloser, error) {
				var raw []byte
				var err error
				switch path {
				case "/containers/json":
					raw, err = json.Marshal([]any{
						map[string]any{"Id": webID, "Labels": labels("site-7-web")},
						map[string]any{"Id": fpmID, "Labels": labels("site-7-fpm")},
						map[string]any{"Id": foreignID, "Labels": labels("site-8-web")},
					})
				case "/containers/" + webID + "/json":
					raw, err = json.Marshal(map[string]any{"Id": webID, "Config": map[string]any{"Labels": labels("site-7-web")}})
				case "/containers/" + fpmID + "/json":
					raw, err = json.Marshal(map[string]any{"Id": fpmID, "Config": map[string]any{"Labels": labels("site-7-fpm"), "Env": []string{"SECRET=only-in-fpm-environment"}}})
				case "/containers/" + tc.id + "/logs":
					reads++
					if q.Get("stdout") != tc.stdout || q.Get("stderr") == tc.stdout || q.Get("until") != "1767312000.000000000" ||
						q.Get("since") != "1767225600.000000000" || q.Has("grep") {
						t.Fatalf("wrong Docker log query: %v", q)
					}
					raw = dockerLogFrame(1, "(a+)+$ only-in-fpm-environment\nnormal log\n")
				default:
					t.Fatalf("unexpected log read: %s", path)
				}
				return io.NopCloser(bytes.NewReader(raw)), err
			})
			input := fmt.Appendf(nil, `{"tenant_linux_user":%q,"site_id":7,"tail":12,"stream":%q,"since":"2026-01-01T00:00:00Z","until":"2026-01-02T00:00:00Z","grep":%q}`, isolationTenant, tc.stream, tc.grep)
			if got, err := e.Execute(ActionSiteLogs, isolationTenant, input); err != nil || got != tc.want || reads != 1 {
				t.Fatalf("log read = %q, %v (%d calls)", got, err, reads)
			}
		})
	}
	for _, filter := range []string{
		`"since":"2026-01-02T00:00:00Z","until":"2026-01-01T00:00:00Z"`,
		`"until":"next week"`, `"grep":"text\ntext"`, fmt.Sprintf(`"grep":%q`, strings.Repeat("x", 257)),
	} {
		input := fmt.Appendf(nil, `{"tenant_linux_user":%q,"site_id":7,"tail":12,"stream":"php",%s}`, isolationTenant, filter)
		if _, err := e.Execute(ActionSiteLogs, isolationTenant, input); err == nil {
			t.Fatalf("invalid log filter accepted: %s", filter)
		}
	}
}

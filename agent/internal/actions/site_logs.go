package actions

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const siteLogLimit = 1 << 20

var dockerContainerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Docker is read through the local socket or the operator's socket proxy.
type dockerLogReader interface {
	get(context.Context, string, url.Values) (io.ReadCloser, error)
}

type dockerLogHTTP struct{}

func (dockerLogHTTP) get(ctx context.Context, path string, query url.Values) (io.ReadCloser, error) {
	host := os.Getenv("HOSTKIT_DOCKER_LOGS_ENDPOINT")
	if host == "" {
		host = os.Getenv("DOCKER_HOST")
	}
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	endpoint, err := url.Parse(host)
	if err != nil || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid Docker endpoint")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	base := "http://docker"
	switch endpoint.Scheme {
	case "unix":
		if endpoint.Host != "" || !strings.HasPrefix(endpoint.Path, "/") {
			return nil, fmt.Errorf("invalid Docker socket")
		}
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", endpoint.Path)
		}
	case "tcp", "http", "https":
		if endpoint.Host == "" || (endpoint.Path != "" && endpoint.Path != "/") {
			return nil, fmt.Errorf("invalid Docker proxy")
		}
		if endpoint.Scheme == "tcp" {
			endpoint.Scheme = "http"
		}
		base = endpoint.Scheme + "://" + endpoint.Host
	default:
		return nil, fmt.Errorf("unsupported Docker endpoint")
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid Docker request")
	}
	req.URL.RawQuery = query.Encode()
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Docker read failed")
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("Docker read returned status %d", res.StatusCode)
	}
	return res.Body, nil
}

func readDockerLogJSON(ctx context.Context, docker dockerLogReader, path string, query url.Values, dest any) error {
	body, err := docker.get(ctx, path, query)
	if err != nil {
		return err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, 8<<20))
	if err != nil || json.Unmarshal(raw, dest) != nil {
		return fmt.Errorf("invalid Docker metadata")
	}
	return nil
}

func (e *Executor) siteLogs(ctx context.Context, payload json.RawMessage) (string, error) {
	var req struct {
		siteCommandInput
		Until  string `json:"until"`
		Grep   string `json:"grep"`
		Tail   int    `json:"tail"`
		Since  string `json:"since"`
		Stream string `json:"stream"`
	}
	if json.Unmarshal(payload, &req) != nil || req.SiteID <= 0 || req.Tail < 1 || req.Tail > 5000 ||
		(req.Stream != "all" && req.Stream != "stdout" && req.Stream != "stderr" &&
			req.Stream != "access" && req.Stream != "error" && req.Stream != "php") ||
		len(req.Grep) > 256 || !utf8.ValidString(req.Grep) || strings.ContainsAny(req.Grep, "\x00\r\n") {
		return "", fmt.Errorf("invalid site log request")
	}
	args := url.Values{
		"stdout": {strconv.FormatBool(req.Stream == "all" || req.Stream == "stdout" || req.Stream == "access")},
		"stderr": {strconv.FormatBool(req.Stream != "stdout" && req.Stream != "access")},
		"tail":   {strconv.Itoa(req.Tail)},
	}
	var since time.Time
	for i, raw := range []string{req.Since, req.Until} {
		if raw == "" {
			continue
		}
		timestamp, err := time.Parse(time.RFC3339, raw)
		if err != nil || timestamp.Unix() < 0 || (i == 1 && timestamp.Before(since)) {
			return "", fmt.Errorf("invalid log timestamp or range")
		}
		if i == 0 {
			since = timestamp
		}
		args.Set([]string{"since", "until"}[i], fmt.Sprintf("%d.%09d", timestamp.Unix(), timestamp.Nanosecond()))
	}
	home, err := e.trustedTenantPath(req.Tenant)
	if err != nil {
		return "", err
	}
	exists, err := e.siteManifestExists(req.SiteID)
	if err != nil || !exists {
		return "", err
	}
	web, fpm := fmt.Sprintf("site-%d-web", req.SiteID), fmt.Sprintf("site-%d-fpm", req.SiteID)
	project := composeProject(req.Tenant)
	filters, _ := json.Marshal(map[string][]string{"label": {"com.docker.compose.project=" + project, "com.docker.compose.project.working_dir=" + home}})
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var entries []struct {
		ID     string
		Labels map[string]string
	}
	if err := readDockerLogJSON(ctx, e.dockerLogs, "/containers/json", url.Values{"all": {"true"}, "filters": {string(filters)}}, &entries); err != nil {
		return "", err
	}
	var ids []string
	var selected []string
	var secrets []string
	for _, entry := range entries {
		service := entry.Labels["com.docker.compose.service"]
		if service != web && service != fpm {
			continue
		}
		if entry.Labels["com.docker.compose.project"] != project ||
			entry.Labels["com.docker.compose.project.working_dir"] != home ||
			!dockerContainerID.MatchString(entry.ID) || slices.Contains(ids, entry.ID) || len(ids) >= 4 ||
			!strings.EqualFold(entry.Labels["com.docker.compose.oneoff"], "false") {
			return "", fmt.Errorf("invalid site container metadata")
		}
		var inspected struct {
			ID     string
			Config struct {
				Labels map[string]string
				Env    []string
				Tty    bool
			}
		}
		if err := readDockerLogJSON(ctx, e.dockerLogs, "/containers/"+entry.ID+"/json", nil, &inspected); err != nil {
			return "", err
		}
		labels := inspected.Config.Labels
		if inspected.ID != entry.ID || inspected.Config.Tty ||
			labels["com.docker.compose.project"] != project || labels["com.docker.compose.project.working_dir"] != home ||
			labels["com.docker.compose.service"] != service || !strings.EqualFold(labels["com.docker.compose.oneoff"], "false") {
			return "", fmt.Errorf("site container ownership mismatch")
		}
		ids = append(ids, entry.ID)
		switch req.Stream {
		case "php":
			if service == fpm {
				selected = append(selected, entry.ID)
			}
		case "access", "error":
			if service == web {
				selected = append(selected, entry.ID)
			}
		default:
			selected = append(selected, entry.ID)
		}
		// Inspect the running configuration so values from a previous
		// environment revision remain masked until recreation succeeds.
		for _, setting := range inspected.Config.Env {
			_, value, _ := strings.Cut(setting, "=")
			if value != "" {
				secrets = append(secrets, value)
			}
		}
	}
	// Mask longest matches first, and never scan the replacement text.
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	replacements := make([]string, 0, 2*len(secrets))
	for _, secret := range secrets {
		replacements = append(replacements, secret, "[REDACTED]")
	}
	mask := strings.NewReplacer(replacements...)
	var text strings.Builder
	for _, id := range selected {
		body, err := e.dockerLogs.get(ctx, "/containers/"+id+"/logs", args)
		if err != nil {
			return "", err
		}
		raw, cut, err := readDockerFrames(body)
		body.Close()
		if err != nil {
			return "", err
		}
		if cut {
			// Do not emit a partial credential from a truncated response.
			for _, secret := range secrets {
				for n := min(len(secret)-1, len(raw)); n > 0; n-- {
					if strings.HasSuffix(raw, secret[:n]) {
						raw = raw[:len(raw)-n]
						break
					}
				}
			}
		}
		redacted := strings.ToValidUTF8(mask.Replace(raw), "")
		if req.Grep == "" {
			text.WriteString(redacted)
		} else {
			for line := range strings.SplitAfterSeq(redacted, "\n") {
				if strings.Contains(line, req.Grep) {
					text.WriteString(line)
				}
			}
		}
		if text.Len() > siteLogLimit {
			break
		}
	}
	return limitSiteLog(text.String(), req.Tail), nil
}

func readDockerFrames(body io.Reader) (string, bool, error) {
	var output bytes.Buffer
	budget := 2 * siteLogLimit
	for budget >= 8 {
		var header [8]byte
		_, err := io.ReadFull(body, header[:])
		if err == io.EOF {
			return output.String(), false, nil
		}
		if err != nil || (header[0] != 1 && header[0] != 2) || header[1] != 0 || header[2] != 0 || header[3] != 0 {
			return "", false, fmt.Errorf("invalid Docker log stream")
		}
		size := int64(binary.BigEndian.Uint32(header[4:]))
		budget -= 8
		if size > int64(budget) {
			return output.String(), true, nil
		}
		if _, err := io.CopyN(&output, body, size); err != nil {
			return "", false, fmt.Errorf("incomplete Docker log stream")
		}
		budget -= int(size)
	}
	return output.String(), true, nil
}

func limitSiteLog(text string, tail int) string {
	end := min(len(text), siteLogLimit)
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	text = text[:end]
	lines := 0
	for i := len(text) - 1; i >= 0; i-- {
		if text[i] == '\n' && i != len(text)-1 {
			lines++
			if lines == tail {
				return text[i+1:]
			}
		}
	}
	return text
}

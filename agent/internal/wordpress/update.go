package wordpress

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const packageLimit = 128 << 20
const downloadLimit = 512 << 20

var packagePath = regexp.MustCompile(`^/(?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.zip$`)
var coreQueryValue = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,40}$`)

func (m *MetadataRelay) servePackage(w http.ResponseWriter, r *http.Request) error {
	name := strings.TrimPrefix(r.URL.Path, "/package")
	if r.URL.RawQuery != "" || name != path.Clean(name) || !packagePath.MatchString(name) ||
		!strings.HasPrefix(name, "/release/") && !strings.HasPrefix(name, "/plugin/") &&
			!strings.HasPrefix(name, "/theme/") && !strings.HasPrefix(name, "/translation/") {
		return errors.New("invalid WordPress package path")
	}
	if m.calls.Add(1) > 128 {
		return errors.New("WordPress relay request limit exceeded")
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://downloads.wordpress.org"+name, nil)
	if err != nil {
		return err
	}
	res, err := m.download.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	size := res.ContentLength
	if res.StatusCode != http.StatusOK || size <= 0 || size > packageLimit || m.bytes.Add(size) > downloadLimit {
		return errors.New("invalid WordPress package response")
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err := io.CopyN(w, res.Body, size); err != nil {
		// The declared length lets the caller detect a truncated download.
		m.failed.Store(true)
	}
	return nil
}

func (m *MetadataRelay) serveCoreMetadata(w http.ResponseWriter, r *http.Request) error {
	isCheck := r.URL.Path == "/core/version-check/1.7/"
	if r.URL.IsAbs() || len(r.URL.RawQuery) > 8192 ||
		(isCheck && r.Method != http.MethodPost) || (!isCheck && r.Method != http.MethodGet) || m.calls.Add(1) > 128 {
		return errors.New("invalid WordPress core metadata request")
	}
	query := make(url.Values)
	for _, key := range []string{"version", "locale", "local_package", "php", "mysql"} {
		value := r.URL.Query().Get(key)
		if coreQueryValue.MatchString(value) {
			query.Set(key, value)
		}
	}
	if !ValidVersion(query.Get("version")) {
		return errors.New("invalid WordPress version")
	}
	var body io.Reader
	if isCheck {
		body = strings.NewReader("translations=%5B%5D")
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "https://api.wordpress.org"+r.URL.Path+"?"+query.Encode(), body)
	if err != nil {
		return err
	}
	if isCheck {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, metadataLimit+1))
	if err != nil || len(raw) > metadataLimit || res.StatusCode != http.StatusOK {
		return errors.New("WordPress core metadata unavailable")
	}
	w.Header().Set("Content-Type", "application/json")
	_, err = w.Write(raw)
	return err
}

package wordpress

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

const metadataLimit = 2 << 20

// MetadataRelay lets a network-isolated WP-CLI invocation ask WordPress.org
// for extension metadata over a private socket. It forwards only the form body.
type MetadataRelay struct {
	client   *http.Client
	download *http.Client
	bytes    atomic.Int64
	failed   atomic.Bool
	calls    atomic.Int32
}

func NewMetadataRelay(deniedCIDRs string) (*MetadataRelay, func(), error) {
	client, closeClient, err := guardedClient("api.wordpress.org", deniedCIDRs)
	if err != nil {
		return nil, nil, err
	}
	client.Timeout = 6 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("WordPress metadata redirect denied")
	}
	return &MetadataRelay{client: client}, closeClient, nil
}

func NewUpdateRelay(deniedCIDRs string) (*MetadataRelay, func(), error) {
	relay, closeAPI, err := NewMetadataRelay(deniedCIDRs)
	if err != nil {
		return nil, nil, err
	}
	download, closeDownload, err := guardedClient("downloads.wordpress.org", deniedCIDRs)
	if err != nil {
		closeAPI()
		return nil, nil, err
	}
	download.Timeout = 70 * time.Second
	relay.download = download
	return relay, func() {
		closeAPI()
		closeDownload()
	}, nil
}

func (m *MetadataRelay) Failed() bool { return m.failed.Load() }

func (m *MetadataRelay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	fail := func(status int) {
		m.failed.Store(true)
		w.WriteHeader(status)
	}
	kind := r.URL.Path
	if m.download != nil {
		switch {
		case r.Method == http.MethodGet && !r.URL.IsAbs() && strings.HasPrefix(kind, "/package/"):
			if err := m.servePackage(w, r); err != nil {
				fail(http.StatusBadGateway)
			}
			return
		case kind == "/core/version-check/1.7/", kind == "/core/checksums/1.0/":
			if err := m.serveCoreMetadata(w, r); err != nil {
				fail(http.StatusBadGateway)
			}
			return
		}
	}
	if r.Method != http.MethodPost || r.URL.IsAbs() || r.URL.RawQuery != "" ||
		(kind != "/plugins/update-check/1.1/" && kind != "/themes/update-check/1.1/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if m.calls.Add(1) > 8 && (m.download == nil || m.calls.Load() > 128) {
		fail(http.StatusTooManyRequests)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, metadataLimit))
	if err != nil {
		fail(http.StatusBadRequest)
		return
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		fail(http.StatusBadRequest)
		return
	}
	// Only the inventory and locale are needed. Strip any other data the
	// caller adds to WordPress's request.
	fields := []string{"plugins", "themes", "translations", "locale", "all"}
	filtered := make(url.Values)
	for _, key := range fields {
		if value := form.Get(key); value != "" {
			filtered.Set(key, value)
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.wordpress.org"+kind, strings.NewReader(filtered.Encode()))
	if err != nil {
		fail(http.StatusBadGateway)
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := m.client.Do(req)
	if err != nil {
		fail(http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, metadataLimit+1))
	if err != nil || len(body) > metadataLimit || res.StatusCode != http.StatusOK {
		fail(http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

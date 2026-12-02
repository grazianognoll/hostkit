package wordpress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpdateRelayGuardsPackagesAndCoreQueries(t *testing.T) {
	var calls int
	relay := &MetadataRelay{
		client: &http.Client{Transport: metadataTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "translations=%5B%5D" ||
				r.URL.String() != "https://api.wordpress.org/core/version-check/1.7/?locale=fr_FR&version=7.1.5" {
				t.Fatalf("unexpected WordPress.org metadata request %s %q", r.URL, body)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})},
		download: &http.Client{Transport: metadataTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != "https://downloads.wordpress.org/release/wordpress-7.1.5.zip" || r.Header.Get("Authorization") != "" {
				t.Fatalf("unexpected package request %s", r.URL)
			}
			return &http.Response{StatusCode: 200, ContentLength: 3, Body: io.NopCloser(strings.NewReader("zip"))}, nil
		})},
	}
	request := func(method, url string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, strings.NewReader("secret=value"))
		r.Header.Set("Authorization", "secret")
		w := httptest.NewRecorder()
		relay.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{
		"/package/release/../plugin/test.zip",
		"/package/release/wordpress.zip?target=secret",
		"/package/release/%2fwordpress.zip",
		"/package/private/info.zip",
		"/package/release/wordpress.php",
	} {
		if response := request(http.MethodGet, path); response.Code == 200 || calls != 0 {
			t.Fatalf("relay permitted %s", path)
		}
	}
	if response := request(http.MethodGet, "/package/release/wordpress-7.1.5.zip"); response.Code != 200 ||
		response.Header().Get("Content-Length") != "3" || response.Body.String() != "zip" {
		t.Fatalf("package response %d %q", response.Code, response.Body.String())
	}
	if response := request(http.MethodPost, "/core/version-check/1.7/?version=7.1.5&locale=fr_FR&secret=value"); response.Code != 200 || calls != 2 {
		t.Fatalf("core response %d after %d upstream calls", response.Code, calls)
	}
}

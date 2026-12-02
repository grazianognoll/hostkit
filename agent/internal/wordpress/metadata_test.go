package wordpress

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type metadataTransport func(*http.Request) (*http.Response, error)

func (f metadataTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMetadataRelayScopesRequests(t *testing.T) {
	calls := 0
	relay := &MetadataRelay{client: &http.Client{Transport: metadataTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.String() != "https://api.wordpress.org/plugins/update-check/1.1/" ||
			string(body) != "plugins=inventory" || r.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected upstream request %s %s", r.URL, body)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}}
	for _, path := range []string{"/private", "https://api.wordpress.org/plugins/update-check/1.1/", "/plugins/update-check/1.1/?target=private", "/plugins/update-check/1.1/../"} {
		response := httptest.NewRecorder()
		relay.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
		if response.Code != http.StatusForbidden {
			t.Fatalf("accepted destination %q", path)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/plugins/update-check/1.1/", strings.NewReader("plugins=inventory&secret=private"))
	request.Header.Set("Authorization", "private")
	response := httptest.NewRecorder()
	relay.ServeHTTP(response, request)
	if calls != 1 || response.Code != 200 || response.Body.String() != "{}" || relay.Failed() {
		t.Fatal("metadata was not relayed")
	}
}

func TestMetadataRelayRejectsOversizedInput(t *testing.T) {
	relay := &MetadataRelay{}
	response := httptest.NewRecorder()
	relay.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/themes/update-check/1.1/", strings.NewReader(strings.Repeat("a", metadataLimit+1))))
	if response.Code != http.StatusBadRequest || !relay.Failed() {
		t.Fatal("accepted oversized metadata")
	}
}

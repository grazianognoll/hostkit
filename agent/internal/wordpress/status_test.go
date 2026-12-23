package wordpress

import (
	"net/http"
	"strings"
	"testing"
)

func TestParseVersionOffers(t *testing.T) {
	tests := []struct {
		name, body, want string
		fail             bool
	}{
		{"upgrade", `{"offers":[{"response":"upgrade","version":"7.2"}]}`, "7.2", false},
		{"latest", `{"offers":[{"response":"latest","version":"7.2"}]}`, "7.2", false},
		{"latest current fallback", `{"offers":[{"response":"latest","current":"7.1.5"}]}`, "7.1.5", false},
		{"already current live payload", `{"offers":[{"response":"latest","download":"https://downloads.wordpress.org/release/wordpress-7.2.zip","locale":false,"current":"7.2","version":"7.2"}]}`, "7.2", false},
		{"upgrade preferred", `{"offers":[{"response":"upgrade","version":"7.2"},{"response":"autoupdate","version":"7.2"}]}`, "7.2", false},
		{"option injection", `{"offers":[{"response":"upgrade","version":"--force"}]}`, "", true},
		{"latest injection", `{"offers":[{"response":"latest","version":"--force"}]}`, "", true},
		{"missing offers", `{}`, "", true},
		{"unrecognized offers", `{"offers":[{"response":"development","version":"7.3"}]}`, "", true},
		{"oversized", strings.Repeat(" ", 1<<17), "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseVersionOffers(strings.NewReader(tc.body))
			if got != tc.want || (err != nil) != tc.fail {
				t.Fatalf("parse result = %q, %v", got, err)
			}
		})
	}
}

func TestVersionServiceRedirectPolicy(t *testing.T) {
	client, closeClient, err := guardedClient("api.wordpress.org", "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeClient()
	for _, url := range []string{
		"http://api.wordpress.org/", "https://downloads.wordpress.org/", "https://api.wordpress.org:8443/",
		"https://secret@api.wordpress.org/", "https://127.0.0.1/",
	} {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if client.CheckRedirect(req, nil) == nil {
			t.Errorf("accepted redirect to %s", url)
		}
	}
}

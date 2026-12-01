package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTrustedProxyClientIP(t *testing.T) {
	for _, test := range []struct {
		name, config, peer string
		chain              []string
		want               string
	}{
		{"untrusted", "10.0.0.0/8", "198.51.100.1:123", []string{"203.0.113.8"}, "198.51.100.1"},
		{"default empty", "", "10.0.0.1:123", []string{"203.0.113.8"}, "10.0.0.1"},
		{"right to left", "invalid,10.0.0.0/8", "10.0.0.1:123", []string{"203.0.113.4, 198.51.100.7", "10.0.0.2,10.0.0.3"}, "198.51.100.7"},
		{"ipv6", "fd01::/16", "[fd01::1]:123", []string{"2001:db8::7, fd01::2"}, "2001:db8::7"},
		{"mapped", "10.0.0.0/8", "[::ffff:10.0.0.1]:123", []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{"mapped prefix", "::ffff:10.0.0.0/104", "10.0.0.1:123", []string{"198.51.100.7"}, "198.51.100.7"},
		{"ipv6 trust excludes ipv4", "::/0", "10.0.0.1:123", []string{"198.51.100.7"}, "10.0.0.1"},
		{"malformed", "10.0.0.0/8", "10.0.0.1:123", []string{"198.51.100.7, 198.51.100.5:53, fd01::2%eth0, unknown, 10.0.0.2"}, "198.51.100.7"},
		{"all malformed or trusted", "10.0.0.0/8", "10.0.0.1:123", []string{"[2001:db8::7], 010.0.0.1, 10.0.0.2"}, "10.0.0.1"},
		{"oversized", "10.0.0.0/8", "10.0.0.1:123", []string{strings.Repeat("x", maxForwardedForBytes), "198.51.100.7"}, "10.0.0.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := Server{trustedProxies: parseTrustedProxies(test.config)}
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = test.peer
			for _, line := range test.chain {
				r.Header.Add("X-Forwarded-For", line)
			}
			if got := s.clientIP(r); got != test.want {
				t.Fatalf("clientIP = %q, want %q", got, test.want)
			}
		})
	}
}

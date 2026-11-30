package api

import (
	"errors"
	"regexp"
	"strings"
)

var hostnameLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func normalizeHostname(host string) (string, error) {
	if strings.IndexFunc(host, func(r rune) bool { return r > 127 }) >= 0 {
		return "", errors.New("invalid hostname: use ASCII or Punycode labels")
	}
	host = strings.ToLower(host)
	if len(host) > 253 || !strings.Contains(host, ".") {
		return "", errors.New("invalid hostname: expected a DNS name with at least two labels and at most 253 bytes")
	}
	for _, label := range strings.Split(host, ".") {
		if !hostnameLabel.MatchString(label) {
			return "", errors.New("invalid hostname: labels must be 1–63 ASCII letters, digits, or hyphens and start and end with a letter or digit")
		}
	}
	return host, nil
}

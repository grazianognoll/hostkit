package mailconfig

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

var webmailLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

// Webmail returns the operator-configured HTTPS login URL. An empty URL
// with no error means the selected provider has no configured webmail.
func Webmail() (string, error) {
	var key, path string
	switch Backend() {
	case "mailcow":
		key, path = "HOSTKIT_MAIL_HOST", "/SOGo"
	case "docker-mailserver":
		key = "HOSTKIT_WEBMAIL_HOST"
	default:
		return "", nil
	}
	host := os.Getenv(key)
	if host == "" {
		return "", nil
	}
	if !validWebmailHostname(host) {
		return "", fmt.Errorf("%s must be a lowercase DNS hostname without a port", key)
	}
	if Backend() == "docker-mailserver" {
		mailHost := os.Getenv("HOSTKIT_MAIL_HOST")
		if !validWebmailHostname(mailHost) {
			return "", fmt.Errorf("HOSTKIT_MAIL_HOST must be a lowercase DNS hostname without a port")
		}
		if host == mailHost || strings.EqualFold(host, os.Getenv("WEBAUTHN_RPID")) ||
			strings.EqualFold(host, os.Getenv("HOSTKIT_PANEL_HOST")) {
			return "", fmt.Errorf("%s must be distinct from the mail and panel hostnames", key)
		}
	}
	return "https://" + host + path, nil
}

// Reject numeric suffixes so browsers cannot interpret an alternate spelling
// of an IPv4 address as an HTTPS origin.
func validWebmailHostname(host string) bool {
	suffix := host[strings.LastIndexByte(host, '.')+1:]
	if len(host) > 253 || len(suffix) == len(host) || suffix == "" || suffix[0] < 'a' || suffix[0] > 'z' {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !webmailLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// WebmailURL is used in responses, where invalid configuration suppresses the link.
func WebmailURL() string {
	link, _ := Webmail()
	return link
}

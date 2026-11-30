package actions

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var hostnameLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func validateHostname(host string) error {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return fmt.Errorf("invalid hostname: expected a lowercase DNS name with at least two labels and at most 253 bytes")
	}
	for _, label := range strings.Split(host, ".") {
		if !hostnameLabel.MatchString(label) {
			return fmt.Errorf("invalid hostname: labels must be 1–63 lowercase letters, digits, or hyphens and start and end with a letter or digit")
		}
	}
	return nil
}

func validateMailHostname(address string) error {
	at := strings.LastIndexByte(address, '@')
	if at < 0 || strings.ContainsFunc(address, unicode.IsControl) {
		return fmt.Errorf("invalid email address")
	}
	return validateHostname(address[at+1:])
}

var mailboxLocalPart = regexp.MustCompile(`^[a-z0-9_+%-]+(?:\.[a-z0-9_+%-]+)*$`)

func validateMailboxAddress(address string) error {
	local, host, ok := strings.Cut(address, "@")
	if !ok || len(local) > 64 || !mailboxLocalPart.MatchString(local) {
		return fmt.Errorf("invalid mailbox local part")
	}
	return validateHostname(host)
}

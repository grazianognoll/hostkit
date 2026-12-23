// Package mailconfig describes the deployment-wide mail backend selection.
package mailconfig

import "os"

func Backend() string {
	if name := os.Getenv("HOSTKIT_MAIL_BACKEND"); name != "" {
		return name
	}
	return "mailcow"
}

func Configured() bool {
	return Backend() != "mailcow" || os.Getenv("HOSTKIT_MAIL_HOST") != "" ||
		os.Getenv("MAILCOW_URL") != "" || os.Getenv("MAILCOW_API_URL") != ""
}

// Healthy checks the common probes and the probes required by the selected
// backend. An omitted backend identifies an older Mailcow-only agent.
func Healthy(reported string, checks map[string]string) bool {
	if reported == "" {
		reported = "mailcow"
	}
	if reported != Backend() {
		return false
	}
	required := []string{"containers", "version", "tcp:25", "tcp:587", "tcp:993"}
	if reported == "docker-mailserver" {
		required = append(required, "bind_mounts", "setup", "postfix", "dovecot")
	}
	for _, service := range required {
		if checks[service] != "ok" {
			return false
		}
	}
	// Webmail availability is reported separately from mail delivery.
	for name, status := range checks {
		if name != "webmail_container" && name != "webmail_sso" && status != "ok" {
			return false
		}
	}
	return true
}

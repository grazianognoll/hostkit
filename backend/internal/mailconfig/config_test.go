package mailconfig

import "testing"

func TestDMSHealthRequiresBackendAndServiceChecks(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	checks := map[string]string{
		"containers": "ok", "version": "ok", "tcp:25": "ok", "tcp:587": "ok", "tcp:993": "ok",
	}
	if !Configured() || Healthy("", checks) || Healthy("mailcow", checks) || Healthy("docker-mailserver", checks) {
		t.Fatal("accepted an incomplete or mismatched DMS report")
	}
	for _, service := range []string{"bind_mounts", "setup", "postfix", "dovecot"} {
		checks[service] = "ok"
	}
	if !Healthy("docker-mailserver", checks) {
		t.Fatal("rejected an available DMS backend")
	}
}

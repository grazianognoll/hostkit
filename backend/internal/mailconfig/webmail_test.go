package mailconfig

import (
	"strings"
	"testing"
)

func TestWebmail(t *testing.T) {
	for _, tc := range []struct {
		name, backend, mail, webmail, want string
		invalid                            bool
	}{
		{name: "default Mailcow", mail: "mail.example.test", want: "https://mail.example.test/SOGo"},
		{name: "Mailcow ignores Roundcube", backend: "mailcow", mail: "mail.example.test", webmail: "webmail.example.test", want: "https://mail.example.test/SOGo"},
		{name: "DMS disabled", backend: "docker-mailserver", mail: "mail.example.test"},
		{name: "Roundcube", backend: "docker-mailserver", mail: "mail.example.test", webmail: "webmail.example.test", want: "https://webmail.example.test"},
		{name: "mail collision", backend: "docker-mailserver", mail: "mail.example.test", webmail: "mail.example.test", invalid: true},
		{name: "panel collision", backend: "docker-mailserver", mail: "mail.example.test", webmail: "panel.example.test", invalid: true},
		{name: "port", mail: "mail.example.test:587", invalid: true},
		{name: "HTTPS port", mail: "mail.example.test:443", invalid: true},
		{name: "URL", mail: "https://mail.example.test/SOGo", invalid: true},
		{name: "credentials", mail: "mail.example.test@other.example.test", invalid: true},
		{name: "IPv4", mail: "127.0.0.1", invalid: true},
		{name: "alternate IPv4", mail: "127.0.0.01", invalid: true},
		{name: "mail port", backend: "docker-mailserver", mail: "mail.example.test:993", webmail: "webmail.example.test", invalid: true},
		{name: "IPv6", mail: "[::1]", invalid: true},
		{name: "bad label", mail: strings.Repeat("a", 64) + ".test", invalid: true},
		{name: "trailing dot", mail: "mail.example.test.", invalid: true},
		{name: "router injection", backend: "docker-mailserver", webmail: "x.test`) || PathPrefix(`/", invalid: true},
		{name: "line break", backend: "docker-mailserver", webmail: "x.test\n", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOSTKIT_MAIL_BACKEND", tc.backend)
			t.Setenv("HOSTKIT_MAIL_HOST", tc.mail)
			t.Setenv("HOSTKIT_WEBMAIL_HOST", tc.webmail)
			t.Setenv("HOSTKIT_PANEL_HOST", "panel.example.test")
			t.Setenv("WEBAUTHN_RPID", "")
			got, err := Webmail()
			if got != tc.want || (err != nil) != tc.invalid {
				t.Fatalf("Webmail() = %q, %v; want %q, invalid=%v", got, err, tc.want, tc.invalid)
			}
		})
	}
}

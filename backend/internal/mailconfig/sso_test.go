package mailconfig

import "testing"

func TestWebmailSSOHelpers(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "webmail.example.test")
	t.Setenv("HOSTKIT_PANEL_HOST", "panel.example.test")
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", "short")
	if SSOConfigured() || MasterPassword() == "" {
		t.Fatal("accepted a short SSO secret or failed to derive a master password")
	}
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", "0123456789abcdef0123456789abcdef")
	if !SSOConfigured() {
		t.Fatal("rejected a valid SSO secret")
	}
	if RoundcubeSSOURL() != "https://webmail.example.test/hostkit-sso.php" {
		t.Fatalf("SSO URL = %q", RoundcubeSSOURL())
	}
	if PrefillLoginURL("hello@example.test") != "https://webmail.example.test/?_user=hello%40example.test" {
		t.Fatalf("prefill URL = %q", PrefillLoginURL("hello@example.test"))
	}
	first := MasterPassword()
	t.Setenv("HOSTKIT_WEBMAIL_SSO_SECRET", "0123456789abcdef0123456789abcdee")
	if MasterPassword() == first || len(first) != 64 {
		t.Fatal("master password derivation is unstable or too short")
	}
}

package actions

import (
	"strings"
	"testing"
)

func TestValidateHostname(t *testing.T) {
	label := strings.Repeat("a", 63)
	for _, host := range []string{"example.com", "1.xn--bcher-kva.example", label + "." + label + "." + label + "." + strings.Repeat("b", 61)} {
		if err := validateHostname(host); err != nil {
			t.Errorf("valid hostname %q: %v", host, err)
		}
	}
	for _, host := range []string{
		"", "localhost", "Example.com", "*.example.com", "a..com", "-a.com", "a-.com", "a.com.",
		"a.com\nextra", "a.com\r", "a.com ", "a.com:80", "a'.com", "a\".com", "a{.com", "a\x00.com", "é.com",
		strings.Repeat("a", 64) + ".com", label + "." + label + "." + label + "." + strings.Repeat("b", 62),
	} {
		if err := validateHostname(host); err == nil {
			t.Errorf("accepted hostname %q", host)
		}
	}
}

func TestValidateComposeTenantPath(t *testing.T) {
	for _, user := range []string{"../client", "/client", "client\nroot", "client:name", "client name", ""} {
		if err := validateLinuxUser(user); err == nil {
			t.Errorf("accepted invalid tenant path segment %q", user)
		}
	}
	if err := validateLinuxUser("t0000000000000001"); err != nil {
		t.Fatal(err)
	}
}

func TestValidateMailHostname(t *testing.T) {
	for _, address := range []string{"@example.com", "user@xn--bcher-kva.example"} {
		if err := validateMailHostname(address); err != nil {
			t.Errorf("%q: %v", address, err)
		}
	}
	for _, address := range []string{"user", "user@EXAMPLE.com", "user@localhost", "user@example.com\n", "user@*.example.com"} {
		if err := validateMailHostname(address); err == nil {
			t.Errorf("accepted invalid mail address %q", address)
		}
	}
}

package api

import "testing"

func TestBrandingSanitization(t *testing.T) {
	if _, err := validateHTTPSURL("javascript:alert(1)"); err == nil {
		t.Fatal("accepted javascript URL")
	}
	if _, err := validateHTTPSURL("data:text/html,hi"); err == nil {
		t.Fatal("accepted data URL")
	}
	if _, err := validateHTTPSURL("http://cdn.example.test/logo.png"); err == nil {
		t.Fatal("accepted http URL")
	}
	got, err := validateHTTPSURL("https://cdn.example.test/logo.png")
	if err != nil || got != "https://cdn.example.test/logo.png" {
		t.Fatalf("https logo: %q %v", got, err)
	}
	if _, err := validatePrimaryColor("#gg0000"); err == nil {
		t.Fatal("accepted invalid hex")
	}
	if _, err := validatePrimaryColor("4434A9"); err == nil {
		t.Fatal("accepted hex without hash")
	}
	color, err := validatePrimaryColor("#aabbcc")
	if err != nil || color != "#AABBCC" {
		t.Fatalf("normalized color %q %v", color, err)
	}
	if _, err := normalizeCustomDomain("javascript:alert(1)"); err == nil {
		t.Fatal("accepted invalid hostname")
	}
	host, err := normalizeCustomDomain("Panel.Example.Test")
	if err != nil || host != "panel.example.test" {
		t.Fatalf("normalized domain %q %v", host, err)
	}
	if requestHostname("Panel.Example.Test:8443") != "panel.example.test" {
		t.Fatal("host header was not normalized")
	}
}

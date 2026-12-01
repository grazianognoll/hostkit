package repository

import (
	"strings"
	"testing"
)

func TestDomainRedirectValidation(t *testing.T) {
	valid := DomainRedirect{From: "/old-page.v2", To: "https://example.net:8443/new?q=a%20b&x=y#details", Code: 302}
	if err := (DomainRouting{Canonical: "www", Redirects: []DomainRedirect{valid}}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []DomainRedirect{
		{From: "//example.com", To: valid.To, Code: 301},
		{From: "/../admin", To: valid.To, Code: 301},
		{From: "/" + strings.Repeat("a", 512), To: valid.To, Code: 301},
		{From: "/a%0ab", To: valid.To, Code: 301},
		{From: "/a`)", To: valid.To, Code: 301},
		{From: "/a\nb", To: valid.To, Code: 301},
		{From: "/a", To: "//example.net", Code: 301},
		{From: "/a", To: "javascript:alert(1)", Code: 301},
		{From: "/a", To: "https://user@example.net", Code: 301},
		{From: "/a", To: "https://example.net:65536", Code: 301},
		{From: "/a", To: "https://example..net/", Code: 301},
		{From: "/a", To: "https://example.net/%0d%0aInjected:yes", Code: 301},
		{From: "/a", To: "https://example.net/\r\nInjected:yes", Code: 301},
		{From: "/a", To: "https://example.net/\\admin", Code: 301},
		{From: "/a", To: "https://example.net/${1}", Code: 301},
		{From: "/a", To: "https://example.net/\"", Code: 301},
		{From: "/a", To: valid.To, Code: 307},
	} {
		if err := (DomainRouting{Redirects: []DomainRedirect{bad}}).Validate(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if err := (DomainRouting{Redirects: []DomainRedirect{valid, valid}}).Validate(); err == nil {
		t.Error("accepted duplicate paths")
	}
}

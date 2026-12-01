package api

import (
	"strings"
	"testing"
)

func TestNormalizeHostname(t *testing.T) {
	label := strings.Repeat("a", 63)
	maxLength := strings.Join([]string{label, label, label, strings.Repeat("b", 61)}, ".")
	for _, tc := range []struct{ input, want string }{
		{"ExAmPle.COM", "example.com"},
		{"1.XN--BCHER-KVA.example", "1.xn--bcher-kva.example"},
		{maxLength, maxLength},
		{"", ""}, {"localhost", ""}, {"*.com", ""}, {"a..com", ""},
		{"-a.com", ""}, {"a-.com", ""}, {"a.com.", ""}, {"a.com\nextra", ""}, {"a.com\r", ""},
		{" a.com", ""}, {"a.com ", ""}, {"a.com:80", ""}, {"a'.com", ""}, {"a\".com", ""},
		{"a{.com", ""}, {"a\x00.com", ""}, {"é.com", ""}, {"K.com", ""},
		{strings.Repeat("a", 64) + ".com", ""}, {maxLength + "b", ""},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := normalizeHostname(tc.input)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("normalized = %q, want %q, err = %v", got, tc.want, err)
			}
		})
	}
}

func TestForwardingHostnames(t *testing.T) {
	if got := normalizeForwardSource("Alice@EXAMPLE.COM"); got != "Alice@example.com" {
		t.Fatalf("normalized source = %q", got)
	}
	if err := validateForwardSource("@EXAMPLE.COM"); err != nil {
		t.Fatal(err)
	}
	if err := validateForwardDestination("alice@EXAMPLE.COM, bob@xn--bcher-kva.example"); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"alice@localhost", "alice@example.com\n", "alice@example.com ", "alice@*.example.com", "alice@example.com:123"} {
		if validateForwardSource(address) == nil || validateForwardDestination(address) == nil {
			t.Errorf("accepted invalid forwarding address %q", address)
		}
	}
}

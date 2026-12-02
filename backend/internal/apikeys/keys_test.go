package apikeys

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestCredentialFormatAndDigest(t *testing.T) {
	pepper := bytes.Repeat([]byte{42}, 32)
	token, prefix, secret := Generate()
	p, decoded, ok := Parse(token)
	if !ok || p != prefix || len(p) != 10 || len(secret) != 32 || !bytes.Equal(secret, decoded) {
		t.Fatal("generated credential did not round trip")
	}
	digest := Digest(pepper, secret)
	if len(digest) != 32 || !Match(digest, Digest(pepper, decoded)) || Match(digest, Digest(pepper, []byte("different"))) ||
		Match(digest, Digest(bytes.Repeat([]byte{43}, 32), secret)) {
		t.Fatal("digest did not bind pepper and secret")
	}
	for _, malformed := range []string{token + "=", " " + token, token[:len(token)-1], "hk_test_" + token[8:],
		"hk_live_" + strings.ToUpper(prefix) + "_" + token[19:], "hk_live_aaaaaaaaaa_" + strings.Repeat("/", 43)} {
		if _, _, ok := Parse(malformed); ok {
			t.Fatal("accepted malformed credential")
		}
	}
}

func TestScopesAndCIDRs(t *testing.T) {
	enabled := func(feature string) bool { return feature == "mysql" }
	for _, tc := range []struct {
		scopes []string
		admin  bool
		want   []string
	}{
		{[]string{Read, Deploy, Read}, false, []string{Deploy, Read}},
		{[]string{Deploy}, false, []string{Deploy}},
		{[]string{DatabasesWrite}, false, []string{DatabasesWrite}},
		{[]string{MailWrite}, false, nil},
		{[]string{DNSWrite}, false, []string{DNSWrite}},
		{[]string{"read ", "READ"}, false, nil},
		{[]string{AdminRead}, false, nil},
		{[]string{AdminRead, AdminWrite}, true, []string{AdminRead, AdminWrite}},
		{[]string{AdminRead, Read}, true, nil},
		{nil, false, nil},
	} {
		got, err := NormalizeScopes(tc.scopes, tc.admin, enabled)
		if (err == nil) != (tc.want != nil) || !slices.Equal(got, tc.want) {
			t.Errorf("scopes %v: got %v, %v", tc.scopes, got, err)
		}
	}
	cidrs, err := NormalizeCIDRs([]string{" 192.0.2.89/24 ", "192.0.2.0/24", "2001:db8::5/64"})
	if err != nil || !slices.Equal(cidrs, []string{"192.0.2.0/24", "2001:db8::/64"}) {
		t.Fatalf("normalized CIDRs: %v, %v", cidrs, err)
	}
	for _, value := range []string{"192.0.2.255", "2001:db8::2", "::ffff:192.0.2.4"} {
		if !AllowsIP(cidrs, value) {
			t.Errorf("blocked allowed IP %s", value)
		}
	}
	for _, value := range []string{"192.0.3.1", "x", ""} {
		if AllowsIP(cidrs, value) {
			t.Errorf("accepted disallowed IP %s", value)
		}
	}
	for _, value := range []string{"192.0.2.1", "fe80::1%en0/64", "::ffff:192.0.2.1/120", "0.1.2.3/33"} {
		if _, err := NormalizeCIDRs([]string{value}); err == nil {
			t.Errorf("accepted invalid CIDR %s", value)
		}
	}
}

func TestPepperConfiguration(t *testing.T) {
	for _, variable := range []string{"HOSTKIT_API_KEY_PEPPER", "HOSTKIT_SECRET_KEY", "HOSTKIT_DEV_MODE",
		"HOSTKIT_API_KEY_MAX_ACTIVE", "HOSTKIT_API_KEY_MAX_RATE_PER_MINUTE", "HOSTKIT_API_KEY_ALLOW_NON_EXPIRING"} {
		t.Setenv(variable, "")
	}
	cfg, err := ConfigFromEnv()
	if err != nil || len(cfg.Pepper) != 0 {
		t.Fatal("missing production pepper must disable API keys")
	}
	t.Setenv("HOSTKIT_SECRET_KEY", strings.Repeat("a", 64))
	first, err := ConfigFromEnv()
	second, _ := ConfigFromEnv()
	if err != nil || len(first.Pepper) != 32 || !bytes.Equal(first.Pepper, second.Pepper) {
		t.Fatal("fallback pepper derivation is not stable")
	}
	t.Setenv("HOSTKIT_API_KEY_PEPPER", strings.Repeat("b", 32))
	t.Setenv("HOSTKIT_API_KEY_MAX_ACTIVE", "25")
	t.Setenv("HOSTKIT_API_KEY_ALLOW_NON_EXPIRING", "1")
	cfg, err = ConfigFromEnv()
	if err != nil || !bytes.Equal(cfg.Pepper, []byte(strings.Repeat("b", 32))) || cfg.MaxActive != 25 || !cfg.AllowNonExpiring {
		t.Fatal("explicit configuration was not applied")
	}
	t.Setenv("HOSTKIT_API_KEY_PEPPER", "invalid")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("accepted invalid explicit pepper")
	}
}

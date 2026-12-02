package gitdeploy

import (
	"context"
	"net/netip"
	"testing"
)

type resolverFunc func(context.Context, string, string) ([]netip.Addr, error)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return f(ctx, network, host)
}

func TestPinRejectsEveryDeniedAnswer(t *testing.T) {
	allowed := netip.MustParseAddr("8.8.8.8")
	for _, raw := range []string{"0.0.0.0", "10.0.0.1", "127.0.0.1", "100.100.100.200", "169.254.169.254", "172.16.1.2",
		"192.168.1.1", "192.0.2.1", "198.18.0.1", "224.0.0.1", "255.255.255.255", "::", "::1", "fc00::1", "fd00:ec2::254", "fe80::1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "::ffff:100.64.0.1", "64:ff9b::a9fe:a9fe", "2002:a9fe:a9fe::1", "2001:db8::1", "1.1.1.1"} {
		t.Run(raw, func(t *testing.T) {
			resolve := resolverFunc(func(_ context.Context, network, host string) ([]netip.Addr, error) {
				if network != "ip" || host != "git.example.com." {
					t.Fatalf("unexpected DNS query %s %s", network, host)
				}
				return []netip.Addr{allowed, netip.MustParseAddr(raw)}, nil
			})
			if _, err := Pin(t.Context(), resolve, "git.example.com", []netip.Prefix{netip.MustParsePrefix("1.1.1.1/32")}); err == nil {
				t.Fatal("mixed public/denied answers accepted")
			}
		})
	}
}

func TestPinRechecksDNSAndReturnsNumericAddress(t *testing.T) {
	answers := [][]netip.Addr{
		{netip.MustParseAddr("::ffff:8.8.8.8"), netip.MustParseAddr("2606:4700:4700::1111")},
		{netip.MustParseAddr("127.0.0.1")},
	}
	resolve := resolverFunc(func(context.Context, string, string) ([]netip.Addr, error) {
		next := answers[0]
		answers = answers[1:]
		return next, nil
	})
	if target, err := Pin(t.Context(), resolve, "git.example.com", nil); err != nil || target.String() != "8.8.8.8" {
		t.Fatalf("expected pinned IPv4 address, got %s, %v", target, err)
	}
	if _, err := Pin(t.Context(), resolve, "git.example.com", nil); err == nil {
		t.Fatal("rebound address accepted")
	}
}

func TestGitSourceValidation(t *testing.T) {
	for _, tc := range []struct {
		url, ref, subdir string
		allowed          bool
	}{
		{"https://git.example.com/org/repo.git", "main", "dir/nested", true},
		{"git@git.example.com:org/repo.git", "refs/tags/test", "", true},
		{"ssh://git@git.example.com/org/repo.git", "abcd1234", ".", true},
		{"https://alice:password@git.example.com/org/repo.git", "main", "", false},
		{"ssh://root@git.example.com/org/repo.git", "main", "", false},
		{"ssh://git@git.example.com:2222/org/repo.git", "main", "", false},
		{"https://127.0.0.1/org/repo.git", "main", "", false},
		{"https://git.example.com/org/repo.git?token=x", "main", "", false},
		{"https://git.example.com/org/%2e%2e/repo.git", "main", "", false},
		{"file:///tmp/repo", "main", "", false},
		{"git://git.example.com/org/repo.git", "main", "", false},
		{"ext::touch tmp", "main", "", false},
		{"https://git.example.com/org/repo.git", "--upload-pack", "", false},
		{"https://git.example.com/org/repo.git", "main", "../outside", false},
		{"https://git.example.com/org/repo.git", "refs/heads/--main", "", false},
	} {
		source := GitSource{Type: "git", URL: tc.url, Ref: tc.ref, Subdir: tc.subdir}
		if source.Normalize() != tc.allowed {
			t.Errorf("unexpected result for %+v", tc)
		}
	}
}

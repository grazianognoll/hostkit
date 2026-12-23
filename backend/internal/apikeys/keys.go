package apikeys

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	Read                   = "read"
	SitesWrite             = "sites:write"
	Deploy                 = "deploy"
	DatabasesWrite         = "databases:write"
	MailWrite              = "mail:write"
	DNSWrite               = "dns:write"
	BackupsWrite           = "backups:write"
	BillingRead            = "billing:read"
	NotificationsWrite     = "notifications:write"
	AdminRead              = "admin:read"
	AdminWrite             = "admin:write"
	ResellerRead           = "reseller:read"
	ResellerCustomersWrite = "reseller:customers:write"
	ResellerPlansWrite     = "reseller:plans:write"
	DefaultRate            = 60
)

type scope struct {
	admin    bool
	reseller bool
	feature  string
}

var scopes = map[string]scope{
	Read: {}, SitesWrite: {}, Deploy: {}, DatabasesWrite: {feature: "mysql"},
	MailWrite: {feature: "mailcow"}, DNSWrite: {},
	BackupsWrite: {}, BillingRead: {}, NotificationsWrite: {},
	AdminRead: {admin: true}, AdminWrite: {admin: true},
	ResellerRead: {reseller: true}, ResellerCustomersWrite: {reseller: true}, ResellerPlansWrite: {reseller: true},
}

func NormalizeScopes(input []string, admin bool, entitled func(string) bool) ([]string, error) {
	return NormalizeScopesForRole(input, admin, false, entitled)
}

func NormalizeScopesForRole(input []string, admin, reseller bool, entitled func(string) bool) ([]string, error) {
	if admin && reseller {
		return nil, errors.New("invalid scope list")
	}
	if len(input) == 0 || len(input) > len(scopes) {
		return nil, errors.New("invalid scope list")
	}
	for _, name := range input {
		spec, ok := scopes[name]
		if !ok || spec.admin != admin || spec.reseller != reseller || (spec.feature != "" && !entitled(spec.feature)) {
			return nil, errors.New("scope unavailable")
		}
	}
	result := slices.Clone(input)
	slices.Sort(result)
	return slices.Compact(result), nil
}

func NormalizeCIDRs(input []string) ([]string, error) {
	if len(input) > 32 {
		return nil, errors.New("at most 32 CIDRs are allowed")
	}
	result := make([]string, 0, len(input))
	for _, raw := range input {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil || prefix.Addr().Is4In6() {
			return nil, errors.New("invalid CIDR")
		}
		result = append(result, prefix.Masked().String())
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

func AllowsIP(cidrs []string, raw string) bool {
	if len(cidrs) == 0 {
		return true
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return false
	}
	for _, cidr := range cidrs {
		prefix, err := netip.ParsePrefix(cidr)
		if err == nil && prefix.Contains(ip.Unmap()) {
			return true
		}
	}
	return false
}

var prefixPattern = regexp.MustCompile("^[a-z2-7]{10}$")

func Generate() (token, prefix string, secret []byte) {
	var id [7]byte
	rand.Read(id[:])
	prefix = strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(id[:])[:10])
	secret = make([]byte, 32)
	rand.Read(secret)
	return "hk_live_" + prefix + "_" + base64.RawURLEncoding.EncodeToString(secret), prefix, secret
}

func Parse(token string) (string, []byte, bool) {
	const marker = "hk_live_"
	const prefixEnd = len(marker) + 10
	if len(token) != prefixEnd+1+43 || !strings.HasPrefix(token, marker) || token[prefixEnd] != '_' {
		return "", nil, false
	}
	prefix := token[len(marker):prefixEnd]
	if !prefixPattern.MatchString(prefix) {
		return "", nil, false
	}
	encoded := token[prefixEnd+1:]
	secret, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(secret) != 32 {
		return "", nil, false
	}
	return prefix, secret, true
}

func Digest(pepper, secret []byte) []byte {
	mac := hmac.New(sha256.New, pepper)
	mac.Write(secret)
	return mac.Sum(nil)
}

func Match(expected, actual []byte) bool {
	return hmac.Equal(expected, actual)
}

type Config struct {
	Pepper             []byte
	MaxRate, MaxActive int
	AllowNonExpiring   bool
}

// ConfigFromEnv leaves the feature disabled if production has no persistent pepper.
func ConfigFromEnv() (Config, error) {
	cfg := Config{MaxRate: 300, MaxActive: 20, AllowNonExpiring: os.Getenv("HOSTKIT_API_KEY_ALLOW_NON_EXPIRING") == "1"}
	switch {
	case os.Getenv("HOSTKIT_API_KEY_PEPPER") != "":
		cfg.Pepper = []byte(os.Getenv("HOSTKIT_API_KEY_PEPPER"))
		if len(cfg.Pepper) < 32 {
			return Config{}, errors.New("HOSTKIT_API_KEY_PEPPER must be at least 32 bytes")
		}
	case os.Getenv("HOSTKIT_SECRET_KEY") != "":
		var err error
		cfg.Pepper, err = hkdf.Key(sha256.New, []byte(os.Getenv("HOSTKIT_SECRET_KEY")), nil, "hostkit/api-keys/pepper/v1", 32)
		if err != nil {
			return Config{}, err
		}
	case os.Getenv("HOSTKIT_DEV_MODE") == "1":
		cfg.Pepper = make([]byte, 32)
		rand.Read(cfg.Pepper)
	}
	for name, setting := range map[string]struct {
		value    *int
		min, max int
	}{
		"HOSTKIT_API_KEY_MAX_RATE_PER_MINUTE": {&cfg.MaxRate, DefaultRate, 10000},
		"HOSTKIT_API_KEY_MAX_ACTIVE":          {&cfg.MaxActive, 1, 1000},
	} {
		if raw := os.Getenv(name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < setting.min || n > setting.max {
				return Config{}, errors.New("invalid " + name)
			}
			*setting.value = n
		}
	}
	return cfg, nil
}

func AvailableScopes(admin bool, allowed func(string) bool) []string {
	return AvailableScopesForRole(admin, false, allowed)
}

func AvailableScopesForRole(admin, reseller bool, allowed func(string) bool) []string {
	names := make([]string, 0, len(scopes))
	for name, spec := range scopes {
		if spec.admin == admin && spec.reseller == reseller && allowed(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

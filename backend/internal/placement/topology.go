package placement

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
)

type BackupTarget struct {
	Kind      string `json:"kind,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Prefix    string `json:"prefix,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	Region    string `json:"region,omitempty"`
	Path      string `json:"path,omitempty"`
	AccessKey string `json:"access_key,omitempty"`
	SecretKey string `json:"secret_key,omitempty"`
}

func ValidatePublicIPv4(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil || !addr.Is4() || addr.Zone() != "" || addr.IsUnspecified() {
		return "", fmt.Errorf("public_ipv4 must be a valid IPv4 address")
	}
	return addr.String(), nil
}

func ValidatePublicIPv6(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil || !addr.Is6() || addr.Is4In6() || addr.Zone() != "" || addr.IsUnspecified() {
		return "", fmt.Errorf("public_ipv6 must be a valid IPv6 address")
	}
	return addr.String(), nil
}

func ValidateIngressEndpoint(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, " \t\r\n") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("ingress_endpoint must be a URL or hostname")
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
			return "", fmt.Errorf("ingress_endpoint must be an http or https URL")
		}
		return strings.TrimRight(parsed.String(), "/"), nil
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if ip.Zone() != "" || ip.IsUnspecified() {
			return "", fmt.Errorf("ingress_endpoint must be a URL or hostname")
		}
		return raw, nil
	}
	if len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return "", fmt.Errorf("ingress_endpoint must be a URL or hostname")
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return "", fmt.Errorf("ingress_endpoint must be a URL or hostname")
		}
		for i, r := range label {
			if r > 127 || !(r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') || (r == '-' && (i == 0 || i == len(label)-1)) {
				return "", fmt.Errorf("ingress_endpoint must be a URL or hostname")
			}
		}
	}
	return raw, nil
}

func ParseBackupTarget(raw string) (BackupTarget, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return BackupTarget{}, nil
	}
	var target BackupTarget
	if err := json.Unmarshal([]byte(raw), &target); err != nil {
		return BackupTarget{}, fmt.Errorf("backup_target must be a JSON object")
	}
	return NormalizeBackupTarget(target)
}

func NormalizeBackupTarget(target BackupTarget) (BackupTarget, error) {
	target.Kind = strings.ToLower(strings.TrimSpace(target.Kind))
	target.Bucket = strings.TrimSpace(target.Bucket)
	target.Prefix = strings.Trim(strings.TrimSpace(target.Prefix), "/")
	target.Endpoint = strings.TrimSpace(target.Endpoint)
	target.Region = strings.TrimSpace(target.Region)
	target.Path = strings.TrimSpace(target.Path)
	switch target.Kind {
	case "", "local", "s3":
	default:
		return BackupTarget{}, fmt.Errorf("backup_target.kind must be local or s3")
	}
	if target.Kind == "s3" && target.Bucket == "" {
		return BackupTarget{}, fmt.Errorf("backup_target.bucket is required for s3")
	}
	if target.Kind == "local" && target.Path == "" {
		return BackupTarget{}, fmt.Errorf("backup_target.path is required for local targets")
	}
	if target.Endpoint != "" {
		if _, err := ValidateIngressEndpoint(target.Endpoint); err != nil {
			return BackupTarget{}, fmt.Errorf("backup_target.endpoint must be a URL")
		}
	}
	return target, nil
}

func PublicBackupTarget(target BackupTarget) map[string]any {
	configured := target.Kind != "" || target.Bucket != "" || target.Path != "" || target.AccessKey != "" || target.SecretKey != ""
	return map[string]any{
		"kind":                     target.Kind,
		"bucket":                   target.Bucket,
		"prefix":                   target.Prefix,
		"endpoint":                 target.Endpoint,
		"region":                   target.Region,
		"path":                     target.Path,
		"access_key_configured":    target.AccessKey != "",
		"secret_key_configured":    target.SecretKey != "",
		"backup_target_configured": configured,
	}
}

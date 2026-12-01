package repository

import (
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var ErrDomainClaimConflict = errors.New("hostname already claimed")

type DomainRouting struct {
	Canonical  string           `json:"canonical"`
	ForceHTTPS *bool            `json:"force_https"`
	Redirects  []DomainRedirect `json:"redirects"`
}

type DomainRedirect struct {
	From string `json:"from"`
	To   string `json:"to"`
	Code int    `json:"code"`
}

var redirectPath = regexp.MustCompile(`^/[a-zA-Z0-9_~./-]*$`)
var redirectAuthority = regexp.MustCompile(`^(?:[a-zA-Z0-9.-]+|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?$`)

func (r DomainRouting) Validate() error {
	if r.Canonical != "" && r.Canonical != "apex" && r.Canonical != "www" {
		return errors.New("invalid canonical host setting")
	}
	if len(r.Redirects) > 32 {
		return errors.New("at most 32 redirects are allowed")
	}
	seen := make(map[string]bool, len(r.Redirects))
	for _, rule := range r.Redirects {
		if len(rule.From) > 512 || !redirectPath.MatchString(rule.From) || strings.Contains(rule.From, "//") ||
			strings.Contains("/"+strings.Trim(rule.From, "/")+"/", "/../") ||
			strings.Contains("/"+strings.Trim(rule.From, "/")+"/", "/./") || seen[rule.From] {
			return errors.New("invalid or duplicate redirect path")
		}
		seen[rule.From] = true
		if rule.Code != 301 && rule.Code != 302 {
			return errors.New("redirect status must be 301 or 302")
		}
		if len(rule.To) > 2048 || strings.ContainsAny(rule.To, "\\$`\"<>^{}|") || strings.IndexFunc(rule.To, func(r rune) bool { return r <= 32 || r >= 127 }) >= 0 {
			return errors.New("invalid redirect URL")
		}
		decoded, err := url.PathUnescape(rule.To)
		if err != nil || strings.IndexFunc(decoded, func(r rune) bool { return r < 32 || r == 127 || r == '\\' }) >= 0 {
			return errors.New("invalid redirect URL escape")
		}
		target, err := url.Parse(rule.To)
		if err != nil || (target.Scheme != "https" && target.Scheme != "http") ||
			target.User != nil || !validRedirectAuthority(target) {
			return errors.New("redirect destination must be an absolute HTTP or HTTPS URL")
		}
	}
	return nil
}

func (d *Domain) DecodeRouting(err error) error {
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(d.Routing), &d.Settings)
}

func validRedirectAuthority(target *url.URL) bool {
	if !redirectAuthority.MatchString(target.Host) {
		return false
	}
	if port := target.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	hostname := target.Hostname()
	if addr, err := netip.ParseAddr(hostname); err == nil {
		return addr.Is6() == strings.HasPrefix(target.Host, "[")
	}
	if strings.HasPrefix(target.Host, "[") || len(hostname) > 253 {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(hostname, "."), ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
	}
	return true
}

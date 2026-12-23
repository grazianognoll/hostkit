package api

import (
	"errors"
	"net"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

var brandingColor = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
var brandingCurrency = regexp.MustCompile(`^[A-Z]{3}$`)

const defaultBrandName = "HostKit"
const defaultPrimaryColor = "#4434A9"

type publicBranding struct {
	ResellerID   string `json:"reseller_id"`
	BrandName    string `json:"brand_name"`
	LogoURL      string `json:"logo_url"`
	PrimaryColor string `json:"primary_color"`
	SupportEmail string `json:"support_email"`
	SupportURL   string `json:"support_url"`
	CustomDomain string `json:"custom_domain"`
}

func defaultPublicBranding() publicBranding {
	return publicBranding{BrandName: defaultBrandName, PrimaryColor: defaultPrimaryColor}
}

func normalizeCustomDomain(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	return normalizeHostname(host)
}

func validateHTTPSURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "data:") || strings.Contains(lower, "javascript:") {
		return "", errors.New("URL must use https")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("URL must use https")
	}
	if parsed.Hostname() == "" {
		return "", errors.New("URL must use https")
	}
	return parsed.String(), nil
}

func validatePrimaryColor(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if !brandingColor.MatchString(raw) {
		return "", errors.New("primary_color must be a #RRGGBB hex value")
	}
	return strings.ToUpper(raw), nil
}

func validateSupportEmail(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 254 || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", errors.New("invalid support email")
	}
	addr, err := mail.ParseAddress(raw)
	if err != nil || addr.Address != raw || !strings.Contains(raw, "@") {
		return "", errors.New("invalid support email")
	}
	return raw, nil
}

func validateBrandName(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 80 || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", errors.New("invalid brand name")
	}
	return raw, nil
}

func validateBillingMode(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "offline", nil
	}
	switch raw {
	case "offline", "stripe", "payment_gateway":
		return raw, nil
	default:
		return "", errors.New("billing_mode must be offline, stripe, or payment_gateway")
	}
}

func validateWholesaleCurrency(raw string) (string, error) {
	raw = strings.ToUpper(strings.TrimSpace(raw))
	if raw == "" {
		return "USD", nil
	}
	if !brandingCurrency.MatchString(raw) {
		return "", errors.New("wholesale_currency must be a 3-letter code")
	}
	return raw, nil
}

func requestHostname(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

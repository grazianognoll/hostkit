package mailconfig

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
)

const (
	SSOMasterUser     = "hostkit-webmail"
	ssoMasterPurpose  = "hostkit-webmail-master-v1"
	ssoSecretMinBytes = 32
)

func SSOSecret() string {
	return strings.TrimSpace(os.Getenv("HOSTKIT_WEBMAIL_SSO_SECRET"))
}

func SSOConfigured() bool {
	secret := SSOSecret()
	return len(secret) >= ssoSecretMinBytes && !strings.ContainsAny(secret, " \t\r\n")
}

func MasterPassword() string {
	secret := SSOSecret()
	if secret == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(ssoMasterPurpose))
	return hex.EncodeToString(mac.Sum(nil))
}

func RoundcubeSSOURL() string {
	base := WebmailURL()
	if Backend() != "docker-mailserver" || base == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/hostkit-sso.php"
}

func PrefillLoginURL(mailbox string) string {
	base := WebmailURL()
	if base == "" {
		return ""
	}
	if Backend() == "docker-mailserver" && mailbox != "" {
		return base + "/?_user=" + url.QueryEscape(mailbox)
	}
	return base
}

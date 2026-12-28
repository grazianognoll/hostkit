package panelsettings

import "strings"

const (
	RequireAdminMFA      = "REQUIRE_ADMIN_MFA"
	PanelHost            = "HOSTKIT_PANEL_HOST"
	PublicDomain         = "HOSTKIT_PUBLIC_DOMAIN"
	PublicURL            = "HOSTKIT_PUBLIC_URL"
	ACMEEmail            = "HOSTKIT_ACME_EMAIL"
	Timezone             = "HOSTKIT_TIMEZONE"
	SMTPHost             = "HOSTKIT_SMTP_HOST"
	SMTPPort             = "HOSTKIT_SMTP_PORT"
	SMTPUsername         = "HOSTKIT_SMTP_USERNAME"
	SMTPPassword         = "HOSTKIT_SMTP_PASSWORD"
	SMTPFrom             = "HOSTKIT_SMTP_FROM"
	MailHost             = "HOSTKIT_MAIL_HOST"
	WebmailHost          = "HOSTKIT_WEBMAIL_HOST"
	MailBackend          = "HOSTKIT_MAIL_BACKEND"
	CloudflareToken      = "HOSTKIT_CLOUDFLARE_TOKEN"
	BillingProvider      = "BILLING_PROVIDER"
	StripeSecret         = "STRIPE_SECRET_KEY"
	StripeWebhook        = "STRIPE_WEBHOOK_SECRET"
	StripeConnectWebhook = "HOSTKIT_STRIPE_CONNECT_WEBHOOK_SECRET"
	StripePublishable    = "STRIPE_PUBLISHABLE_KEY"
	StripeSuccessURL     = "STRIPE_SUCCESS_URL"
	StripeCancelURL      = "STRIPE_CANCEL_URL"
	BackupS3Endpoint     = "BACKUP_S3_ENDPOINT"
	BackupS3Bucket       = "BACKUP_S3_BUCKET"
	BackupS3Region       = "BACKUP_S3_REGION"
	BackupS3AccessKey    = "BACKUP_S3_ACCESS_KEY"
	BackupS3SecretKey    = "BACKUP_S3_SECRET_KEY"
	BackupS3Prefix       = "BACKUP_S3_PREFIX"
	SignupEnabled        = "HOSTKIT_SIGNUP_ENABLED"
	SignupPlans          = "HOSTKIT_SIGNUP_PLANS"
	SignupDefaultPlan    = "HOSTKIT_SIGNUP_DEFAULT_PLAN"
	SignupRequireStripe  = "HOSTKIT_SIGNUP_REQUIRE_STRIPE"
	SignupAllowFree      = "HOSTKIT_SIGNUP_ALLOW_FREE"
	DefaultMaxSites      = "HOSTKIT_DEFAULT_MAX_SITES"
	DefaultMaxDiskMB     = "HOSTKIT_DEFAULT_MAX_DISK_MB"
)

var secretKeys = map[string]bool{
	SMTPPassword:         true,
	CloudflareToken:      true,
	StripeSecret:         true,
	StripeWebhook:        true,
	StripeConnectWebhook: true,
	BackupS3AccessKey:    true,
	BackupS3SecretKey:    true,
}

var knownKeys = []string{
	RequireAdminMFA, PanelHost, PublicDomain, PublicURL, ACMEEmail, Timezone,
	SMTPHost, SMTPPort, SMTPUsername, SMTPPassword, SMTPFrom,
	MailHost, WebmailHost, MailBackend, CloudflareToken,
	BillingProvider, StripeSecret, StripeWebhook, StripeConnectWebhook, StripePublishable, StripeSuccessURL, StripeCancelURL,
	BackupS3Endpoint, BackupS3Bucket, BackupS3Region, BackupS3AccessKey, BackupS3SecretKey, BackupS3Prefix,
	SignupEnabled, SignupPlans, SignupDefaultPlan, SignupRequireStripe, SignupAllowFree,
	DefaultMaxSites, DefaultMaxDiskMB,
}

func Known(key string) bool {
	for _, item := range knownKeys {
		if item == key {
			return true
		}
	}
	return false
}

func Secret(key string) bool { return secretKeys[key] }

func Keys() []string { return append([]string(nil), knownKeys...) }

func Mask(value string) string {
	if value == "" {
		return ""
	}
	return "••••"
}

func NormalizeBool(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return "1"
	default:
		return "0"
	}
}

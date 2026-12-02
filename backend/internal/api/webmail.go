package api

import (
	"github.com/emanuele/hostkit/backend/internal/mailconfig"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type mailDomainResponse struct {
	repository.MailcowDomain
	WebmailURL string `json:"webmail_url,omitempty"`
}

func withWebmail(domain repository.MailcowDomain) mailDomainResponse {
	return mailDomainResponse{MailcowDomain: domain, WebmailURL: mailconfig.WebmailURL()}
}

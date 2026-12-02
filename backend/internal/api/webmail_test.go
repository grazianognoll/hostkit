package api

import (
	"fmt"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

func TestWebmailDomainViewsAreTenantScoped(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_BACKEND", "docker-mailserver")
	t.Setenv("HOSTKIT_WEBMAIL_HOST", "webmail.example.test")
	t.Setenv("HOSTKIT_MAIL_HOST", "mail.example.test")
	f := setupAPIKeyTest(t, false)
	v1TestFeatures(t, f, *f.user.TenantID)
	_, key := f.issue(t, f.user, f.session, []string{apikeys.Read, apikeys.MailWrite, apikeys.SitesWrite}, 300, nil)
	for id, name := range map[int64]string{*f.user.TenantID: "owned.example.test", *f.other.TenantID: "foreign.example.test"} {
		if _, err := f.store.MailcowDomains().Create(t.Context(), repository.MailcowDomain{
			TenantID: id, DomainName: name, MailcowActive: true, DNSToken: "private-token",
		}); err != nil {
			t.Fatal(err)
		}
	}
	for name, out := range map[string]string{
		"REST": v1TestCall(f, GET, "/mail-domains", key, "", "").Body.String(),
		"MCP":  mcpRequest(f.handler, POST, key, "", mcpCall("get_mail_domains", "{}")).Body.String(),
	} {
		if !strings.Contains(out, "owned.example.test") || !strings.Contains(out, "webmail_url") ||
			!strings.Contains(out, "https://webmail.example.test") || strings.Contains(out, "foreign.example.test") ||
			strings.Contains(out, "private-token") {
			t.Errorf("%s returned %s", name, out)
		}
	}
	site, err := f.store.Sites().Create(t.Context(), repository.Site{TenantID: *f.user.TenantID, Name: "webmail-test", Runtime: "static"})
	if err != nil {
		t.Fatal(err)
	}
	claim := v1TestCall(f, POST, fmt.Sprintf("/sites/%d/domains", site.ID), key,
		`{"hostname":"WEBMAIL.example.test"}`, "")
	if claim.Code != 409 || !strings.Contains(claim.Body.String(), `"code":"conflict"`) {
		t.Fatalf("operator hostname claim response: %d %s", claim.Code, claim.Body)
	}

	t.Setenv("HOSTKIT_WEBMAIL_HOST", "")
	if out := v1TestCall(f, GET, "/mail-domains", key, "", ""); out.Code != 200 || strings.Contains(out.Body.String(), "webmail_url") {
		t.Fatalf("disabled webmail response: %d %s", out.Code, out.Body)
	}
}

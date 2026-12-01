package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/emanuele/hostkit/backend/internal/agentclient"
	"github.com/emanuele/hostkit/backend/internal/agenttest"
	"github.com/emanuele/hostkit/backend/internal/dnsprovider"
	"github.com/emanuele/hostkit/backend/internal/storage/repository"
)

type fakeMailDNS struct {
	txt, hosts []string
	err        error
}

func (f fakeMailDNS) LookupTXT(context.Context, string) ([]string, error)     { return f.txt, f.err }
func (f fakeMailDNS) LookupIPs(context.Context, string) ([]netip.Addr, error) { return nil, f.err }
func (f fakeMailDNS) LookupMailHost(context.Context, string, string) ([]string, error) {
	return f.hosts, f.err
}

func TestCheckMailDNS(t *testing.T) {
	spf := dnsprovider.Record{Type: "TXT", Name: "example.test", Content: "v=spf1 mx -all"}
	mx := dnsprovider.Record{Type: "MX", Name: "example.test", Content: "mail.example.net", Priority: 10}
	for _, tc := range []struct {
		name      string
		want      string
		record    dnsprovider.Record
		resolvers []domainResolver
	}{
		{"ignores unrelated TXT", "ok", spf, []domainResolver{fakeMailDNS{txt: []string{"v=spf1 mx -all", "unrelated"}}}},
		{"requires SPF", "missing", spf, []domainResolver{fakeMailDNS{txt: []string{"unrelated", " ; "}}}},
		{"duplicate SPF", "mismatch", spf, []domainResolver{fakeMailDNS{txt: []string{"v=spf1 mx -all", "v=spf1 ~all"}}}},
		{"checks every resolver", "mismatch", spf, []domainResolver{fakeMailDNS{txt: []string{"v=spf1 mx -all"}}, fakeMailDNS{err: errDNSNameMissing}}},
		{"nxdomain", "missing", mx, []domainResolver{fakeMailDNS{err: errDNSNameMissing}}},
		{"mx preference", "mismatch", mx, []domainResolver{fakeMailDNS{hosts: []string{"20 mail.example.net"}}}},
		{"mx matches", "ok", mx, []domainResolver{fakeMailDNS{hosts: []string{"10 mail.example.net"}}}},
		{"upstream failed", "mismatch", mx, []domainResolver{fakeMailDNS{err: errors.New("timeout")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if result := checkMailRecord(context.Background(), tc.resolvers, tc.record); result.Status != tc.want {
				t.Fatalf("got %+v, want %s", result, tc.want)
			}
		})
	}
}

func TestExpectedMailDNSAndEncryptedToken(t *testing.T) {
	t.Setenv("HOSTKIT_MAIL_SPF", "")
	t.Setenv("HOSTKIT_MAIL_DMARC_RUA", "dmarc@example.test")
	t.Setenv("HOSTKIT_MAIL_MTA_STS_ID", "20261201")
	t.Setenv("HOSTKIT_MAIL_TLS_RPT_RUA", "tls@example.test")
	records, err := expectedMailRecords("example.test", "mail.example.net", "dkim", "v=DKIM1;p=pubkey")
	if err != nil || len(records) != 8 || records[1].Content != "v=spf1 mx a:mail.example.net -all" ||
		records[3].Content != "v=DMARC1; p=quarantine; rua=mailto:dmarc@example.test" {
		t.Fatalf("unexpected expected records: %+v %v", records, err)
	}
	if _, err := expectedMailRecords("example.test", "mail.example.net", "evil.name", "v=DKIM1;p=pubkey"); err == nil {
		t.Fatal("accepted malicious selector")
	}
	server := &Server{cfg: Config{JobSecrets: jobTestKey(t)}}
	item := repository.MailcowDomain{TenantID: 1, DomainName: "example.test"}
	if err := server.setMailDNSSettings(&item, "cloudflare", "customer-secret-token"); err != nil {
		t.Fatal(err)
	}
	jsonDomain, _ := json.Marshal(item)
	if strings.Contains(string(jsonDomain), "Token") || strings.Contains(item.DNSToken, "customer-secret-token") {
		t.Fatal("DNS token not protected")
	}
	read, err := server.cfg.JobSecrets.Open(item.DNSToken, mailTokenAAD(item))
	if err != nil || string(read) != "customer-secret-token" {
		t.Fatal("could not read encrypted token")
	}
	item.TenantID++
	if _, err := server.cfg.JobSecrets.Open(item.DNSToken, mailTokenAAD(item)); err == nil {
		t.Fatal("token is not bound to tenant")
	}
}

func TestMailHealthReflectsFailedChecks(t *testing.T) {
	agent := agenttest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input agentclient.ExecuteRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Action != "mailcow_health" ||
			input.Tenant != "hostkit-mail-health" || r.Header.Get("X-Agent-Signature") == "" {
			t.Errorf("invalid mail health action: %+v %v", input, err)
		}
		_ = json.NewEncoder(w).Encode(agentclient.ExecuteResponse{Status: "ok", Output: `{"version":"2026-11","checks":{"containers":"ok","version":"ok","tcp:25":"refused","tcp:587":"ok","tcp:993":"ok"}}`})
	}))
	defer agent.Close()
	server := &Server{cfg: Config{AgentClient: agentclient.New(agent.URL, "key")}}
	server.checkMailHealth(context.Background())
	if h := server.currentMailHealth(); h.Status != "unhealthy" || h.Checks["tcp:25"] != "refused" {
		t.Fatalf("got %+v", h)
	}
	w := httptest.NewRecorder()
	server.handleMailHealth(w, httptest.NewRequest(http.MethodGet, "/healthz/mail", nil))
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "refused") {
		t.Fatalf("public health response %d %s", w.Code, w.Body.String())
	}
}

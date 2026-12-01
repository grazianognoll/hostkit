package actions

import (
	"regexp"
	"strings"
	"testing"
)

func TestSiteRoutesRequireVerifiedPairAndEscapeCompose(t *testing.T) {
	off := false
	apex, www := "example.com", "www.example.com"
	site := siteDeployment{ID: 7, Runtime: "node", Version: "22", Domains: []string{www, apex}, Routing: map[string]domainRouting{
		apex: {ForceHTTPS: &off, Redirects: []domainRedirect{{From: "/old.v2", To: "http://other.example/new#content", Code: 302}}},
		www:  {Canonical: "apex"},
	}}
	manifest, configs, err := renderSite(isolationTenant, site, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	labels := manifest.Services["site-7-web"].Labels
	base := "traefik.http."
	prefix := isolationTenant + "-site-7"
	if labels[base+"routers."+prefix+"-d0-http.entrypoints"] != "web" ||
		labels[base+"routers."+prefix+"-d0-http.middlewares"] != "hostkit-headers@file" ||
		labels[base+"routers."+prefix+"-d0.tls.certresolver"] != "hostkit" {
		t.Fatalf("force HTTPS off did not produce plain HTTP and HTTPS routers: %+v", labels)
	}
	redirect := base + "middlewares." + prefix + "-d1-canonical.redirectregex."
	if !strings.Contains(labels[redirect+"replacement"], "$${1}") || !strings.HasSuffix(labels[redirect+"regex"], "$$") {
		t.Fatalf("Compose interpolation was not escaped: %+v", labels)
	}
	expand := func(s string) string { return strings.ReplaceAll(s, "$$", "$") }
	pattern := regexp.MustCompile(expand(labels[redirect+"regex"]))
	source := "http://WWW.EXAMPLE.COM:80/path?q=x"
	if dest := pattern.ReplaceAllString(source, expand(labels[redirect+"replacement"])); dest != "https://example.com/path?q=x" {
		t.Fatalf("canonical redirect destination = %q", dest)
	}
	nodeRule := base + "middlewares." + prefix + "-d0-r0.redirectregex."
	if labels[nodeRule+"permanent"] != "false" || labels[nodeRule+"replacement"] != "http://other.example/new#content" ||
		labels[base+"routers."+prefix+"-d0-r0-http.rule"] != "Host(`example.com`) && Path(`/old.v2`) && Method(`GET`)" ||
		labels[base+"routers."+prefix+"-d0-r0-http-other.service"] != prefix+"-redirects" ||
		labels[nodeRedirectPortLabel(prefix)] != "8081" {
		t.Fatalf("custom redirect missing: %+v", labels)
	}
	found := false
	for path, config := range configs {
		if strings.HasSuffix(path, "redirects.json") {
			found = strings.Contains(config, `"host":"example.com","from":"/old.v2","to":"http://other.example/new#content","code":302`)
		}
	}
	if !found {
		t.Error("Node compatibility listener did not receive validated redirects")
	}

	site.Domains = []string{www}
	delete(site.Routing, apex)
	manifest, _, err = renderSite(isolationTenant, site, "20000", 1, 128, 64)
	if err != nil || manifest.Services["site-7-web"].Labels[redirect+"regex"] != "" {
		t.Fatalf("revoked canonical target still in configuration: %+v %v", manifest, err)
	}
	site.Routing[apex] = domainRouting{}
	if _, _, err := renderSite(isolationTenant, site, "20000", 1, 128, 64); err == nil {
		t.Error("accepted routing config for an unverified host")
	}
}

func TestNginxSiteRedirectValidationAndConfig(t *testing.T) {
	host := "example.com"
	site := siteDeployment{ID: 8, Runtime: "static", Domains: []string{host}, Routing: map[string]domainRouting{
		host: {Redirects: []domainRedirect{
			{From: "/old.v2", To: "https://other.example/next?x=1&y=2", Code: 301},
			{From: "/temporary", To: "https://other.example/new", Code: 302},
		}},
	}}
	_, configs, err := renderSite(isolationTenant, site, "20000", 1, 128, 64)
	if err != nil {
		t.Fatal(err)
	}
	for _, config := range configs {
		for _, part := range []string{`"~^example\\.com:/old\\.v2$" "https://other.example/next?x=1&y=2";`, "return 301 $hostkit_redirect_301", "return 302 $hostkit_redirect_302"} {
			if !strings.Contains(config, part) {
				t.Errorf("missing %q in %s", part, config)
			}
		}
	}
	for _, bad := range []domainRedirect{
		{From: "/\"){}", To: "https://other.example", Code: 301},
		{From: "/old", To: "https://other.example/\";return", Code: 301},
		{From: "/old", To: "https://other.example/%0d%0aX=yes", Code: 301},
		{From: "/old", To: "https://other.example/${USER}", Code: 301},
	} {
		site.Routing[host] = domainRouting{Redirects: []domainRedirect{bad}}
		if _, _, err := renderSite(isolationTenant, site, "20000", 1, 128, 64); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

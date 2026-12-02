package actions

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type domainRouting struct {
	Canonical  string           `json:"canonical"`
	ForceHTTPS *bool            `json:"force_https"`
	Redirects  []domainRedirect `json:"redirects"`
}

type domainRedirect struct {
	From string `json:"from"`
	To   string `json:"to"`
	Code int    `json:"code"`
}

var redirectPath = regexp.MustCompile(`^/[a-zA-Z0-9_~./-]*$`)
var redirectAuthority = regexp.MustCompile(`^(?:[a-zA-Z0-9.-]+|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?$`)

func (r domainRouting) Validate() error {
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

// applyDomainRoutes accepts settings only for hostnames in the verified set.
func applyDomainRoutes(labels map[string]string, service string, hosts []string, settings map[string]domainRouting, useRedirectMiddleware bool) error {
	for host, routing := range settings {
		if !slices.Contains(hosts, host) {
			return fmt.Errorf("routing for unverified hostname")
		}
		if err := routing.Validate(); err != nil {
			return err
		}
	}
	addRouter := func(name, rule, entrypoint, middleware string) {
		key := "traefik.http.routers." + name + "."
		labels[key+"rule"] = rule
		labels[key+"entrypoints"] = entrypoint
		labels[key+"service"] = service
		labels[key+"middlewares"] = middleware
		if entrypoint == "websecure" {
			labels[key+"tls.certresolver"] = "hostkit"
		}
	}
	addRedirect := func(name, expression, dest string, permanent bool) string {
		key := "traefik.http.middlewares." + name + ".redirectregex."
		// Compose expands dollar signs in label values.
		labels[key+"regex"] = strings.ReplaceAll(expression, "$", "$$")
		labels[key+"replacement"] = strings.ReplaceAll(dest, "$", "$$")
		labels[key+"permanent"] = fmt.Sprint(permanent)
		return name + ",hostkit-headers@file"
	}
	for i, host := range hosts {
		name := fmt.Sprintf("%s-d%d", service, i)
		hostRule := "Host(`" + host + "`)"
		hostExpr := "(?i:" + regexp.QuoteMeta(host) + ")"
		routing := settings[host]
		defaultMiddleware := "hostkit-headers@file"
		forceHTTPS := routing.ForceHTTPS == nil || *routing.ForceHTTPS
		canonical := ""
		if routing.Canonical == "apex" && strings.HasPrefix(host, "www.") {
			canonical = strings.TrimPrefix(host, "www.")
		}
		if routing.Canonical == "www" && !strings.HasPrefix(host, "www.") {
			canonical = "www." + host
		}
		// A removed or revoked counterpart no longer receives canonical redirects.
		if slices.Contains(hosts, canonical) && settings[canonical].Canonical == "" {
			defaultMiddleware = addRedirect(name+"-canonical", "^https?://"+hostExpr+"\\.?(?::[0-9]+)?([/?].*)?$", "https://"+canonical+"${1}", true)
		}
		addRouter(name, hostRule, "websecure", defaultMiddleware)
		httpMiddleware := defaultMiddleware
		if forceHTTPS && httpMiddleware == "hostkit-headers@file" {
			httpMiddleware = addRedirect(name+"-https", "^http://"+hostExpr+"\\.?(?::[0-9]+)?([/?].*)?$", "https://"+host+"${1}", true)
		}
		addRouter(name+"-http", hostRule, "web", httpMiddleware)
		if httpMiddleware != "hostkit-headers@file" {
			// Never fall through to the application over HTTP if a request
			// target falls outside the redirect expression.
			labels["traefik.http.routers."+name+"-http.service"] = "noop@internal"
		}
		if !useRedirectMiddleware || defaultMiddleware != "hostkit-headers@file" {
			continue
		}
		for j, redirect := range routing.Redirects {
			redirectName := fmt.Sprintf("%s-r%d", name, j)
			rule := hostRule + " && Path(`" + redirect.From + "`)"
			middleware := addRedirect(redirectName, "^https?://"+hostExpr+"\\.?(?::[0-9]+)?"+regexp.QuoteMeta(redirect.From)+"(?:[?].*)?$", redirect.To, redirect.Code == 301)
			addPathRouter := func(entrypoint, suffix string) {
				// Traefik uses 307/308 for non-GET RedirectRegex requests.
				// Use the Node bootstrap's fixed redirect listener for those
				// methods so the selected 301/302 also applies to HEAD/POST.
				get := redirectName + suffix
				addRouter(get, rule+" && Method(`GET`)", entrypoint, middleware)
				labels["traefik.http.routers."+get+".priority"] = "1000"
				other := get + "-other"
				addRouter(other, rule+" && !Method(`GET`)", entrypoint, "hostkit-headers@file")
				labels["traefik.http.routers."+other+".priority"] = "1000"
				labels["traefik.http.routers."+other+".service"] = service + "-redirects"
				labels[nodeRedirectPortLabel(service)] = "8081"
			}
			addPathRouter("websecure", "")
			if !forceHTTPS {
				addPathRouter("web", "-http")
			}
		}
	}
	return nil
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

// Quote only already validated values. Dollar signs, backslashes and double
// quotes cannot enter these map entries.
func nginxSiteRedirects(hosts []string, settings map[string]domainRouting) (string, string) {
	var maps, handlers strings.Builder
	for _, code := range []int{301, 302} {
		var entries strings.Builder
		for _, host := range slices.Compact(hosts) {
			for _, rule := range settings[host].Redirects {
				if rule.Code == code {
					// A case-sensitive regex prevents nginx map's default
					// case-insensitive key lookup from changing path semantics.
					fmt.Fprintf(&entries, "        \"~^%s:%s$\" \"%s\";\n", strings.ReplaceAll(regexp.QuoteMeta(host), `\`, `\\`), strings.ReplaceAll(regexp.QuoteMeta(rule.From), `\`, `\\`), rule.To)
				}
			}
		}
		if entries.Len() == 0 {
			continue
		}
		variable := fmt.Sprintf("$hostkit_redirect_%d", code)
		fmt.Fprintf(&maps, "\n    map \"$host:$uri\" %s {\n        default \"\";\n%s    }", variable, entries.String())
		fmt.Fprintf(&handlers, "\n        if (%s != \"\") { return %d %s; }", variable, code, variable)
	}
	return maps.String(), handlers.String()
}

func nodeRedirectPortLabel(service string) string {
	return "traefik.http.services." + service + "-redirects.loadbalancer.server.port"
}

var stagingBcrypt = regexp.MustCompile(`^\$2[aby]\$1[0-2]\$[./A-Za-z0-9]{53}$`)

func applyStagingRoutes(labels map[string]string, router, hash string) error {
	if hash != "" && !stagingBcrypt.MatchString(hash) {
		return errors.New("invalid staging authentication hash")
	}
	name := router + "-staging"
	labels["traefik.http.middlewares."+name+".headers.customresponseheaders.X-Robots-Tag"] = "noindex"
	for key, value := range labels {
		if !strings.HasPrefix(key, "traefik.http.routers."+router+"-") || !strings.HasSuffix(key, ".middlewares") {
			continue
		}
		middleware := name + "," + value
		if hash != "" && labels[strings.TrimSuffix(key, "middlewares")+"entrypoints"] == "websecure" {
			auth := name + "-auth"
			labels["traefik.http.middlewares."+auth+".basicauth.users"] = "staging:" + strings.ReplaceAll(hash, "$", "$$")
			labels["traefik.http.middlewares."+auth+".basicauth.removeheader"] = "true"
			middleware = name + "," + auth + "," + value
		}
		labels[key] = middleware
	}
	return nil
}

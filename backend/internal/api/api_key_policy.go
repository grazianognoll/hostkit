package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/apikeys"
)

// Returning an empty scope means the request is session-only. For subtree
// patterns the policy additionally enumerates the allowed path shapes.
type keyPolicy func(*http.Request) string

// Only registered identity endpoints may use this customer-key policy.
const keyIdentityScope = "@customer-key"
const adminIdentityScope = "admin:@identity"
const mcpIdentityScope = "@mcp"

const (
	GET    = http.MethodGet
	POST   = http.MethodPost
	PATCH  = http.MethodPatch
	PUT    = http.MethodPut
	DELETE = http.MethodDelete
)

func sessionOnly(*http.Request) string { return "" }

func keyMethods(methodScopes ...string) keyPolicy {
	methods := make(map[string]string)
	for i := 0; i < len(methodScopes); i += 2 {
		methods[methodScopes[i]] = methodScopes[i+1]
	}
	return func(r *http.Request) string { return methods[r.Method] }
}

func keyResourcePath(path, prefix string) (string, bool) {
	id, suffix, _ := strings.Cut(strings.TrimPrefix(path, prefix), "/")
	n, err := strconv.ParseInt(id, 10, 64)
	return suffix, err == nil && n > 0
}

func siteKeyPolicy(r *http.Request) string {
	suffix, ok := keyResourcePath(r.URL.Path, "/api/me/sites/")
	if !ok {
		return ""
	}
	switch {
	case suffix == "domains" && r.Method == GET, suffix == "status" && r.Method == GET:
		return apikeys.Read
	case suffix == "domains" && (r.Method == POST || r.Method == DELETE),
		suffix == "" && (r.Method == PATCH || r.Method == DELETE):
		return apikeys.SitesWrite
	case (suffix == "deploy" || suffix == "start" || suffix == "stop") && r.Method == POST:
		return apikeys.Deploy
	}
	return ""
}

func domainKeyPolicy(r *http.Request) string {
	suffix, ok := keyResourcePath(r.URL.Path, "/api/me/domains/")
	if !ok {
		return ""
	}
	switch {
	case suffix == "dns-status" && r.Method == GET:
		return apikeys.Read
	case suffix == "check" && r.Method == POST, suffix == "routing" && r.Method == PATCH:
		return apikeys.SitesWrite
	}
	return ""
}

func jobKeyPolicy(r *http.Request) string {
	suffix, ok := keyResourcePath(r.URL.Path, "/api/me/jobs/")
	if ok && suffix == "" && r.Method == GET {
		return apikeys.Read
	}
	return ""
}

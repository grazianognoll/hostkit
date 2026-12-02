package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/emanuele/hostkit/backend/internal/mcp"
	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

type mcpCredentialKey struct{}

func (s *Server) registerMCP(mux *routeMux, document []byte) {
	catalog, err := mcp.ParseCatalog(document)
	if err != nil {
		panic(fmt.Errorf("invalid MCP tool registry: %w", err))
	}
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := mcp.WithDeadline(r.Context())
		defer cancel()
		principal := principalFromContext(ctx)
		controller := http.NewResponseController(w)
		_ = controller.SetWriteDeadline(time.Now().Add(90 * time.Second))
		server := mcp.Server{Catalog: catalog, Scopes: func(ctx context.Context) ([]string, error) {
			return s.usableKeyScopes(ctx, principal), nil
		}, Send: func(ctx context.Context, method, path string, body io.Reader, contentType string, idempotent bool) (panelclient.Response, error) {
			if body == nil {
				body = http.NoBody
			}
			req, err := http.NewRequestWithContext(ctx, method, path, body)
			if err != nil {
				return panelclient.Response{}, errors.New("invalid operation request")
			}
			req.RemoteAddr = r.RemoteAddr
			if contentType != "" {
				req.Header.Set("Content-Type", contentType)
			}
			if idempotent {
				req.Header.Set("Idempotency-Key", panelclient.IdempotencyKey())
			}
			_, pattern := mux.Handler(req)
			out := newV1Response()
			out.Header().Set("X-Request-ID", w.Header().Get("X-Request-ID"))
			if !publicV1(req) {
				if !isV1(req) || mux.policies[pattern] == nil {
					return panelclient.Response{}, errors.New("operation missing from API registry")
				}
				scope := mux.policies[pattern](req)
				switch {
				case !slices.Contains(principal.APIKey.Scopes, scope):
					writeV1Error(out, 403, "scope_forbidden", map[string]any{"required_scope": scope})
				case !s.keyScopeEntitled(ctx, principal.User, scope):
					writeV1Error(out, 403, "feature_not_enabled", map[string]any{"required_scope": scope})
				}
			}
			if out.status == 0 {
				// ServeMux populates the path variables used by the v1 adapter.
				mux.ServeHTTP(out, req)
			}
			if !publicV1(req) {
				req.Pattern = pattern
				s.auditKeyRequest(req, "http."+keyAuditMethod(method), auditResult(out.status), fmt.Sprintf(`{"status":%d}`, out.status))
			}
			if out.body.Len() > panelclient.MaxResponse {
				return panelclient.Response{}, errors.New("API response exceeds size limit")
			}
			return panelclient.Response{Status: out.status, Body: out.body.Bytes()}, nil
		}}
		token, _ := ctx.Value(mcpCredentialKey{}).(string)
		server.HTTP(w, r.WithContext(ctx), token)
	}, func(r *http.Request) string { return keyIdentityScope })
}

func (s *Server) withMCP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			w.Header().Set("Cache-Control", "no-store")
			origins := r.Header.Values("Origin")
			if len(origins) > 1 || len(origins) == 1 && origins[0] != s.cfg.WebAuthnOrigin {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			token, ok := bearerValue(r.Header.Get("Authorization"))
			if !ok || token == "" {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeV1Error(w, 401, "unauthenticated", nil)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), mcpCredentialKey{}, token))
		}
		next.ServeHTTP(w, r)
	})
}

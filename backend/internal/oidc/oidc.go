package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type Config struct {
	Enabled, AutoProvision                      bool
	Issuer, ClientID, ClientSecret, RedirectURL string
	Audience, FrontendURL                       string
	Scopes, AdminGroups                         []string
	TrustedAMR, TrustedACR                      []string
}

type Claims struct {
	Subject, Email, Username, Name string
	EmailVerified                  bool
	Roles, Groups, AMR             []string
	ACR                            string
}

type Identity struct {
	Subject, Email, Username string
	Claims                   Claims
}

type Start struct {
	State, Nonce, Verifier, RedirectURL, Next string
}

type Client struct {
	cfg    Config
	http   *http.Client
	mu     sync.Mutex
	disco  discovery
	jwks   jwksSet
	jwksAt time.Time
}

type discovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	UserInfoEndpoint      string `json:"userinfo_endpoint"`
}

type jwksSet struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty, Kid, Use, Alg, N, E string
}

func ConfigFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{
		Enabled:       truthy(getenv("HOSTKIT_OIDC_ENABLED")),
		AutoProvision: truthy(getenv("HOSTKIT_OIDC_AUTO_PROVISION")),
		Issuer:        strings.TrimRight(strings.TrimSpace(getenv("HOSTKIT_OIDC_ISSUER_URL")), "/"),
		ClientID:      strings.TrimSpace(getenv("HOSTKIT_OIDC_CLIENT_ID")),
		ClientSecret:  getenv("HOSTKIT_OIDC_CLIENT_SECRET"),
		RedirectURL:   strings.TrimSpace(getenv("HOSTKIT_OIDC_REDIRECT_URL")),
		Audience:      strings.TrimSpace(getenv("HOSTKIT_OIDC_AUDIENCE")),
		FrontendURL:   strings.TrimRight(strings.TrimSpace(getenv("HOSTKIT_OIDC_FRONTEND_URL")), "/"),
		Scopes:        splitList(getenv("HOSTKIT_OIDC_SCOPES"), []string{"openid", "email", "profile", "roles"}),
		AdminGroups:   splitList(firstNonEmpty(getenv("HOSTKIT_OIDC_ADMIN_GROUPS"), getenv("HOSTKIT_OIDC_ADMIN_ROLES")), []string{"admin", "hostkit-admin"}),
		TrustedAMR:    splitList(getenv("HOSTKIT_OIDC_TRUSTED_AMR"), nil),
		TrustedACR:    splitList(getenv("HOSTKIT_OIDC_TRUSTED_ACR"), nil),
	}
	if !cfg.Enabled {
		return cfg, nil
	}
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURL == "" {
		return Config{}, errors.New("OIDC requires HOSTKIT_OIDC_ISSUER_URL, HOSTKIT_OIDC_CLIENT_ID, HOSTKIT_OIDC_CLIENT_SECRET and HOSTKIT_OIDC_REDIRECT_URL")
	}
	if cfg.Audience == "" {
		cfg.Audience = cfg.ClientID
	}
	if !contains(cfg.Scopes, "openid") {
		cfg.Scopes = append([]string{"openid"}, cfg.Scopes...)
	}
	for _, raw := range []string{cfg.Issuer, cfg.RedirectURL} {
		if !validOIDCOriginURL(raw) {
			return Config{}, errors.New("OIDC issuer and redirect URL must use HTTPS or loopback HTTP")
		}
	}
	if cfg.FrontendURL != "" && !validOIDCOriginURL(cfg.FrontendURL) {
		return Config{}, errors.New("OIDC frontend URL must use HTTPS or loopback HTTP")
	}
	return cfg, nil
}

func validOIDCOriginURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "https" || (u.Scheme == "http" && localHost(u.Hostname())))
}

func ValidFrontendURL(raw string) bool { return validOIDCOriginURL(raw) }

func New(cfg Config, client *http.Client) (*Client, error) {
	if !cfg.Enabled {
		return nil, errors.New("OIDC is disabled")
	}
	if client == nil {
		client = &http.Client{Timeout: 8 * time.Second}
	}
	return &Client{cfg: cfg, http: client}, nil
}

func (c *Client) Config() Config { return c.cfg }

func NewPKCE() (string, string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	verifier := base64.RawURLEncoding.EncodeToString(buf)
	return verifier, ChallengeS256(verifier), nil
}

func ChallengeS256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func MapRole(cfg Config, claims Claims) string {
	needles := cfg.AdminGroups
	if len(needles) == 0 {
		needles = []string{"admin", "hostkit-admin"}
	}
	for _, value := range append(append([]string{}, claims.Roles...), claims.Groups...) {
		for _, admin := range needles {
			if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(admin)) {
				return "admin"
			}
		}
	}
	return "client"
}

func TrustedMFA(cfg Config, claims Claims) bool {
	if len(cfg.TrustedAMR) == 0 && len(cfg.TrustedACR) == 0 {
		return false
	}
	if claims.ACR != "" {
		for _, want := range cfg.TrustedACR {
			if strings.EqualFold(strings.TrimSpace(claims.ACR), strings.TrimSpace(want)) {
				return true
			}
		}
	}
	for _, got := range claims.AMR {
		for _, want := range cfg.TrustedAMR {
			if strings.EqualFold(strings.TrimSpace(got), strings.TrimSpace(want)) {
				return true
			}
		}
	}
	return false
}

func (c *Client) Begin(ctx context.Context) (Start, error) {
	disco, err := c.discovery(ctx)
	if err != nil {
		return Start{}, err
	}
	verifier, challenge, err := NewPKCE()
	if err != nil {
		return Start{}, err
	}
	state, err := randomToken()
	if err != nil {
		return Start{}, err
	}
	nonce, err := randomToken()
	if err != nil {
		return Start{}, err
	}
	authURL, err := url.Parse(disco.AuthorizationEndpoint)
	if err != nil {
		return Start{}, err
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.cfg.ClientID)
	q.Set("redirect_uri", c.cfg.RedirectURL)
	q.Set("scope", strings.Join(c.cfg.Scopes, " "))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()
	return Start{State: state, Nonce: nonce, Verifier: verifier, RedirectURL: authURL.String()}, nil
}

func (c *Client) Complete(ctx context.Context, start Start, code, state string) (Identity, error) {
	if start.State == "" || state == "" || start.State != state {
		return Identity{}, errors.New("OIDC state mismatch")
	}
	if code == "" || start.Verifier == "" || start.Nonce == "" {
		return Identity{}, errors.New("OIDC callback is incomplete")
	}
	disco, err := c.discovery(ctx)
	if err != nil {
		return Identity{}, err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.cfg.RedirectURL},
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"code_verifier": {start.Verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, disco.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return Identity{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Identity{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Identity{}, fmt.Errorf("OIDC token exchange failed: %s", resp.Status)
	}
	var tokens struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tokens); err != nil || tokens.IDToken == "" {
		return Identity{}, errors.New("OIDC token response missing id_token")
	}
	claims, err := c.verifyIDToken(ctx, tokens.IDToken, start.Nonce)
	if err != nil {
		return Identity{}, err
	}
	if tokens.AccessToken != "" && disco.UserInfoEndpoint != "" {
		if extra, err := c.userInfo(ctx, disco.UserInfoEndpoint, tokens.AccessToken); err == nil {
			if extra.Subject == "" || extra.Subject != claims.Subject {
				return Identity{}, errors.New("OIDC userinfo subject mismatch")
			}
			claims = mergeClaims(claims, extra)
		}
	}
	username := claims.Username
	if username == "" {
		username = claims.Email
	}
	if username == "" {
		username = claims.Subject
	}
	return Identity{Subject: claims.Subject, Email: claims.Email, Username: username, Claims: claims}, nil
}

func (c *Client) discovery(ctx context.Context) (discovery, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.disco.AuthorizationEndpoint != "" {
		return c.disco, nil
	}
	var disco discovery
	if err := c.getJSON(ctx, c.cfg.Issuer+"/.well-known/openid-configuration", &disco); err != nil {
		return discovery{}, err
	}
	if disco.Issuer == "" || disco.AuthorizationEndpoint == "" || disco.TokenEndpoint == "" || disco.JWKSURI == "" {
		return discovery{}, errors.New("OIDC discovery document is incomplete")
	}
	if strings.TrimRight(disco.Issuer, "/") != c.cfg.Issuer {
		return discovery{}, errors.New("OIDC discovery issuer mismatch")
	}
	c.disco = disco
	return disco, nil
}

func (c *Client) verifyIDToken(ctx context.Context, raw, nonce string) (Claims, error) {
	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}), jwt.WithLeeway(2*time.Minute))
	token, err := parser.Parse(raw, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		return c.publicKey(ctx, kid)
	})
	if err != nil || !token.Valid {
		return Claims{}, errors.New("OIDC ID token is invalid")
	}
	mapClaims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		return Claims{}, errors.New("OIDC ID token claims are invalid")
	}
	iss, _ := mapClaims["iss"].(string)
	if strings.TrimRight(iss, "/") != c.cfg.Issuer {
		return Claims{}, errors.New("OIDC issuer mismatch")
	}
	if !audienceContains(mapClaims["aud"], c.cfg.Audience) && !audienceContains(mapClaims["aud"], c.cfg.ClientID) {
		return Claims{}, errors.New("OIDC audience mismatch")
	}
	gotNonce, _ := mapClaims["nonce"].(string)
	if gotNonce == "" || gotNonce != nonce {
		return Claims{}, errors.New("OIDC nonce mismatch")
	}
	return claimsFromMap(mapClaims), nil
}

func (c *Client) publicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	keys, err := c.loadJWKS(ctx, false)
	if err != nil {
		return nil, err
	}
	if err := requireKID(keys, kid); err != nil {
		return nil, err
	}
	if key := findKey(keys, kid); key != nil {
		return key, nil
	}
	keys, err = c.loadJWKS(ctx, true)
	if err != nil {
		return nil, err
	}
	if err := requireKID(keys, kid); err != nil {
		return nil, err
	}
	if key := findKey(keys, kid); key != nil {
		return key, nil
	}
	return nil, errors.New("OIDC JWKS key not found")
}

func requireKID(set jwksSet, kid string) error {
	if kid != "" {
		return nil
	}
	rsaKeys := 0
	for _, key := range set.Keys {
		if key.Kty == "" || key.Kty == "RSA" {
			rsaKeys++
		}
	}
	if rsaKeys > 1 {
		return errors.New("OIDC JWKS kid is required when multiple RSA keys are published")
	}
	return nil
}

func (c *Client) loadJWKS(ctx context.Context, force bool) (jwksSet, error) {
	c.mu.Lock()
	if !force && len(c.jwks.Keys) > 0 && time.Since(c.jwksAt) < 10*time.Minute {
		set := c.jwks
		c.mu.Unlock()
		return set, nil
	}
	disco := c.disco
	c.mu.Unlock()
	if disco.JWKSURI == "" {
		var err error
		disco, err = c.discovery(ctx)
		if err != nil {
			return jwksSet{}, err
		}
	}
	var set jwksSet
	if err := c.getJSON(ctx, disco.JWKSURI, &set); err != nil {
		return jwksSet{}, err
	}
	c.mu.Lock()
	c.jwks, c.jwksAt = set, time.Now()
	c.mu.Unlock()
	return set, nil
}

func (c *Client) userInfo(ctx context.Context, endpoint, accessToken string) (Claims, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Claims{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	resp, err := c.http.Do(req)
	if err != nil {
		return Claims{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Claims{}, errors.New("OIDC userinfo failed")
	}
	var payload map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return Claims{}, err
	}
	return claimsFromMap(payload), nil
}

func (c *Client) getJSON(ctx context.Context, endpoint string, dest any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OIDC request failed: %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dest)
}

func findKey(set jwksSet, kid string) *rsa.PublicKey {
	for _, key := range set.Keys {
		if kid != "" && key.Kid != kid {
			continue
		}
		if key.Kty != "" && key.Kty != "RSA" {
			continue
		}
		nBytes, err := base64.RawURLEncoding.DecodeString(key.N)
		if err != nil {
			continue
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(key.E)
		if err != nil {
			continue
		}
		e := 0
		for _, b := range eBytes {
			e = e<<8 + int(b)
		}
		if e == 0 {
			continue
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}
	}
	return nil
}

func claimsFromMap(values map[string]any) Claims {
	claims := Claims{
		Subject:  stringClaim(values["sub"]),
		Email:    stringClaim(values["email"]),
		Username: firstNonEmpty(stringClaim(values["preferred_username"]), stringClaim(values["username"])),
		Name:     stringClaim(values["name"]),
	}
	if verified, ok := values["email_verified"].(bool); ok {
		claims.EmailVerified = verified
	}
	claims.Roles = stringList(values["roles"])
	claims.Groups = stringList(values["groups"])
	claims.AMR = stringList(values["amr"])
	claims.ACR = stringClaim(values["acr"])
	return claims
}

func mergeClaims(base, extra Claims) Claims {
	if base.Email == "" && extra.Email != "" {
		base.Email = extra.Email
		base.EmailVerified = extra.EmailVerified
	}
	if base.Username == "" && extra.Username != "" {
		base.Username = extra.Username
	}
	if base.Name == "" && extra.Name != "" {
		base.Name = extra.Name
	}
	if len(base.Roles) == 0 && len(extra.Roles) > 0 {
		base.Roles = extra.Roles
	}
	if len(base.Groups) == 0 && len(extra.Groups) > 0 {
		base.Groups = extra.Groups
	}
	if len(base.AMR) == 0 && len(extra.AMR) > 0 {
		base.AMR = extra.AMR
	}
	if base.ACR == "" && extra.ACR != "" {
		base.ACR = extra.ACR
	}
	return base
}

func audienceContains(raw any, want string) bool {
	switch value := raw.(type) {
	case string:
		return value == want
	case []any:
		for _, item := range value {
			if stringClaim(item) == want {
				return true
			}
		}
	case []string:
		for _, item := range value {
			if item == want {
				return true
			}
		}
	}
	return false
}

func stringClaim(raw any) string {
	value, _ := raw.(string)
	return strings.TrimSpace(value)
}

func stringList(raw any) []string {
	switch value := raw.(type) {
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if s := stringClaim(item); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return value
	case string:
		return splitList(value, nil)
	}
	return nil
}

func splitList(raw string, fallback []string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' })
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		if field = strings.TrimSpace(field); field != "" {
			out = append(out, field)
		}
	}
	if len(out) == 0 {
		return append([]string{}, fallback...)
	}
	return out
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func truthy(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func localHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

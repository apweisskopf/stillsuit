// Package fakeoauth is a fake OAuth authorization server for tests. It
// never contacts a real service and hands out only made-up tokens.
//
// It serves:
//   - the authorization server metadata at
//     /.well-known/oauth-authorization-server
//   - dynamic client registration at /register
//   - the authorize redirect at /authorize, with PKCE S256
//   - the token endpoint at /token, for the authorization code and the
//     refresh token grants
//
// Switches turn on the error cases. Every token request is recorded
// without its secrets, so tests can check what arrived. Error answers
// quote the refresh token or code that was sent, so tests can check that
// stillsuit never passes such a text on.
package fakeoauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"
)

// Paths of the endpoints.
const (
	MetadataPath  = "/.well-known/oauth-authorization-server"
	RegisterPath  = "/register"
	AuthorizePath = "/authorize"
	TokenPath     = "/token"
)

// Switches turn on error cases and change the answers. The zero value is a
// server that works: public clients, refresh tokens that rotate, a one
// hour lifetime.
type Switches struct {
	// Secret makes the registration hand out a client secret.
	Secret bool
	// AuthMethod is the token_endpoint_auth_method of a client with a
	// secret: "client_secret_basic" (the default) or "client_secret_post".
	// The token endpoint takes the secret only that way. "none" hands out
	// the secret anyway, and the token endpoint takes no secret.
	AuthMethod string
	// NoRotate keeps the refresh token on refresh. By default each refresh
	// gives a new one and the old one stops working.
	NoRotate bool
	// NoRefreshToken leaves the refresh token out of every token answer.
	NoRefreshToken bool
	// NoExpiry leaves expires_in out of every token answer.
	NoExpiry bool
	// ExpiresIn is the lifetime in seconds. Zero means 3600.
	ExpiresIn int
	// Scope is the scope of the token answers. Empty leaves it out.
	Scope string
	// FormAnswer sends a successful token answer form-encoded instead of
	// as JSON, as some older servers do.
	FormAnswer bool
	// TokenStatus makes the token endpoint answer with this status and
	// TokenError. Zero means normal answers.
	TokenStatus int
	// TokenError is the OAuth error code for TokenStatus.
	TokenError string
	// TokenDelay delays each token answer.
	TokenDelay time.Duration
	// NoAccessToken makes the token endpoint answer 200 without an access
	// token. The code or refresh token stays valid.
	NoAccessToken bool
	// Resource, when set, is the only resource the token endpoint takes.
	// Another or a missing one gets invalid_target.
	Resource string
	// NoRegistration leaves the registration endpoint out of the metadata
	// and refuses registrations.
	NoRegistration bool
	// RegisterStatus makes the registration answer with this status.
	RegisterStatus int
	// NoPKCE leaves S256 out of the metadata.
	NoPKCE bool
	// DenyAuthorize makes the authorize redirect carry
	// error=access_denied, as when the developer cancels the consent.
	DenyAuthorize bool
}

// Request is one token request, without its secrets.
type Request struct {
	GrantType string
	ClientID  string
	// AuthStyle is "basic" when the client authenticated with the
	// Authorization header, "post" with client_secret in the form, else
	// "none".
	AuthStyle string
	Resource  string
	// HasResource is true when the form had a resource field.
	HasResource bool
}

// Counts are the number of answered requests by kind.
type Counts struct {
	Registrations int
	Authorizes    int
	Exchanges     int
	// Refreshes counts refresh requests, failed ones too.
	Refreshes int
}

type client struct {
	secret       string
	authMethod   string
	redirectURIs []string
}

type code struct {
	clientID  string
	redirect  string
	challenge string
	resource  string
}

type grant struct {
	clientID string
	resource string
}

// Server is a running fake authorization server.
type Server struct {
	srv *httptest.Server

	mu       sync.Mutex
	sw       Switches
	clients  map[string]client
	codes    map[string]code
	access   map[string]grant
	refresh  map[string]grant
	counts   Counts
	requests []Request
}

// New starts a fake server over TLS. It stops when the test ends.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{
		clients: map[string]client{},
		codes:   map[string]code{},
		access:  map[string]grant{},
		refresh: map[string]grant{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc(MetadataPath, s.metadata)
	mux.HandleFunc(RegisterPath, s.register)
	mux.HandleFunc(AuthorizePath, s.authorize)
	mux.HandleFunc(TokenPath, s.token)
	s.srv = httptest.NewTLSServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the issuer, "https://127.0.0.1:PORT".
func (s *Server) URL() string { return s.srv.URL }

// TokenEndpoint is the URL of the token endpoint.
func (s *Server) TokenEndpoint() string { return s.srv.URL + TokenPath }

// Roots is a pool that trusts the server.
func (s *Server) Roots() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(s.srv.Certificate())
	return p
}

// CAPEM is the certificate of the server as PEM, for a proxy_ca_file.
func (s *Server) CAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.srv.Certificate().Raw})
}

// Close stops the server, so requests fail with a network error.
func (s *Server) Close() { s.srv.Close() }

// Set changes the switches.
func (s *Server) Set(f func(*Switches)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.sw)
}

// Counts returns the number of answered requests.
func (s *Server) Counts() Counts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts
}

// Requests returns the token requests so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Register adds a client as a registration would and returns its id and
// secret. The secret is empty unless the Secret switch is on.
func (s *Server) Register(redirectURIs ...string) (id, secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registerLocked(redirectURIs)
}

func (s *Server) registerLocked(redirectURIs []string) (string, string) {
	id := random("fake-client-")
	c := client{redirectURIs: redirectURIs}
	if s.sw.Secret {
		c.secret = random("fake-secret-")
		c.authMethod = s.sw.AuthMethod
		if c.authMethod == "" {
			c.authMethod = "client_secret_basic"
		}
	}
	s.clients[id] = c
	return id, c.secret
}

// AuthMethod returns the token_endpoint_auth_method of a registered
// client: "none", "client_secret_basic" or "client_secret_post". It is
// empty for an unknown client.
func (s *Server) AuthMethod(clientID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[clientID]
	switch {
	case !ok:
		return ""
	case c.secret == "":
		return "none"
	}
	return c.authMethod
}

// Issue hands out an access token and a refresh token to a client, as a
// login would. The refresh token is empty with the NoRefreshToken switch.
func (s *Server) Issue(clientID, resource string) (access, refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issueLocked(grant{clientID: clientID, resource: resource})
}

func (s *Server) issueLocked(g grant) (string, string) {
	a := random("fake-access-")
	s.access[a] = g
	if s.sw.NoRefreshToken {
		return a, ""
	}
	r := random("fake-refresh-")
	s.refresh[r] = g
	return a, r
}

// Valid tells whether access is a live access token. A fake MCP server
// uses it to check the bearer token.
func (s *Server) Valid(access string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.access[access]
	return ok
}

// Revoke ends an access token.
func (s *Server) Revoke(access string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.access, access)
}

// RevokeRefresh ends a refresh token.
func (s *Server) RevokeRefresh(refresh string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.refresh, refresh)
}

func (s *Server) metadata(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	sw := s.sw
	s.mu.Unlock()
	m := map[string]any{
		"issuer":                                s.URL(),
		"authorization_endpoint":                s.URL() + AuthorizePath,
		"token_endpoint":                        s.URL() + TokenPath,
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_basic", "client_secret_post"},
	}
	if !sw.NoRegistration {
		m["registration_endpoint"] = s.URL() + RegisterPath
	}
	if !sw.NoPKCE {
		m["code_challenge_methods_supported"] = []string{"S256"}
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sw.NoRegistration {
		http.NotFound(w, r)
		return
	}
	if s.sw.RegisterStatus != 0 {
		writeJSON(w, s.sw.RegisterStatus, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	s.counts.Registrations++
	id, secret := s.registerLocked(req.RedirectURIs)
	resp := map[string]any{
		"client_id":                  id,
		"redirect_uris":              req.RedirectURIs,
		"token_endpoint_auth_method": "none",
	}
	if secret != "" {
		resp["client_secret"] = secret
		resp["token_endpoint_auth_method"] = s.clients[id].authMethod
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[q.Get("client_id")]
	redirect := q.Get("redirect_uri")
	if !ok || !slices.Contains(c.redirectURIs, redirect) {
		// No redirect to an unknown place.
		http.Error(w, "unknown client or redirect_uri", http.StatusBadRequest)
		return
	}
	s.counts.Authorizes++
	back, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	v := back.Query()
	v.Set("state", q.Get("state"))
	switch {
	case s.sw.DenyAuthorize:
		v.Set("error", "access_denied")
	case q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		v.Set("error", "invalid_request")
	default:
		k := random("fake-code-")
		s.codes[k] = code{clientID: q.Get("client_id"), redirect: redirect, challenge: q.Get("code_challenge"), resource: q.Get("resource")}
		v.Set("code", k)
	}
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request", "")
		return
	}
	s.mu.Lock()
	delay := s.sw.TokenDelay
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	f := r.PostForm
	req := Request{GrantType: f.Get("grant_type"), Resource: f.Get("resource"), HasResource: f.Has("resource")}
	id, secret, basic := r.BasicAuth()
	switch {
	case basic:
		req.AuthStyle = "basic"
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	case f.Has("client_secret"):
		req.AuthStyle = "post"
		id, secret = f.Get("client_id"), f.Get("client_secret")
	default:
		req.AuthStyle = "none"
		id = f.Get("client_id")
	}
	req.ClientID = id
	s.requests = append(s.requests, req)
	sent := f.Get("refresh_token") + f.Get("code")
	switch req.GrantType {
	case "refresh_token":
		s.counts.Refreshes++
	case "authorization_code":
		s.counts.Exchanges++
	}

	if s.sw.TokenStatus != 0 {
		tokenError(w, s.sw.TokenStatus, s.sw.TokenError, sent)
		return
	}
	c, ok := s.clients[id]
	if !ok || !s.authOK(c, req.AuthStyle, secret) {
		tokenError(w, http.StatusUnauthorized, "invalid_client", sent)
		return
	}
	if s.sw.Resource != "" && req.Resource != s.sw.Resource {
		tokenError(w, http.StatusBadRequest, "invalid_target", sent)
		return
	}

	if s.sw.NoAccessToken {
		// The grant stays as it was.
		writeJSON(w, http.StatusOK, map[string]any{"token_type": "Bearer"})
		return
	}
	var g grant
	switch req.GrantType {
	case "authorization_code":
		k, ok := s.codes[f.Get("code")]
		delete(s.codes, f.Get("code"))
		if !ok || k.clientID != id || k.redirect != f.Get("redirect_uri") || !pkceOK(k.challenge, f.Get("code_verifier")) {
			tokenError(w, http.StatusBadRequest, "invalid_grant", sent)
			return
		}
		g = grant{clientID: id, resource: k.resource}
	case "refresh_token":
		old := f.Get("refresh_token")
		rg, ok := s.refresh[old]
		if !ok || rg.clientID != id {
			tokenError(w, http.StatusBadRequest, "invalid_grant", sent)
			return
		}
		g = rg
		if !s.sw.NoRotate {
			delete(s.refresh, old)
		}
	default:
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", sent)
		return
	}

	a := random("fake-access-")
	s.access[a] = g
	resp := map[string]any{"token_type": "Bearer", "access_token": a}
	if !s.sw.NoRefreshToken && (req.GrantType == "authorization_code" || !s.sw.NoRotate) {
		rt := random("fake-refresh-")
		s.refresh[rt] = g
		resp["refresh_token"] = rt
	}
	if !s.sw.NoExpiry {
		exp := s.sw.ExpiresIn
		if exp == 0 {
			exp = 3600
		}
		resp["expires_in"] = exp
	}
	if s.sw.Scope != "" {
		resp["scope"] = s.sw.Scope
	}
	if s.sw.FormAnswer {
		v := url.Values{}
		for k, x := range resp {
			v.Set(k, fmt.Sprint(x))
		}
		w.Header().Set("Content-Type", "application/x-www-form-urlencoded")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, v.Encode())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) authOK(c client, style, secret string) bool {
	if c.secret == "" || c.authMethod == "none" {
		return style == "none"
	}
	want := "basic"
	if c.authMethod == "client_secret_post" {
		want = "post"
	}
	return style == want && subtle.ConstantTimeCompare([]byte(secret), []byte(c.secret)) == 1
}

func pkceOK(challenge, verifier string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return verifier != "" && base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

// tokenError writes an OAuth error. Its description quotes what the client
// sent, as a careless server might.
func tokenError(w http.ResponseWriter, status int, code, sent string) {
	body := map[string]string{"error_description": "rejected " + sent}
	if code != "" {
		body["error"] = code
	}
	writeJSON(w, status, body)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func random(prefix string) string {
	b := make([]byte, 16)
	rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

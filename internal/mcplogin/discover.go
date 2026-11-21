package mcplogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// maxMetadata is the largest metadata document that is read.
const maxMetadata = 1 << 20

// probeBody is the MCP initialize request of the probe. It goes without a
// token, so the server answers 401 with its resource metadata link.
const probeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"stillsuit","version":"login"}}}`

// discovery is the checked metadata of a server.
type discovery struct {
	resource *oauthex.ProtectedResourceMetadata
	auth     *oauthex.AuthServerMeta
}

// statusError is a metadata fetch with an answer other than 200.
type statusError struct {
	url    string
	status int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s answered HTTP %d", e.url, e.status)
}

// discover finds and checks the metadata of the server at serverURL, as
// the MCP authorization spec says.
func discover(ctx context.Context, c *http.Client, serverURL string) (discovery, error) {
	link, err := probe(ctx, c, serverURL)
	if err != nil {
		return discovery{}, err
	}
	prm, err := resourceMetadata(ctx, c, serverURL, link)
	if err != nil {
		return discovery{}, err
	}
	if !sameResource(prm.Resource, serverURL) {
		return discovery{}, fmt.Errorf("the resource %q of the protected resource metadata does not match the url %q", prm.Resource, serverURL)
	}
	if len(prm.AuthorizationServers) == 0 {
		return discovery{}, errors.New("the protected resource metadata names no authorization server")
	}
	issuer := prm.AuthorizationServers[0]
	if err := checkHTTPS("the authorization server", issuer); err != nil {
		return discovery{}, err
	}
	asm, err := authServerMetadata(ctx, c, issuer)
	if err != nil {
		return discovery{}, err
	}
	if err := checkAuthServer(asm); err != nil {
		return discovery{}, fmt.Errorf("authorization server %s: %w", issuer, err)
	}
	return discovery{resource: prm, auth: asm}, nil
}

// probe sends a request without a token to the server. It returns the
// resource_metadata link of a 401, or "" for any other answer.
func probe(ctx context.Context, c *http.Client, serverURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(probeBody))
	if err != nil {
		return "", fmt.Errorf("bad url: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("cannot reach %s: %s", serverURL, networkDetail(err))
	}
	// The body is not read. A 200 can be an event stream that does not
	// end.
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		return "", nil
	}
	cs, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		// A header that does not parse names no link. The well-known
		// paths come next.
		return "", nil
	}
	for _, ch := range cs {
		if v := ch.Params["resource_metadata"]; v != "" {
			return v, nil
		}
	}
	return "", nil
}

// resourceMetadata reads the protected resource metadata. With a link
// from the 401 it reads only that. Otherwise it tries the well-known paths
// of RFC 9728: with the path of the server URL, then at the root.
func resourceMetadata(ctx context.Context, c *http.Client, serverURL, link string) (*oauthex.ProtectedResourceMetadata, error) {
	if link != "" {
		if err := checkHTTPS("the resource_metadata link", link); err != nil {
			return nil, err
		}
		prm, err := fetchJSON[oauthex.ProtectedResourceMetadata](ctx, c, link)
		if err != nil {
			return nil, fmt.Errorf("protected resource metadata: %w", err)
		}
		return prm, nil
	}
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, fmt.Errorf("bad url: %w", err)
	}
	var tries []string
	if p := strings.Trim(u.Path, "/"); p != "" {
		w := *u
		w.Path = "/.well-known/oauth-protected-resource/" + p
		w.RawPath = ""
		tries = append(tries, w.String())
	}
	w := *u
	w.Path = "/.well-known/oauth-protected-resource"
	w.RawPath = ""
	tries = append(tries, w.String())
	for _, t := range tries {
		prm, err := fetchJSON[oauthex.ProtectedResourceMetadata](ctx, c, t)
		var se *statusError
		if errors.As(err, &se) && se.status >= 400 && se.status < 500 {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("protected resource metadata: %w", err)
		}
		return prm, nil
	}
	return nil, fmt.Errorf("found no protected resource metadata for %s: no 401 with a resource_metadata link and nothing at %s", serverURL, strings.Join(tries, " or "))
}

// authServerMetadata reads the metadata of the authorization server from
// the well-known paths of RFC 8414 and OpenID Connect. A 4xx means try the
// next one. It does not use go-sdk for this, because the error texts of
// go-sdk can quote the answer.
func authServerMetadata(ctx context.Context, c *http.Client, issuer string) (*oauthex.AuthServerMeta, error) {
	u, err := url.Parse(issuer)
	if err != nil {
		return nil, fmt.Errorf("bad authorization server url: %w", err)
	}
	p := strings.Trim(u.Path, "/")
	paths := []string{"/.well-known/oauth-authorization-server", "/.well-known/openid-configuration"}
	if p != "" {
		paths = []string{
			"/.well-known/oauth-authorization-server/" + p,
			"/.well-known/openid-configuration/" + p,
			"/" + p + "/.well-known/openid-configuration",
		}
	}
	var tries []string
	for _, path := range paths {
		w := *u
		w.Path = path
		w.RawPath = ""
		t := w.String()
		tries = append(tries, t)
		asm, err := fetchJSON[oauthex.AuthServerMeta](ctx, c, t)
		var se *statusError
		if errors.As(err, &se) && se.status >= 400 && se.status < 500 {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("authorization server metadata: %w", err)
		}
		if strings.TrimSuffix(asm.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
			return nil, fmt.Errorf("the issuer %q of the authorization server metadata does not match %q", asm.Issuer, issuer)
		}
		return asm, nil
	}
	return nil, fmt.Errorf("found no authorization server metadata for %s at %s", issuer, strings.Join(tries, " or "))
}

// fetchJSON reads a metadata document. It follows no redirect, the client
// does not.
func fetchJSON[T any](ctx context.Context, c *http.Client, u string) (*T, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("cannot reach %s: %s", u, networkDetail(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{url: u, status: resp.StatusCode}
	}
	if mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, fmt.Errorf("%s is not JSON", u)
	}
	var v T
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadata)).Decode(&v); err != nil {
		return nil, fmt.Errorf("%s is not valid metadata", u)
	}
	return &v, nil
}

// checkAuthServer checks the endpoints and the PKCE support. The issuer
// was checked against the URL it was found at.
func checkAuthServer(asm *oauthex.AuthServerMeta) error {
	for _, e := range []struct{ name, url string }{
		{"authorization endpoint", asm.AuthorizationEndpoint},
		{"token endpoint", asm.TokenEndpoint},
		{"registration endpoint", asm.RegistrationEndpoint},
	} {
		if e.url == "" {
			return fmt.Errorf("it has no %s", e.name)
		}
		if err := checkHTTPS("its "+e.name, e.url); err != nil {
			return err
		}
	}
	if !slices.Contains(asm.CodeChallengeMethodsSupported, "S256") {
		return errors.New("it does not list S256 in code_challenge_methods_supported, PKCE is needed")
	}
	return checkHTTPS("its issuer", asm.Issuer)
}

// checkHTTPS accepts an absolute https URL with a host, in printable
// ASCII only, so it is safe to print.
func checkHTTPS(what, s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || printable(s, len(s)) != s {
		return fmt.Errorf("%s %q is not an https URL", what, s)
	}
	return nil
}

// sameResource compares the resource of the metadata with the configured
// url as RFC 9728 section 3.3 says. Scheme and host compare without case
// and a default port :443 is dropped. Everything else compares exactly.
func sameResource(resource, configured string) bool {
	return normResource(resource) == normResource(configured)
}

func normResource(s string) string {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return s
	}
	scheme = strings.ToLower(scheme)
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	host, tail := strings.ToLower(rest[:end]), rest[end:]
	if scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	}
	return scheme + "://" + host + tail
}

// networkDetail returns the cause of a failed request without the URL,
// which the caller names.
func networkDetail(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "no answer in time"
		}
		return ue.Err.Error()
	}
	return err.Error()
}

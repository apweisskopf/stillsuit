package mcplogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"stillsuit/internal/mcptoken"
)

// registration is a new client.
type registration struct {
	clientID string
	// secret is empty when the server gave none.
	secret string
	// method is the token_endpoint_auth_method: mcptoken.AuthBasic,
	// mcptoken.AuthPost or mcptoken.AuthNone.
	method string
}

// register registers a new client for the redirect URI with dynamic client
// registration. It asks for no secret. A secret that comes anyway is kept,
// unless the method is none.
func register(ctx context.Context, c *http.Client, endpoint, redirect string) (registration, error) {
	// The error texts of go-sdk can quote the answer, which can hold the
	// secret. The status is recorded here instead.
	rec := &statusRecorder{base: c.Transport}
	rc := *c
	rc.Transport = rec
	meta := &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{redirect},
		ClientName:              "stillsuit",
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: mcptoken.AuthNone,
	}
	resp, err := oauthex.RegisterClient(ctx, endpoint, meta, &rc)
	if err != nil {
		if ctx.Err() != nil {
			return registration{}, ctx.Err()
		}
		var re *oauthex.ClientRegistrationError
		switch {
		case errors.As(err, &re) && printable(re.ErrorCode, 40) != "":
			msg := "the registration failed: " + printable(re.ErrorCode, 40)
			if d := printable(re.ErrorDescription, 200); d != "" {
				msg += ": " + d
			}
			return registration{}, errors.New(msg)
		case rec.status == 0:
			return registration{}, fmt.Errorf("the registration failed: cannot reach %s: %s", endpoint, networkDetail(err))
		case rec.status != http.StatusOK && rec.status != http.StatusCreated:
			return registration{}, fmt.Errorf("the registration failed: %s answered HTTP %s", endpoint, strconv.Itoa(rec.status))
		}
		return registration{}, fmt.Errorf("the registration failed: %s gave a bad answer", endpoint)
	}
	r := registration{clientID: resp.ClientID, secret: resp.ClientSecret, method: resp.TokenEndpointAuthMethod}
	switch r.method {
	case "":
		// RFC 7591 makes client_secret_basic the default. It needs a
		// secret, so a client without one is a public client.
		r.method = mcptoken.AuthBasic
		if r.secret == "" {
			r.method = mcptoken.AuthNone
		}
	case mcptoken.AuthBasic, mcptoken.AuthPost:
		if r.secret == "" {
			return registration{}, fmt.Errorf("the registration answered token_endpoint_auth_method %s without a client secret", r.method)
		}
	case mcptoken.AuthNone:
		// The server declared a public client. A secret that comes
		// anyway is dropped, so it is never sent or stored.
		r.secret = ""
	default:
		return registration{}, fmt.Errorf("the registration answered token_endpoint_auth_method %q, stillsuit supports only client_secret_basic, client_secret_post and none", printable(r.method, 60))
	}
	return r, nil
}

// statusRecorder keeps the status of the last answer.
type statusRecorder struct {
	base   http.RoundTripper
	status int
}

func (s *statusRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	base := s.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(r)
	if resp != nil {
		s.status = resp.StatusCode
	}
	return resp, err
}

// printable keeps the printable ASCII characters of s, at most n of them.
func printable(s string, n int) string {
	b := make([]byte, 0, min(len(s), n))
	for i := 0; i < len(s) && len(b) < n; i++ {
		if s[i] >= 0x20 && s[i] < 0x7f {
			b = append(b, s[i])
		}
	}
	return string(b)
}

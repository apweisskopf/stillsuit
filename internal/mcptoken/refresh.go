package mcptoken

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// ErrFormAnswer means the token endpoint answered with a form, not JSON.
var ErrFormAnswer = errors.New("the token endpoint answered with a form, not JSON")

// refreshFailure is a failed refresh. reason is a short word for the log.
// rejected is true for a rejected grant. No field holds a token, a secret
// or a body of the token endpoint.
type refreshFailure struct {
	reason   string
	rejected bool
}

// AuthStyle returns the x/oauth2 auth style of a token_endpoint_auth_method.
func AuthStyle(method string) oauth2.AuthStyle {
	if method == AuthBasic {
		return oauth2.AuthStyleInHeader
	}
	return oauth2.AuthStyleInParams
}

// Apply takes a token answer into t: the access token, a new refresh token
// if the answer has one, expires_at from now plus expires_in or zero, and
// the scope if the answer has one. x/oauth2 sets ExpiresIn only for JSON
// and sets Expiry for a form answer with expires_in, so that case is
// ErrFormAnswer and t is not changed.
func (t *Token) Apply(nt *oauth2.Token, now time.Time) error {
	if nt.ExpiresIn == 0 && !nt.Expiry.IsZero() {
		return ErrFormAnswer
	}
	t.AccessToken = nt.AccessToken
	if nt.RefreshToken != "" {
		t.RefreshToken = nt.RefreshToken
	}
	t.ExpiresAt = time.Time{}
	if nt.ExpiresIn > 0 {
		t.ExpiresAt = now.Add(time.Duration(nt.ExpiresIn) * time.Second)
	}
	if s, ok := nt.Extra("scope").(string); ok && s != "" {
		t.Scope = s
	}
	return nil
}

// refresh sends the refresh request for t with x/oauth2 and returns t with
// the answer applied. It sends the client_id, the secret if any, the
// refresh token and the resource. The AuthMethod of t says where the
// client_id and the secret go. Read accepts only the three known methods,
// so any other value cannot reach here.
func refresh(ctx context.Context, client *http.Client, t Token, now time.Time) (Token, *refreshFailure) {
	cfg := &oauth2.Config{
		ClientID:     t.ClientID,
		ClientSecret: t.ClientSecret,
		Endpoint:     oauth2.Endpoint{TokenURL: t.TokenEndpoint, AuthStyle: AuthStyle(t.AuthMethod)},
	}
	c := *client
	c.Transport = &resourceTransport{base: client.Transport, resource: t.Resource}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &c)
	nt, err := cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: t.RefreshToken}).Token()
	if err != nil {
		return Token{}, classify(err)
	}
	if err := t.Apply(nt, now); err != nil {
		return Token{}, &refreshFailure{reason: "bad-answer"}
	}
	return t, nil
}

// classify turns a refresh error into a failure without the error text of
// x/oauth2, which holds the body of the answer.
func classify(err error) *refreshFailure {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		f := &refreshFailure{reason: "http-" + strconv.Itoa(status)}
		if code := cleanCode(re.ErrorCode); code != "" {
			f.reason = code
		}
		f.rejected = re.ErrorCode == "invalid_grant" || status == http.StatusBadRequest || status == http.StatusUnauthorized
		return f
	}
	var ue *url.Error
	if errors.As(err, &ue) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return &refreshFailure{reason: "network"}
	}
	return &refreshFailure{reason: "bad-answer"}
}

// cleanCode returns an OAuth error code that is safe to log, or "".
func cleanCode(code string) string {
	if code == "" || len(code) > 40 {
		return ""
	}
	for _, ch := range code {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-' || ch == '.') {
			return ""
		}
	}
	return code
}

// resourceTransport adds the resource to the form of the refresh request.
// x/oauth2 has no option for extra fields on a refresh.
type resourceTransport struct {
	base     http.RoundTripper
	resource string
}

func (t *resourceTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.resource == "" || r.Body == nil {
		return base.RoundTrip(r)
	}
	b, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	v, err := url.ParseQuery(string(b))
	if err != nil {
		// The error can quote the form, which holds the refresh token.
		return nil, errors.New("the refresh request is not a form")
	}
	v.Set("resource", t.resource)
	body := v.Encode()
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(strings.NewReader(body))
	r2.ContentLength = int64(len(body))
	r2.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
	return base.RoundTrip(r2)
}

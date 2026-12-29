package ghproxy

import (
	"context"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const (
	// tokenMaxAge is how old the token may get before the next request
	// reads it again. gh renews a token in its last 10 minutes, so this
	// must stay below that.
	tokenMaxAge = 5 * time.Minute
	// tokenRetryAge limits reads after a 401, so a dead login does not run
	// gh for every request.
	tokenRetryAge = 5 * time.Second
)

// hostToken holds the GitHub token and reads it again from gh during the
// session, because gh logins can hold tokens that expire after hours.
type hostToken struct {
	// read is nil for a token that never changes.
	read ReadToken
	log  *lineLog

	// mu is held during a read, so there is one at a time and requests wait
	// for it.
	mu  sync.Mutex
	tok string
	// readAt is when the last read ended, also a failed one. It is zero at
	// start, because the first token can be old when the first request comes.
	readAt time.Time
}

// get returns the token. It reads it again first when the last read is maxAge
// ago or more. After an error the old token stays.
func (t *hostToken) get(maxAge time.Duration) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok == "" || t.read == nil || time.Since(t.readAt) < maxAge {
		return t.tok
	}
	// Not the request context, because killing gh while it renews a token
	// can lose the login.
	tok, err := t.read(context.Background())
	t.readAt = time.Now()
	if err != nil {
		t.log.printf("ghproxy: token-error %s", clean(err.Error()))
		return t.tok
	}
	t.log.addToken(tok)
	t.tok = tok
	return tok
}

// basicToken is the token in the Basic form that git smart HTTP wants.
func basicToken(tok string) string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + tok))
}

// authHeader returns the Authorization header for a GitHub host, "" for any
// other host.
func authHeader(host, tok string) string {
	switch host {
	case hostGit:
		// git smart HTTP on github.com wants Basic auth.
		return "Basic " + basicToken(tok)
	case hostAPI, hostUploads:
		// The REST and GraphQL API and the upload host take
		// "token <token>", like gh sends it.
		return "token " + tok
	}
	return ""
}

// authTransport adds the token to requests to GitHub. After a 401 it reads
// the token again. With a new token it repeats the request once, if the body
// can be sent again. GitHub did not run a request it answered with 401.
type authTransport struct {
	base  http.RoundTripper
	token *hostToken
}

func (a *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	tok := a.token.get(tokenMaxAge)
	resp, err := a.base.RoundTrip(withToken(req, tok))
	if err != nil || resp.StatusCode != http.StatusUnauthorized || tok == "" {
		return resp, err
	}
	next := a.token.get(tokenRetryAge)
	if next == tok {
		return resp, nil
	}
	again := withToken(req, next)
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return resp, nil
		}
		body, err := req.GetBody()
		if err != nil {
			return resp, nil
		}
		again.Body = body
	}
	resp.Body.Close()
	return a.base.RoundTrip(again)
}

// withToken returns a copy of req with the token. A RoundTripper must not
// change the request it gets.
func withToken(req *http.Request, tok string) *http.Request {
	out := req.Clone(req.Context())
	out.Header.Del("Authorization")
	if tok == "" {
		return out
	}
	if h := authHeader(req.URL.Host, tok); h != "" {
		out.Header.Set("Authorization", h)
	}
	return out
}

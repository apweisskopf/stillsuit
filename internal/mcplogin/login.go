// Package mcplogin runs the OAuth login of `stillsuit login mcp NAME`. It
// discovers the authorization server of a remote MCP server, checks its
// metadata, registers a new client, sends the developer to the browser and
// waits for the code on a loopback callback or as a pasted URL. It
// exchanges the code and writes the token file through internal/mcptoken.
// See docs/spec/mcp.md.
package mcplogin

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"golang.org/x/oauth2"

	"stillsuit/internal/mcptoken"
)

// Defaults of the timeouts.
const (
	// DefaultHTTPTimeout is the limit of each HTTP call.
	DefaultHTTPTimeout = 30 * time.Second
	// DefaultWait is how long the login waits for the browser.
	DefaultWait = 10 * time.Minute
)

// Options is the input of Run.
type Options struct {
	// Name and URL are the config entry of the server.
	Name, URL string
	// HTTP is the config of the HTTP client for the server and its
	// authorization server.
	HTTP mcptoken.HTTPConfig
	// Store holds the token files.
	Store mcptoken.Store
	// Stderr gets the URL, the prompt and the result lines.
	Stderr io.Writer
	// Paste is the terminal to read a pasted URL from. nil means no
	// terminal, then only the callback counts.
	Paste io.Reader
	// Open opens the URL in a browser. nil means OpenBrowser.
	Open func(url string)
	// Listen opens a listener of the callback. nil means net.Listen.
	Listen func(network, address string) (net.Listener, error)
	// Now is the clock. nil means time.Now.
	Now func() time.Time
	// HTTPTimeout is the limit of each HTTP call. Zero means
	// DefaultHTTPTimeout.
	HTTPTimeout time.Duration
	// Wait is how long the login waits for the browser. Zero means
	// DefaultWait.
	Wait time.Duration
}

// ErrAborted is returned when the developer ends the paste prompt with the
// end of input. The token file is not touched.
var ErrAborted = errors.New("aborted, nothing changed")

// Run logs in to the server and writes its token file. A cancel of ctx
// before the file is written returns ctx.Err(). No error holds a token, a
// code or the client secret.
func Run(ctx context.Context, o Options) error {
	if o.Open == nil {
		o.Open = OpenBrowser
	}
	if o.Listen == nil {
		o.Listen = net.Listen
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.HTTPTimeout == 0 {
		o.HTTPTimeout = DefaultHTTPTimeout
	}
	if o.Wait == 0 {
		o.Wait = DefaultWait
	}
	client, err := mcptoken.NewClient(o.HTTP)
	if err != nil {
		return err
	}
	// The limit holds for each call, also for each fetch of the
	// discovery.
	client.Timeout = o.HTTPTimeout
	l := &login{o: o, client: client, out: &lockedWriter{w: o.Stderr}}
	err = l.run(ctx)
	// A cancel after the token file is written does not undo the login.
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

type login struct {
	o      Options
	client *http.Client
	out    *lockedWriter
}

func (l *login) run(ctx context.Context) error {
	d, err := discover(ctx, l.client, l.o.URL)
	if err != nil {
		return fmt.Errorf("mcp server %s: %w", l.o.Name, err)
	}

	cb, err := startCallback(l.o.Listen)
	if err != nil {
		return err
	}
	defer cb.close()
	redirect := "http://localhost:" + strconv.Itoa(cb.port) + "/callback"

	reg, err := register(ctx, l.client, d.auth.RegistrationEndpoint, redirect)
	if err != nil {
		return fmt.Errorf("mcp server %s: %w", l.o.Name, err)
	}

	cfg := &oauth2.Config{
		ClientID:     reg.clientID,
		ClientSecret: reg.secret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   d.auth.AuthorizationEndpoint,
			TokenURL:  d.auth.TokenEndpoint,
			AuthStyle: mcptoken.AuthStyle(reg.method),
		},
		RedirectURL: redirect,
		// The full list or none. Providers reject a subset.
		Scopes: d.resource.ScopesSupported,
	}
	verifier := oauth2.GenerateVerifier()
	state := rand.Text()
	authURL := cfg.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("resource", d.resource.Resource),
	)

	resp, err := l.wait(ctx, cb, state, authURL)
	if err != nil {
		return err
	}
	if resp.errCode != "" {
		msg := fmt.Sprintf("mcp server %s: the login failed: %s", l.o.Name, resp.errCode)
		if resp.errDesc != "" {
			msg += ": " + resp.errDesc
		}
		return errors.New(msg)
	}

	exCtx := context.WithValue(ctx, oauth2.HTTPClient, l.client)
	tok, err := cfg.Exchange(exCtx, resp.code,
		oauth2.VerifierOption(verifier),
		oauth2.SetAuthURLParam("resource", d.resource.Resource),
	)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("mcp server %s: the code exchange failed: %s", l.o.Name, exchangeDetail(err))
	}
	now := l.o.Now()
	t := mcptoken.Token{
		ServerURL:     l.o.URL,
		Resource:      d.resource.Resource,
		Issuer:        d.auth.Issuer,
		TokenEndpoint: d.auth.TokenEndpoint,
		ClientID:      reg.clientID,
		ClientSecret:  reg.secret,
		AuthMethod:    reg.method,
		LoginAt:       now,
	}
	if err := t.Apply(tok, now); err != nil {
		return fmt.Errorf("mcp server %s: the code exchange failed: %w", l.o.Name, err)
	}
	if err := l.o.Store.Save(ctx, l.o.Name, t); err != nil {
		return fmt.Errorf("mcp server %s: cannot write the token file: %w", l.o.Name, err)
	}
	l.out.printf("Logged in to mcp server %s, the token is in %s\n", l.o.Name, l.o.Store.Tilde(l.o.Store.Path(l.o.Name)))
	l.out.printf("What the agent can do is what you allowed on the consent page.\n")
	return nil
}

// wait prints the URL, opens the browser and waits for the first answer
// from the callback or the paste prompt, the timeout or a cancel.
func (l *login) wait(ctx context.Context, cb *callback, state, authURL string) (authResponse, error) {
	cb.serve(state)
	l.out.printf("Open this URL in a browser to log in to mcp server %s:\n\n  %s\n\n", l.o.Name, authURL)
	l.o.Open(authURL)

	pasted := make(chan pasteResult, 1)
	var p *paster
	if l.o.Paste != nil {
		p = &paster{in: l.o.Paste, out: l.out, state: state}
		go p.run(pasted)
	} else {
		l.out.printf("Waiting for the browser.\n")
	}

	timer := time.NewTimer(l.o.Wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return authResponse{}, ctx.Err()
	case <-timer.C:
		p.done()
		return authResponse{}, fmt.Errorf("mcp server %s: no answer from the browser after %s", l.o.Name, l.o.Wait)
	case r := <-cb.result:
		cb.close()
		p.done()
		return r, nil
	case r := <-pasted:
		if r.err != nil {
			return authResponse{}, r.err
		}
		return r.resp, nil
	}
}

// exchangeDetail describes a failed code exchange without the error text of
// x/oauth2, which can quote the answer and so the code.
func exchangeDetail(err error) string {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if code := printable(re.ErrorCode, 40); code != "" {
			return "the token endpoint answered " + code
		}
		if re.Response != nil {
			return "the token endpoint answered HTTP " + strconv.Itoa(re.Response.StatusCode)
		}
		return "the token endpoint gave a bad answer"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return "cannot reach the token endpoint: " + networkDetail(err)
	}
	return "the token endpoint gave a bad answer"
}

// lockedWriter keeps the lines of the paste prompt and of the main flow
// apart.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		fmt.Fprintf(l.w, format, args...)
	}
}

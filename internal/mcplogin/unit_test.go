package mcplogin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"stillsuit/internal/mcptoken"
)

func TestRegisterAnswers(t *testing.T) {
	const secret = "fake-secret-s3cr3t"
	tests := []struct {
		name       string
		status     int
		body       string
		wantMethod string
		wantSecret string
		wantErr    string
	}{
		{"none", 201, `{"client_id":"c1","token_endpoint_auth_method":"none"}`, mcptoken.AuthNone, "", ""},
		{"no method no secret", 201, `{"client_id":"c1"}`, mcptoken.AuthNone, "", ""},
		{"no method with secret", 201, `{"client_id":"c1","client_secret":"` + secret + `"}`, mcptoken.AuthBasic, secret, ""},
		{"basic", 200, `{"client_id":"c1","client_secret":"` + secret + `","token_endpoint_auth_method":"client_secret_basic"}`, mcptoken.AuthBasic, secret, ""},
		{"post", 201, `{"client_id":"c1","client_secret":"` + secret + `","token_endpoint_auth_method":"client_secret_post"}`, mcptoken.AuthPost, secret, ""},
		{"basic without secret", 201, `{"client_id":"c1","token_endpoint_auth_method":"client_secret_basic"}`, "", "", "client_secret_basic without a client secret"},
		{"unknown method", 201, `{"client_id":"c1","client_secret":"` + secret + `","token_endpoint_auth_method":"private_key_jwt"}`, "", "", `"private_key_jwt", stillsuit supports only client_secret_basic, client_secret_post and none`},
		{"no client id", 201, `{"client_secret":"` + secret + `"}`, "", "", "gave a bad answer"},
		{"bad answer with secret", 201, `{"client_id":1,"client_secret":"` + secret + `"}`, "", "", "gave a bad answer"},
		{"error answer", 400, `{"error":"invalid_redirect_uri","error_description":"no\nloopback ` + secret + `"}`, "", "", "the registration failed: invalid_redirect_uri: noloopback " + secret},
		{"500 with body", 500, `oops ` + secret, "", "", "answered HTTP 500"},
		{"redirect", 307, ``, "", "", "answered HTTP 307"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 307 {
					w.Header().Set("Location", "/elsewhere")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := srv.Client()
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			r, err := register(context.Background(), c, srv.URL+"/register", "http://localhost:1/callback")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v, want %q", err, tc.wantErr)
				}
				// The description of an error answer is shown as given.
				if tc.name != "error answer" && strings.Contains(err.Error(), secret) {
					t.Errorf("error holds the secret: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.clientID != "c1" || r.method != tc.wantMethod || r.secret != tc.wantSecret {
				t.Errorf("got %+v", r)
			}
		})
	}
}

func TestRegisterRequest(t *testing.T) {
	var got oauthex.ClientRegistrationMetadata
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		io.WriteString(w, `{"client_id":"c1"}`)
	}))
	defer srv.Close()
	if _, err := register(context.Background(), srv.Client(), srv.URL, "http://localhost:4242/callback"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.RedirectURIs, ",") != "http://localhost:4242/callback" || got.ClientName != "stillsuit" ||
		strings.Join(got.GrantTypes, ",") != "authorization_code,refresh_token" || got.TokenEndpointAuthMethod != "none" {
		t.Errorf("request %+v", got)
	}
}

func TestSameResource(t *testing.T) {
	const cfg = "https://mcp.example.com/v2/mcp"
	for _, tc := range []struct {
		resource string
		want     bool
	}{
		{"https://mcp.example.com/v2/mcp", true},
		{"HTTPS://MCP.Example.COM/v2/mcp", true},
		{"https://mcp.example.com:443/v2/mcp", true},
		{"https://MCP.example.com:443/v2/mcp", true},
		{"https://mcp.example.com/V2/mcp", false},
		{"https://mcp.example.com/v2/mcp/", false},
		{"https://mcp.example.com/v2/mcp?x=1", false},
		{"https://mcp.example.com/v2/mcp#f", false},
		{"https://mcp.example.com:8443/v2/mcp", false},
		{"https://mcp.example.com:4430/v2/mcp", false},
		{"http://mcp.example.com/v2/mcp", false},
		{"http://mcp.example.com:443/v2/mcp", false},
		{"https://mcp.example.com", false},
		{"https://other.example.com/v2/mcp", false},
		{"mcp.example.com/v2/mcp", false},
		{"", false},
	} {
		if got := sameResource(tc.resource, cfg); got != tc.want {
			t.Errorf("sameResource(%q) = %v, want %v", tc.resource, got, tc.want)
		}
	}
	if !sameResource("https://h.example.com:443", "https://h.example.com") {
		t.Error("default port without path")
	}
}

func TestCheckAuthServer(t *testing.T) {
	good := func() *oauthex.AuthServerMeta {
		return &oauthex.AuthServerMeta{
			Issuer:                        "https://auth.example.com",
			AuthorizationEndpoint:         "https://auth.example.com/authorize",
			TokenEndpoint:                 "https://auth.example.com/token",
			RegistrationEndpoint:          "https://auth.example.com/register",
			CodeChallengeMethodsSupported: []string{"plain", "S256"},
		}
	}
	if err := checkAuthServer(good()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		f    func(*oauthex.AuthServerMeta)
		want string
	}{
		{"no authorize", func(m *oauthex.AuthServerMeta) { m.AuthorizationEndpoint = "" }, "no authorization endpoint"},
		{"http authorize", func(m *oauthex.AuthServerMeta) { m.AuthorizationEndpoint = "http://127.0.0.1/authorize" }, "authorization endpoint \"http://127.0.0.1/authorize\" is not an https URL"},
		{"plain only", func(m *oauthex.AuthServerMeta) { m.CodeChallengeMethodsSupported = []string{"plain"} }, "S256"},
		{"C1 authorize", func(m *oauthex.AuthServerMeta) { m.AuthorizationEndpoint = "https://auth.example.com/a\u009b31m" }, "authorization endpoint"},
	} {
		m := good()
		tc.f(m)
		err := checkAuthServer(m)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		} else if printable(err.Error(), 1000) != err.Error() {
			t.Errorf("%s: error not printable: %q", tc.name, err)
		}
	}
}

func TestOpener(t *testing.T) {
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	for _, tc := range []struct {
		goos string
		env  func(string) string
		want string
	}{
		{"darwin", env(), "open"},
		{"linux", env("DISPLAY", ":0"), "xdg-open"},
		{"linux", env("WAYLAND_DISPLAY", "wayland-0"), "xdg-open"},
		{"linux", env(), ""},
		{"linux", env("SSH_CONNECTION", "x"), ""},
		{"freebsd", env("DISPLAY", ":0"), ""},
	} {
		var started []string
		start := func(name string, args ...string) error {
			started = append(started, name+" "+strings.Join(args, " "))
			return errors.New("not found")
		}
		openWith(tc.goos, tc.env, start, "https://auth.example.com/authorize?x=1")
		want := []string{}
		if tc.want != "" {
			want = []string{tc.want + " https://auth.example.com/authorize?x=1"}
		}
		if strings.Join(started, "|") != strings.Join(want, "|") {
			t.Errorf("%s: started %q, want %q", tc.goos, started, want)
		}
	}
}

func TestStartDetachedMissing(t *testing.T) {
	if err := startDetached("stillsuit-no-such-opener"); err == nil {
		t.Error("no error for a missing opener")
	}
}

func TestPrintable(t *testing.T) {
	if got := printable("a\x00b\x7fcéd\te", 100); got != "abcde" {
		t.Errorf("got %q", got)
	}
	if got := printable("abcdef", 3); got != "abc" {
		t.Errorf("got %q", got)
	}
}

func TestAuthServerMetadata(t *testing.T) {
	var issuer string
	var body string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/x/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	defer srv.Close()
	issuer = srv.URL + "/x"
	ctx := context.Background()

	// The third path form, after two 404s.
	body = `{"issuer":"` + issuer + `/"}`
	if asm, err := authServerMetadata(ctx, srv.Client(), issuer); err != nil || asm.Issuer != issuer+"/" {
		t.Fatalf("got %+v, %v", asm, err)
	}

	body = `{"issuer":"https://other.example.com/x"}`
	if _, err := authServerMetadata(ctx, srv.Client(), issuer); err == nil || !strings.Contains(err.Error(), `the issuer "https://other.example.com/x" of the authorization server metadata does not match`) {
		t.Errorf("mismatch: %v", err)
	}

	// The error does not quote the body.
	body = "RAW-BODY \x1b[31m {"
	_, err := authServerMetadata(ctx, srv.Client(), issuer)
	if err == nil || !strings.Contains(err.Error(), "is not valid metadata") || strings.Contains(err.Error(), "RAW-BODY") {
		t.Errorf("bad body: %v", err)
	}

	_, err = authServerMetadata(ctx, srv.Client(), srv.URL+"/y")
	if err == nil || !strings.Contains(err.Error(), "found no authorization server metadata") {
		t.Errorf("none: %v", err)
	}
}

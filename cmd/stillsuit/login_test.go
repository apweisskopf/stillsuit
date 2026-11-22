package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"stillsuit/internal/mcplogin"
	"stillsuit/internal/mcptoken"
	"stillsuit/internal/mcptoken/fakeoauth"
	"stillsuit/internal/picker"
)

func TestParseLogin(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want Command
		code int
		msg  string
	}{
		{name: "bare", args: []string{"login"}, want: Command{Name: "login"}},
		{name: "kind", args: []string{"login", "mcp"}, want: Command{Name: "login", Kind: "mcp"}},
		{name: "name", args: []string{"login", "mcp", "atl"}, want: Command{Name: "login", Kind: "mcp", Values: []string{"atl"}}},
		{name: "config first", args: []string{"login", "--config", "c.json", "mcp", "atl"}, want: Command{Name: "login", Kind: "mcp", Values: []string{"atl"}, Config: "c.json"}},
		{name: "config between", args: []string{"login", "mcp", "--config=c.json", "atl"}, want: Command{Name: "login", Kind: "mcp", Values: []string{"atl"}, Config: "c.json"}},
		{name: "config last", args: []string{"login", "mcp", "atl", "--config", "c.json"}, want: Command{Name: "login", Kind: "mcp", Values: []string{"atl"}, Config: "c.json"}},
		{name: "config without kind", args: []string{"login", "--config=c.json"}, want: Command{Name: "login", Config: "c.json"}},
		{name: "config twice", args: []string{"login", "--config", "a", "--config=b"}, code: 2, msg: "--config given twice"},
		{name: "config empty", args: []string{"login", "--config="}, code: 2, msg: "--config needs a file path"},
		{name: "config empty value", args: []string{"login", "--config", ""}, code: 2, msg: "--config needs a file path"},
		{name: "config missing", args: []string{"login", "mcp", "--config"}, code: 2, msg: "--config needs a value"},
		{name: "help", args: []string{"login", "-h"}, want: Command{Name: "login", Help: true}},
		{name: "long help after name", args: []string{"login", "mcp", "atl", "--help"}, want: Command{Name: "login", Help: true}},
		{name: "second name", args: []string{"login", "mcp", "a", "b"}, code: 2, msg: "login takes one server name"},
		{name: "bare dash", args: []string{"login", "--"}, code: 2, msg: "login does not take --"},
		{name: "dash after name", args: []string{"login", "mcp", "a", "--", "x"}, code: 2, msg: "login does not take --"},
		{name: "unknown kind", args: []string{"login", "aws"}, code: 2, msg: `unknown kind "aws" for login, use mcp`},
		{name: "unknown word", args: []string{"login", "atl"}, code: 2, msg: `unknown kind "atl" for login`},
		{name: "session", args: []string{"login", "-s", "x", "mcp"}, code: 2, msg: "unknown flag -s"},
		{name: "long session", args: []string{"login", "--session=x"}, code: 2, msg: "unknown flag --session=x"},
		{name: "last", args: []string{"login", "mcp", "--last"}, code: 2, msg: "--last belongs to add github"},
		{name: "unknown flag", args: []string{"login", "-x"}, code: 2, msg: "unknown flag -x"},
		{name: "mcp is no kind of add", args: []string{"add", "mcp"}, code: 2, msg: `unknown kind "mcp"`},
		{name: "mcp is no kind of list", args: []string{"list", "mcp"}, code: 2, msg: `unknown kind "mcp"`},
		{name: "config is no flag of add", args: []string{"add", "--config", "c.json"}, code: 2, msg: "unknown flag --config"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseCommand(tc.args)
			if tc.code != 0 {
				ce, ok := err.(*cmdError)
				if !ok {
					t.Fatalf("got %+v, %v, want an error with code %d", got, err, tc.code)
				}
				if ce.code != tc.code || !strings.Contains(ce.msg, tc.msg) {
					t.Errorf("got code %d %q, want %d %q", ce.code, ce.msg, tc.code, tc.msg)
				}
				if tc.args[0] == "login" && ce.usage != commandUsage["login"] {
					t.Errorf("no login usage")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// --config in front of the word is a startup flag, so login is a stray arg
// of a session start and refused.
func TestLoginAfterStartupFlag(t *testing.T) {
	for _, argv := range [][]string{
		{"--config", "c.json", "login"},
		{"--config=c.json", "login", "mcp"},
		{"--rebuild-image", "login"},
	} {
		if startsCommand(argv) {
			t.Errorf("%q starts a command", argv)
		}
		_, err := parseArgs(argv)
		if err == nil || !strings.Contains(err.Error(), `unknown argument "login"`) {
			t.Errorf("%q: %v", argv, err)
		}
	}
	if !startsCommand([]string{"login"}) || !isCommandWord("login") {
		t.Error("login is not a command word")
	}
	if code := run([]string{"--config", "c.json", "login"}); code != 2 {
		t.Errorf("code %d", code)
	}
}

// loginHarness is a harness with a config file and a stub login.
type loginHarness struct {
	*harness
	calls []mcplogin.Options
	err   error
}

func newLoginHarness(t *testing.T, config string) *loginHarness {
	h := &loginHarness{harness: newHarness(t)}
	if config != "" {
		dir := filepath.Join(h.home, ".config", "stillsuit")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.env.Login = func(_ context.Context, o mcplogin.Options) error {
		h.calls = append(h.calls, o)
		return h.err
	}
	return h
}

const twoServers = `{"mcp_servers": [
  {"name": "atlassian", "url": "https://mcp.atlassian.example/v2/mcp"},
  {"name": "other", "url": "https://mcp.other.example/mcp"}
], "proxy_ca_file": "/etc/ca.pem"}`

const oneServer = `{"mcp_servers": [{"name": "atlassian", "url": "https://mcp.atlassian.example/v2/mcp"}]}`

func (h *loginHarness) wantLogin(name, url string) mcplogin.Options {
	h.t.Helper()
	if len(h.calls) != 1 {
		h.t.Fatalf("login ran %d times, stderr %q", len(h.calls), h.errb.String())
	}
	o := h.calls[0]
	if o.Name != name || o.URL != url {
		h.t.Errorf("login of %q %q, want %q %q", o.Name, o.URL, name, url)
	}
	return o
}

func TestLoginGivenName(t *testing.T) {
	h := newLoginHarness(t, twoServers)
	if code := h.run("", "login", "mcp", "other"); code != 0 {
		t.Fatalf("code %d, stderr %q", code, h.errb.String())
	}
	o := h.wantLogin("other", "https://mcp.other.example/mcp")
	if o.HTTP.ProxyCAFile != "/etc/ca.pem" {
		t.Errorf("proxy_ca_file %q", o.HTTP.ProxyCAFile)
	}
	if o.Paste != nil {
		t.Error("paste prompt without a terminal")
	}
	if o.Store.Dir != filepath.Join(h.home, ".local", "state", "stillsuit", "mcp") || o.Store.Home != h.home {
		t.Errorf("store %+v", o.Store)
	}
	if h.out.Len() != 0 {
		t.Errorf("stdout %q", h.out.String())
	}
}

func TestLoginConfigFlag(t *testing.T) {
	h := newLoginHarness(t, "")
	path := filepath.Join(h.home, "other.json")
	if err := os.WriteFile(path, []byte(oneServer), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"login", "--config", path, "mcp", "atlassian"},
		{"login", "mcp", "--config=" + path, "atlassian"},
		{"login", "mcp", "atlassian", "--config", path},
	} {
		h.calls = nil
		if code := h.run("", args...); code != 0 {
			t.Fatalf("%q: code %d, stderr %q", args, code, h.errb.String())
		}
		h.wantLogin("atlassian", "https://mcp.atlassian.example/v2/mcp")
	}
	// Without the flag the default file is read, and there is none.
	h.calls = nil
	if code := h.run("", "login", "mcp", "atlassian"); code != 2 || !strings.Contains(h.errb.String(), "the config file has no mcp_servers") {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
}

func TestLoginErrors(t *testing.T) {
	tests := []struct {
		name        string
		config      string
		interactive bool
		args        []string
		code        int
		msg         string
	}{
		{"missing config file", "", false, []string{"login", "--config", "/nonexistent/c.json", "mcp", "a"}, 1, "stillsuit: "},
		{"bad config", `{"mcp_servers": [{"name": "a", "url": "https://x.example", "extra": 1}]}`, false, []string{"login", "mcp", "a"}, 1, "config.json"},
		{"bad url", `{"mcp_servers": [{"name": "a", "url": "http://x.example"}]}`, false, []string{"login", "mcp", "a"}, 1, "https"},
		{"unknown name", twoServers, false, []string{"login", "mcp", "nope"}, 2, `unknown mcp server "nope", the config file has atlassian, other`},
		{"unknown name, no servers", `{}`, true, []string{"login", "mcp", "nope"}, 2, "the config file has no mcp_servers"},
		{"no kind without terminal", twoServers, false, []string{"login"}, 2, "login needs a kind, give mcp"},
		{"no name without terminal", oneServer, false, []string{"login", "mcp"}, 2, "login mcp needs a server name, give one of atlassian"},
		{"no server to choose", `{}`, true, []string{"login", "mcp"}, 1, "there is no mcp server to choose"},
		{"no server to choose without terminal", `{}`, false, []string{"login", "mcp"}, 1, "there is no mcp server to choose"},
		{"bad args", twoServers, true, []string{"login", "mcp", "a", "b"}, 2, "Usage: stillsuit login"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newLoginHarness(t, tc.config)
			h.env.Interactive = tc.interactive
			code := h.run("", tc.args...)
			if code != tc.code || !strings.Contains(h.errb.String(), tc.msg) {
				t.Errorf("code %d, stderr %q, want %d %q", code, h.errb.String(), tc.code, tc.msg)
			}
			if len(h.calls) != 0 {
				t.Error("login ran")
			}
		})
	}
}

func TestLoginRoot(t *testing.T) {
	h := newLoginHarness(t, oneServer)
	h.env.EUID = 0
	if code := h.run("", "login", "mcp", "atlassian"); code != 1 || !strings.Contains(h.errb.String(), "must not run as root") {
		t.Errorf("code %d, stderr %q", code, h.errb.String())
	}
	if len(h.calls) != 0 {
		t.Error("login ran")
	}
}

func TestLoginHelp(t *testing.T) {
	h := newLoginHarness(t, oneServer)
	if code := h.run("", "login", "mcp", "-h"); code != 0 || !strings.HasPrefix(h.out.String(), "Usage: stillsuit login [--config PATH] [mcp [NAME]]\n") {
		t.Errorf("code %d, stdout %q", code, h.out.String())
	}
	if len(h.calls) != 0 {
		t.Error("login ran")
	}
}

func TestLoginPrompts(t *testing.T) {
	t.Run("kind menu skipped", func(t *testing.T) {
		h := newLoginHarness(t, twoServers)
		h.env.Interactive = true
		h.script(pickItem(1))
		if code := h.run("", "login"); code != 0 {
			t.Fatalf("code %d, stderr %q", code, h.errb.String())
		}
		if len(h.menus) != 1 {
			t.Fatalf("menus %d", len(h.menus))
		}
		h.wantMenu(0, "Log in to which MCP server?",
			"atlassian  https://mcp.atlassian.example/v2/mcp",
			"other      https://mcp.other.example/mcp")
		h.wantLogin("other", "https://mcp.other.example/mcp")
		if !strings.Contains(h.errb.String(), "Using kind mcp\n") {
			t.Errorf("stderr %q", h.errb.String())
		}
		if h.calls[0].Paste == nil {
			t.Error("no paste prompt in a terminal")
		}
	})
	t.Run("one server", func(t *testing.T) {
		h := newLoginHarness(t, oneServer)
		h.env.Interactive = true
		if code := h.run("", "login", "mcp"); code != 0 {
			t.Fatalf("code %d", code)
		}
		h.wantLogin("atlassian", "https://mcp.atlassian.example/v2/mcp")
		if !strings.Contains(h.errb.String(), "Using mcp server atlassian  https://mcp.atlassian.example/v2/mcp\n") {
			t.Errorf("stderr %q", h.errb.String())
		}
	})
	t.Run("aborted menu", func(t *testing.T) {
		h := newLoginHarness(t, twoServers)
		h.env.Interactive = true
		h.script(pickErr(picker.ErrAborted))
		if code := h.run("", "login", "mcp"); code != 1 || !strings.Contains(h.errb.String(), "aborted, nothing changed") {
			t.Errorf("code %d, stderr %q", code, h.errb.String())
		}
		if len(h.calls) != 0 {
			t.Error("login ran")
		}
	})
	t.Run("interrupted menu", func(t *testing.T) {
		h := newLoginHarness(t, twoServers)
		h.env.Interactive = true
		h.script(pickErr(picker.ErrInterrupted))
		if code := h.run("", "login", "mcp"); code != 130 {
			t.Errorf("code %d", code)
		}
	})
}

func TestLoginExitCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"failed", errors.New("mcp server atlassian: the registration failed: invalid_client_metadata"), 1, "stillsuit: mcp server atlassian: the registration failed: invalid_client_metadata\n"},
		{"aborted paste", mcplogin.ErrAborted, 1, "stillsuit: aborted, nothing changed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLoginHarness(t, oneServer)
			h.err = tc.err
			if code := h.run("", "login", "mcp", "atlassian"); code != tc.code || h.errb.String() != tc.msg {
				t.Errorf("code %d, stderr %q", code, h.errb.String())
			}
		})
	}
	t.Run("interrupted", func(t *testing.T) {
		h := newLoginHarness(t, oneServer)
		ctx, cancel := context.WithCancel(context.Background())
		h.env.Login = func(ctx context.Context, o mcplogin.Options) error {
			cancel()
			return ctx.Err()
		}
		if code := h.runCtx(ctx, "", "login", "mcp", "atlassian"); code != 130 {
			t.Errorf("code %d", code)
		}
	})
}

// tinyMCP is a fake MCP server that points to the fake authorization
// server.
func tinyMCP(t *testing.T, issuer string) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, srv.URL))
			w.WriteHeader(http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource/mcp":
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"resource": srv.URL + "/mcp", "authorization_servers": []string{issuer}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The whole login through the command, against the fake authorization
// server. The browser stub follows the redirects.
func TestLoginFlow(t *testing.T) {
	f := fakeoauth.New(t)
	m := tinyMCP(t, f.URL())
	h := newLoginHarness(t, fmt.Sprintf(`{"mcp_servers": [{"name": "fake", "url": %q}]}`, m.URL+"/mcp"))
	ca := filepath.Join(h.home, "ca.pem")
	if err := os.WriteFile(ca, f.CAPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	browser := &http.Client{
		Transport:     m.Client().Transport.(*http.Transport).Clone(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       5 * time.Second,
	}
	h.env.Login = func(ctx context.Context, o mcplogin.Options) error {
		// The real system store is not used, the fake CA comes in through
		// proxy_ca_file as in the config.
		o.HTTP.Roots = x509.NewCertPool()
		o.HTTP.ProxyCAFile = ca
		o.HTTP.Proxy = func(*url.URL) (*url.URL, error) { return nil, nil }
		o.Open = func(u string) {
			go func() {
				resp, err := browser.Get(u)
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
				resp, err = browser.Get(resp.Header.Get("Location"))
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
			}()
		}
		return mcplogin.Run(ctx, o)
	}
	if code := h.run("", "login", "mcp", "fake"); code != 0 {
		t.Fatalf("code %d, stderr %q", code, h.errb.String())
	}
	store := mcptoken.NewStore(h.home, io.Discard)
	tok, err := store.Read("fake", m.URL+"/mcp")
	if err != nil || !f.Valid(tok.AccessToken) {
		t.Fatalf("token %v", err)
	}
	if !strings.Contains(h.errb.String(), "Logged in to mcp server fake, the token is in ~/.local/state/stillsuit/mcp/fake.json\n") {
		t.Errorf("stderr %q", h.errb.String())
	}
}

// TestLoginSignalHelper is the stillsuit process of TestLoginSignals.
func TestLoginSignalHelper(t *testing.T) {
	if os.Getenv("STILLSUIT_TEST_LOGIN_HELPER") != "1" {
		t.Skip("helper process")
	}
	os.Exit(run([]string{"login", "mcp", "fake"}))
}

// A login that waits for the browser ends with 130 on SIGINT, SIGTERM and
// SIGHUP.
func TestLoginSignals(t *testing.T) {
	f := fakeoauth.New(t)
	m := tinyMCP(t, f.URL())
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".config", "stillsuit")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			ca := filepath.Join(home, "ca.pem")
			if err := os.WriteFile(ca, f.CAPEM(), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := fmt.Sprintf(`{"mcp_servers": [{"name": "fake", "url": %q}], "proxy_ca_file": %q}`, m.URL+"/mcp", ca)
			if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}

			// The helper runs the real opener. A stub open and xdg-open
			// on PATH record the URL, so no browser starts on any OS.
			bin := t.TempDir()
			opened := filepath.Join(home, "opened")
			stub := fmt.Sprintf("#!/bin/sh\necho \"$1\" >> %q\n", opened)
			for _, name := range []string{"open", "xdg-open"} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(stub), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestLoginSignalHelper$")
			// DISPLAY so xdg-open runs on Linux too. No proxy.
			cmd.Env = []string{"STILLSUIT_TEST_LOGIN_HELPER=1", "HOME=" + home, "DISPLAY=:0", "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
			stderr := &syncBuffer{}
			cmd.Stderr = stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for !strings.Contains(stderr.String(), "Waiting for the browser.") {
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					t.Fatalf("no wait, stderr %q", stderr.String())
				}
				time.Sleep(10 * time.Millisecond)
			}
			for {
				if b, _ := os.ReadFile(opened); strings.Contains(string(b), "/authorize?") {
					break
				}
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					t.Fatal("the stub opener got no URL")
				}
				time.Sleep(10 * time.Millisecond)
			}
			cmd.Process.Signal(sig)
			err := cmd.Wait()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 130 {
				t.Errorf("exit %v, stderr %q", err, stderr.String())
			}
			if _, err := os.Stat(filepath.Join(home, ".local", "state", "stillsuit", "mcp", "fake.json")); !os.IsNotExist(err) {
				t.Errorf("token file: %v", err)
			}
		})
	}
}

package ghproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

const panicMsg = "stillsuit: GitHub proxy failed on this request, see the session log"

// TestPanicAnswers500 makes the upstream proxy lookup panic. It runs in the
// handler of the proxy itself for a tunnel and in the handler of an
// intercepted connection for a request, so both are covered.
func TestPanicAnswers500(t *testing.T) {
	var armed atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.proxy = func(*url.URL) (*url.URL, error) {
			if armed.Load() {
				panic("boom-value")
			}
			return nil, nil
		}
	})
	armed.Store(true)

	for url, want := range map[string]string{
		"https://api.github.com/repos/o/r":                             denyJSON(panicMsg),
		"https://github.com/o/r.git/info/refs?service=git-upload-pack": panicMsg + "\n",
	} {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if code, body := h.do(req); code != 500 || body != want {
			t.Errorf("%s: got %d %q", url, code, body)
		}
	}

	_, _, resp := h.rawConnect("codeload.github.com:443", h.basic())
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 500 || string(body) != panicMsg+"\n" {
		t.Errorf("tunnel: got %d %q", resp.StatusCode, body)
	}

	log := h.log.String()
	for _, want := range []string{"ghproxy: panic GET api.github.com /repos/o/r: boom-value", "ghproxy: panic CONNECT", "recover_test.go"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q: %s", want, log)
		}
	}
	if strings.Contains(log, testToken) {
		t.Error("token in the log")
	}
}

func TestPanicAborts(t *testing.T) {
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		logged  bool
	}{
		"abort handler": {func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, false},
		"after write": {func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "part")
			http.NewResponseController(w).Flush()
			panic("boom")
		}, true},
		"after flush": {func(w http.ResponseWriter, _ *http.Request) {
			http.NewResponseController(w).Flush()
			panic("boom")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			lg := &syncBuffer{}
			p := &Proxy{log: &lineLog{w: lg}}
			srv := httptest.NewServer(p.recovered(hostAPI, c.handler))
			defer srv.Close()

			// The request or the read of its body must fail.
			resp, err := http.Get(srv.URL)
			if err == nil {
				var body []byte
				body, err = io.ReadAll(resp.Body)
				resp.Body.Close()
				if err == nil {
					t.Errorf("complete answer %d %q", resp.StatusCode, body)
				}
			}
			// Close waits for the handler, so the log is complete.
			srv.Close()
			if got := strings.Contains(lg.String(), "ghproxy: panic"); got != c.logged {
				t.Errorf("logged = %v: %s", got, lg.String())
			}
		})
	}
}

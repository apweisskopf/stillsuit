package ghproxy

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stillsuit/internal/ca"
	"stillsuit/internal/ghproxy/rules"
)

const (
	downloadHost = "logs7.blob.example.com"
	signedURL    = "https://" + downloadHost + "/c/a%2Fb.zip?se=2030&sig=SIGNATURE%3D"
	runLogs      = "https://api.github.com/repos/o/r/actions/runs/12/logs"
)

// downloadHarness answers every request on api.github.com with a 302 to
// loc. serve answers on the download host.
func downloadHarness(t *testing.T, loc string, serve http.HandlerFunc) *harness {
	h := newHarness(t, nil)
	h.p.cfg.dialOverride[downloadHost+":443"] = h.up.srv.Listener.Addr().String()
	h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Host == downloadHost {
			serve(w, r)
			return true
		}
		if loc != "" {
			w.Header().Set("Location", loc)
		}
		w.Header().Set("X-From-API", "1")
		w.WriteHeader(http.StatusFound)
		return true
	}
	return h
}

// get reads url with credentials in the client headers.
func (h *harness) get(url string) (*http.Response, string) {
	h.t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "token dummy")
	req.Header.Set("Cookie", "c=1")
	req.Header.Set("X-Client", "1")
	resp, err := h.client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp, string(b)
}

// checkNoSignature fails when the signed URL shows up in the log or in s.
func (h *harness) checkNoSignature(s string) {
	h.t.Helper()
	for _, part := range []string{"SIGNATURE", "sig=", "se=2030", "b.zip"} {
		if strings.Contains(h.log.String()+s, part) {
			h.t.Errorf("%q in the log or answer:\n%s\n%s", part, h.log.String(), s)
		}
	}
}

func TestDownloadFollowed(t *testing.T) {
	var got atomic.Pointer[http.Request]
	h := downloadHarness(t, signedURL, func(w http.ResponseWriter, r *http.Request) {
		got.Store(r)
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("X-Ms-Request-Id", "1")
		io.WriteString(w, "zip bytes")
	})
	for _, path := range []string{"runs/12/logs", "runs/12/attempts/2/logs", "jobs/12/logs", "artifacts/12/zip"} {
		got.Store(nil)
		resp, body := h.get("https://api.github.com/repos/o/r/actions/" + path)
		r := got.Load()
		if resp.StatusCode != 200 || body != "zip bytes" || r == nil {
			t.Fatalf("%s: got %d %q", path, resp.StatusCode, body)
		}
		if r.Method != "GET" || r.RequestURI != "/c/a%2Fb.zip?se=2030&sig=SIGNATURE%3D" {
			t.Errorf("%s: download host saw %s %s", path, r.Method, r.RequestURI)
		}
		// Only what Go adds. No token, no client header.
		r.Header.Del("User-Agent")
		r.Header.Del("Connection")
		if len(r.Header) != 0 {
			t.Errorf("%s: headers at the download host: %v", path, r.Header)
		}
		if resp.Header.Get("Content-Type") != "application/zip" || resp.Header.Get("Content-Length") != "9" {
			t.Errorf("%s: headers lost: %v", path, resp.Header)
		}
		for _, k := range []string{"Set-Cookie", "X-Ms-Request-Id", "Location", "X-From-API"} {
			if resp.Header.Get(k) != "" {
				t.Errorf("%s: header %s passed on", path, k)
			}
		}
	}
	if n := strings.Count(h.log.String(), "ghproxy: download "+downloadHost+":443\n"); n != 4 {
		t.Errorf("want 4 download lines, got %d:\n%s", n, h.log.String())
	}
	h.checkNoSignature("")
}

func TestOtherAnswersPassAsIs(t *testing.T) {
	h := downloadHarness(t, signedURL, func(http.ResponseWriter, *http.Request) {
		t.Error("download host called")
	})
	for _, path := range []string{"actions/runs/x/logs", "actions/runs/12/logs/more", "actions/artifacts/12/tar", "zipball/main"} {
		resp, _ := h.get("https://api.github.com/repos/o/r/" + path)
		if resp.StatusCode != 302 || resp.Header.Get("Location") != signedURL {
			t.Errorf("%s: got %d %v", path, resp.StatusCode, resp.Header)
		}
	}
	// Any status but 302 on a download path.
	for _, code := range []int{200, 301, 307, 404, 410} {
		h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
			w.Header().Set("Location", signedURL)
			w.WriteHeader(code)
			io.WriteString(w, "from api")
			return true
		}
		if resp, body := h.get(runLogs); resp.StatusCode != code || body != "from api" {
			t.Errorf("%d: got %d %q", code, resp.StatusCode, body)
		}
	}
}

func TestDownloadBadTarget(t *testing.T) {
	h := downloadHarness(t, "", nil)
	const query = "/b.zip?sig=SIGNATURE"
	for name, loc := range map[string]string{
		"missing":       "",
		"relative":      query,
		"http":          "http://" + downloadHost + query,
		"other port":    "https://" + downloadHost + ":8443" + query,
		"userinfo":      "https://u:SIGNATURE@" + downloadHost + query,
		"unparsable":    "https://" + downloadHost + "/%zz" + query,
		"loopback":      "https://127.0.0.1" + query,
		"loopback IPv6": "https://[::1]" + query,
		"short IPv4":    "https://127.1" + query,
		"hex IPv4":      "https://0x7f.0x1" + query,
		"localhost":     "https://LOCALHOST." + query,
		"sub localhost": "https://a.localhost" + query,
	} {
		h.up.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Host != hostAPI {
				t.Errorf("%s: %s called", name, r.Host)
			}
			if loc != "" {
				w.Header().Set("Location", loc)
			}
			w.WriteHeader(http.StatusFound)
			return true
		}
		resp, body := h.get(runLogs)
		if resp.StatusCode != 502 || !strings.HasPrefix(body, `{"message":"stillsuit: GitHub proxy could not download`) {
			t.Errorf("%s: got %d %q", name, resp.StatusCode, body)
		}
		h.checkNoSignature(body)
	}
	if n := strings.Count(h.log.String(), "ghproxy: download-error "); n != 12 {
		t.Errorf("got %d download-error lines:\n%s", n, h.log.String())
	}
}

func TestDownloadUnknownCA(t *testing.T) {
	h := downloadHarness(t, signedURL, nil)
	otherCA, err := ca.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.p.cfg.dialOverride[downloadHost+":443"] = newUpstream(t, otherCA).srv.Listener.Addr().String()
	resp, body := h.get(runLogs)
	if resp.StatusCode != 502 || !strings.Contains(body, downloadHost+": the request failed") {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
	h.checkNoSignature(body)
}

// TestDownloadAddrCheck covers a name that resolves to loopback. The dial
// of the download transport must run the check of the tunnels.
func TestDownloadAddrCheck(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.p.download.DialContext(context.Background(), "tcp", "127.0.0.1:443")
	var pe *policyError
	if !errors.As(err, &pe) {
		t.Errorf("got %v", err)
	}
}

func TestDownloadHostAnswers(t *testing.T) {
	var code int
	h := downloadHarness(t, signedURL, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", signedURL)
		w.WriteHeader(code)
		io.WriteString(w, "from host")
	})
	for _, code = range []int{403, 404, 500} {
		if resp, body := h.get(runLogs); resp.StatusCode != code || body != "from host" {
			t.Errorf("%d: got %d %q", code, resp.StatusCode, body)
		}
	}
	for _, code = range []int{101, 301, 302, 307} {
		resp, body := h.get(runLogs)
		if resp.StatusCode != 502 || !strings.Contains(body, "second redirect") || resp.Header.Get("Location") != "" {
			t.Errorf("%d: got %d %q", code, resp.StatusCode, body)
		}
		h.checkNoSignature(body)
	}
	// Nothing listens there.
	h.p.cfg.dialOverride[downloadHost+":443"] = "127.0.0.1:1"
	resp, body := h.get(runLogs)
	if resp.StatusCode != 502 || !strings.Contains(body, downloadHost+": the request failed") {
		t.Errorf("no connection: got %d %q", resp.StatusCode, body)
	}
	h.checkNoSignature(body)
}

func TestDownloadNeedsRule(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.Rules = rules.Config{HasSection: true, Rules: []rules.Rule{{Match: "o/other", Permission: rules.PermRead}}}
	})
	if resp, _ := h.get(runLogs); resp.StatusCode != 403 || len(h.up.requests()) != 0 {
		t.Errorf("got %d, upstream saw %d", resp.StatusCode, len(h.up.requests()))
	}
}

// TestDownloadStreamsAndCancels reads the first bytes while the host still
// sends, then drops the client.
func TestDownloadStreamsAndCancels(t *testing.T) {
	gone := make(chan struct{})
	h := downloadHarness(t, signedURL, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(gone)
	})
	resp, err := h.client().Get(runLogs)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, b); err != nil || string(b) != "first" {
		t.Errorf("got %q, %v", b, err)
	}
	resp.Body.Close()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Error("the download goes on without a client")
	}
}

func TestDownloadUpstreamProxy(t *testing.T) {
	routes := map[string]string{}
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte("puser:ppass"))
	paddr, targets := fakeUpstreamProxy(t, auth, routes)
	h := downloadHarness(t, signedURL, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "zip") })
	h.p.proxyFor = func(*url.URL) (*url.URL, error) { return url.Parse("http://puser:ppass@" + paddr) }
	h.p.cfg.dialOverride = nil
	routes["api.github.com:443"] = h.up.srv.Listener.Addr().String()
	routes[downloadHost+":443"] = routes["api.github.com:443"]
	if resp, body := h.get(runLogs); resp.StatusCode != 200 || body != "zip" {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
	if got := strings.Join(*targets, ","); got != "api.github.com:443,"+downloadHost+":443" {
		t.Errorf("upstream proxy saw %s", got)
	}
}

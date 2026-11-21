//go:build integration

package app

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/mcpproxy"
	"stillsuit/internal/mcpproxy/fakemcp"
	"stillsuit/internal/mcptoken"
	"stillsuit/internal/mcptoken/fakeoauth"
)

// testMCPSession starts a session with a fake MCP server and calls it from
// the container through ~/.claude.json. The token file is in the real state
// dir of the host under a test name. The fake server is trusted through
// the roots of the proxy config, not proxy_ca_file, so the image stays the
// shared test image.
func testMCPSession(t *testing.T, h *sessionHarness) {
	name := fmt.Sprintf("stillsuit-test-mcp-%x", rand.Uint32())
	oauth := fakeoauth.New(t)
	mcp := fakemcp.New(t, oauth.Valid)
	id, _ := oauth.Register("http://127.0.0.1:1/callback")
	access, refresh := oauth.Issue(id, mcp.URL())
	store := mcptoken.NewStore(h.home, nil)
	err := store.Save(context.Background(), name, mcptoken.Token{
		ServerURL: mcp.URL(), Resource: mcp.URL(), Issuer: oauth.URL(),
		TokenEndpoint: oauth.TokenEndpoint(), ClientID: id, AuthMethod: oauth.AuthMethod(id),
		AccessToken: access, RefreshToken: refresh,
		ExpiresAt: time.Now().Add(time.Hour), LoginAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Remove(store.Path(name))
		os.Remove(store.LockPath(name))
	})
	h.mcpServers = []config.MCPServer{{Name: name, URL: mcp.URL()}}
	h.editSteps = func(st *steps) {
		real := st.startMCPProxy
		st.startMCPProxy = func(c mcpproxy.Config) (mcpProxy, error) {
			c.HTTP.Roots = mcp.Roots()
			return real(c)
		}
	}
	defer func() { h.mcpServers, h.editSteps = nil, nil }()

	script := `
python3 -I - <<'PY'
import json, os, urllib.request
c = json.load(open(os.path.expanduser('~/.claude.json')))['mcpServers']['` + name + `']
print('type=' + c['type'])
body = b'{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
h = dict(c['headers'])
h['Content-Type'] = 'application/json'
r = urllib.request.urlopen(urllib.request.Request(c['url'], data=body, headers=h))
print('status=%d' % r.status)
PY
cat "$HOME/.claude.json"
`
	rc := rules.Config{HasSection: true}
	out, logData, _ := h.run(t, fakegithub.New(t), rc, script)
	for _, want := range []string{"type=http", "status=200"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, access) || strings.Contains(logData, access) || strings.Contains(logData, refresh) {
		t.Error("a token is in the output or the log")
	}
	reqs := mcp.Requests()
	if len(reqs) == 0 || reqs[0].Token != access || reqs[0].Header.Get(mcpproxy.KeyHeader) != "" {
		t.Errorf("upstream requests: %+v", reqs)
	}
	if !strings.Contains(logData, "mcp: allow POST "+name+" 200") {
		t.Errorf("log lacks the allow line:\n%s", logData)
	}
	if !strings.Contains(h.stderr, "stillsuit: MCP servers: "+name) {
		t.Errorf("stderr:\n%s", h.stderr)
	}
}

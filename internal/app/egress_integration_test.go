//go:build integration

package app

import (
	"context"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"stillsuit/internal/egress"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/ghproxy/rules"
)

// testEgressSession runs a session with an egress list. A listed host
// loopback port opens, an unlisted one stays blocked, and git reaches the
// fake GitHub through the GitHub proxy. The holder is gone after the stop,
// the deny log dir stays.
func testEgressSession(t *testing.T, h *sessionHarness) {
	listed, unlisted := acceptPort(t), acceptPort(t)
	var holder egress.Holder
	h.egress = egressList(t, "localhost:"+listed)
	h.editSteps = func(st *steps) {
		startReal := st.startHolder
		st.startHolder = func(ctx context.Context, hd egress.Holder, e []egress.Entry) error {
			holder = hd
			return startReal(ctx, hd, e)
		}
	}
	defer func() { h.egress, h.editSteps = nil, nil }()
	// Blocked TCP is dropped, so the unlisted port waits for the timeout.
	script := `
reach() { timeout 3 bash -c "exec 3<>/dev/tcp/host.containers.internal/$1"; }
reach ` + listed + ` && echo listed_open
reach ` + unlisted + ` || echo unlisted_blocked
git ls-remote ` + fakegithub.RepoURL + ` HEAD && echo LSREMOTE_OK
`
	out, logData, _ := h.run(t, fakegithub.New(t), rules.Config{HasSection: true, Rules: []rules.Rule{{Match: fakegithub.Repo, Permission: rules.PermRead}}}, script)

	for _, want := range []string{"listed_open", "unlisted_blocked", "LSREMOTE_OK"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	for _, want := range []string{"egress: list localhost:" + listed + "\n", "egress: filter " + holder.Name + " ready\n"} {
		if !strings.Contains(logData, want) {
			t.Errorf("log lacks %q", want)
		}
	}
	if err := exec.Command("podman", "container", "exists", holder.Name).Run(); err == nil {
		t.Error("the holder still exists")
	}
	if fi, err := os.Stat(holder.LogDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("deny log dir %s: %v %v", holder.LogDir, fi, err)
	}
	if b, err := os.ReadFile(holder.LogDir + "/decisions.jsonl"); err != nil || !strings.Contains(string(b), unlisted) {
		t.Errorf("the decision log lacks the unlisted port %s: %v", unlisted, err)
	}
}

// requireRootless fails the test unless podman runs rootless, so a rootful
// podman does not look like a passed suite.
func requireRootless(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("podman", "info", "--format", "{{.Host.Security.Rootless}}").Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Fatal("stillsuit needs rootless podman")
	}
}

// acceptPort accepts and closes connections on a host loopback port. It
// returns the port.
func acceptPort(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

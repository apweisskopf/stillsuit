package sshagent

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

func TestCheckHostAgent(t *testing.T) {
	old := hostAgentTimeout
	hostAgentTimeout = 200 * time.Millisecond
	t.Cleanup(func() { hostAgentTimeout = old })

	if _, err := CheckHostAgent(""); err == nil || !strings.Contains(err.Error(), "SSH_AUTH_SOCK") {
		t.Errorf("empty socket: %v", err)
	}

	missing := filepath.Join(sockDir(t), "none.sock")
	if _, err := CheckHostAgent(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("missing socket: %v", err)
	}

	silent := serveUnix(t, func(c net.Conn) { io.Copy(io.Discard, c) })
	start := time.Now()
	if _, err := CheckHostAgent(silent); err == nil || !strings.Contains(err.Error(), silent) {
		t.Errorf("silent agent: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("silent agent took %v", d)
	}

	kr := agent.NewKeyring()
	sock := serveUnix(t, func(c net.Conn) { agent.ServeAgent(kr, c) })
	if n, err := CheckHostAgent(sock); err != nil || n != 0 {
		t.Errorf("no keys: %d %v", n, err)
	}
	for range 2 {
		_, priv, _ := ed25519.GenerateKey(rand.Reader)
		if err := kr.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := CheckHostAgent(sock); err != nil || n != 2 {
		t.Errorf("two keys: %d %v", n, err)
	}

	bad := serveUnix(t, func(c net.Conn) { readMsg(c); writeMsg(c, []byte{5}) })
	if _, err := CheckHostAgent(bad); err == nil {
		t.Error("failure reply: no error")
	}

	if hostAgentTimeout = old; old != 5*time.Second {
		t.Errorf("timeout is %v, want 5s", old)
	}
}

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/egress"
)

func egressList(t *testing.T, entries ...string) []config.EgressEntry {
	t.Helper()
	var l []config.EgressEntry
	for _, s := range entries {
		e, err := config.ParseEgressEntry(s)
		if err != nil {
			t.Fatal(err)
		}
		l = append(l, e)
	}
	return l
}

func sshHosts(t *testing.T, entries ...string) []config.SSHHost {
	t.Helper()
	var l []config.SSHHost
	for _, s := range entries {
		h, err := config.ParseSSHHost(s)
		if err != nil {
			t.Fatal(err)
		}
		l = append(l, h)
	}
	return l
}

// testEgress is an egress list for tests that need any entry.
var testEgress = []config.EgressEntry{{Host: "api.anthropic.com", Port: 443}}

func TestRunEgress(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.logPath = filepath.Join(t.TempDir(), "20260101T000000-0a1b2c3d.log")
	list := egressList(t, "localhost:3128", "git.example.com", "db.example.com:5432")
	e := newMCPEnv(t)
	e.r = r
	stubPodman(t, "")
	// The policy file is gone after the stop, so the add runs in the session.
	var policy, items []byte
	r.onRun = func() {
		k, _ := r.controlConfig.Kinds.Get(control.KindEgress)
		k.Add(t.Context(), json.RawMessage(`{"entries":["added.test"]}`))
		policy, _ = os.ReadFile(filepath.Join(r.holder.PolicyDir, "policy.yaml"))
		items, _ = k.List()
	}
	m := doMiseStart(t, r, project, t.Context(), func(o *Options) {
		e.login("a", time.Hour, true)
		o.Egress, o.ProxyCAFile, o.MCPServers = list, e.ca, []config.MCPServer{{Name: "a", URL: mcpURL}}
	})
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	network := container.JoinNetwork("stillsuit-test")
	if r.holder.Name != "stillsuit-test" || !reflect.DeepEqual(r.installSpec.Network, network) || !reflect.DeepEqual(r.spec.Network, network) {
		t.Errorf("holder %s, install network %v, session network %v", r.holder.Name, r.installSpec.Network, r.spec.Network)
	}
	// Loopback entries get the host address. The ports the services listen
	// on follow the list. An add keeps them.
	want := []egress.Entry{{Host: "192.0.2.2", Port: 3128}, {Host: "git.example.com"}, {Host: "db.example.com", Port: 5432}}
	kept := []string{"added.test", "192.0.2.2:3128"}
	for _, ln := range []net.Listener{r.proxyConfig.Listener, r.filterConfig.Listener, r.mcpConfig.Listener} {
		p := ln.Addr().(*net.TCPAddr).AddrPort().Port()
		want = append(want, egress.Entry{Host: "192.0.2.2", Port: p})
		kept = append(kept, fmt.Sprintf("192.0.2.2:%d", p))
	}
	if !reflect.DeepEqual(r.holderEntries, want) {
		t.Errorf("entries %v, want %v", r.holderEntries, want)
	}
	for _, w := range kept {
		if !strings.Contains(string(policy), w) {
			t.Errorf("policy after the add lacks %s: %s", w, policy)
		}
	}
	if !strings.Contains(string(items), r.holder.LogDir) {
		t.Errorf("list %s", items)
	}
	logDir := strings.TrimSuffix(r.logPath, ".log") + "-egress"
	if fi, err := os.Stat(logDir); err != nil || fi.Mode().Perm() != 0o700 || r.holder.LogDir != logDir {
		t.Errorf("deny log dir %s: %v %v", r.holder.LogDir, fi, err)
	}
	if r.holder.PolicyDir != filepath.Join(r.session.Dir, "egress") {
		t.Errorf("policy dir %s", r.holder.PolicyDir)
	}
	for _, want := range []string{"egress: list localhost:3128 git.example.com db.example.com:5432\n", "egress: filter stillsuit-test ready\n"} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("log lacks %q", want)
		}
	}
}

func TestAutoEgress(t *testing.T) {
	const claude = "api.anthropic.com:443=claude"
	tfcHosts := []string{"app.terraform.io:443=tfc", "archivist.terraform.io:443=tfc", "registry.terraform.io:443=tfc", "releases.hashicorp.com:443=tfc"}
	for _, tc := range []struct {
		name string
		gl   *config.GitLab
		ssh  []string
		tfc  bool
		want []string
	}{
		{"claude only", nil, nil, false, []string{claude}},
		{"gitlab with a context root", &config.GitLab{Host: "gitlab.example.com", Root: "git"}, nil, false, []string{claude, "gitlab.example.com:443=gitlab"}},
		{"ssh ports", nil, []string{"git@A.example.com", "git@b.example.com:2222", "git@10.1.2.3"}, false,
			[]string{claude, "a.example.com:22=ssh git@A.example.com", "b.example.com:2222=ssh git@b.example.com:2222", "10.1.2.3:22=ssh git@10.1.2.3"}},
		{"tfc", nil, nil, true, append([]string{claude}, tfcHosts...)},
		{"shared entry", &config.GitLab{Host: "git.example.com"}, []string{"a@git.example.com:443", "b@git.example.com:443"}, false,
			[]string{claude, "git.example.com:443=gitlab, ssh a@git.example.com:443, ssh b@git.example.com:443"}},
		{"no entry", &config.GitLab{Host: "localhost"}, []string{"a@localhost", "a@127.1.2.3", "a@Host.Containers.internal", "a@host.docker.internal", "a@169.254.1.2", "a@0.0.0.0", "a@224.0.0.1"}, false, []string{claude}},
	} {
		var got []string
		auto := autoEgress(tc.gl, sshHosts(t, tc.ssh...), tc.tfc)
		for _, e := range auto.list {
			got = append(got, egressString(e)+"="+auto.services[e.Key()])
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The start opens the automatic entries next to the list, and add ssh and add
// tfc follow. With auto_egress false, and with open egress, neither happens.
func TestRunAutoEgress(t *testing.T) {
	stubPodman(t, "")
	for _, tc := range []struct {
		auto, open bool
		log        string
	}{
		{true, false, "egress: list db.example.com:5432\negress: auto api.anthropic.com:443 gitlab.example.com:443 git.example.com:22 app.terraform.io:443 archivist.terraform.io:443 registry.terraform.io:443 releases.hashicorp.com:443\n"},
		{false, false, "egress: list db.example.com:5432\negress: auto (empty)\n"},
		{true, true, ""},
	} {
		r, project := newMiseRecorder(t)
		// add ssh without args fails, and the policy is written all the same.
		var policy []byte
		r.onRun = func() {
			k, _ := r.controlConfig.Kinds.Get(control.KindSSH)
			k.Add(t.Context(), nil)
			policy, _ = os.ReadFile(filepath.Join(r.holder.PolicyDir, "policy.yaml"))
		}
		m := doMiseStart(t, r, project, t.Context(), func(o *Options) {
			o.Egress, o.SSHHosts = egressList(t, "db.example.com:5432"), sshHosts(t, "git@git.example.com")
			o.GitLab, o.TFCTeams = &config.GitLab{Host: "gitlab.example.com"}, []config.TFCTeam{{Org: "o", Name: "a"}}
			o.AutoEgress, o.EgressOpen = tc.auto, tc.open
		})
		if m.err != nil || !strings.Contains(r.log.String(), tc.log) {
			t.Errorf("%+v: err %v, log:\n%s", tc, m.err, r.log.String())
		}
		follows := tc.auto && !tc.open
		if got := slices.Contains(r.holderEntries, egress.Entry{Host: "git.example.com", Port: 22}); got != follows {
			t.Errorf("%+v: policy %v", tc, r.holderEntries)
		}
		if got := strings.Contains(string(policy), "gitlab.example.com"); got != follows {
			t.Errorf("%+v: policy after a change %s", tc, policy)
		}
		for _, name := range []string{control.KindSSH, control.KindTFC} {
			k, _ := r.controlConfig.Kinds.Get(name)
			if _, ok := k.(*followedKind); ok != follows {
				t.Errorf("%+v: %s kind %T", tc, name, k)
			}
		}
	}
}

// A holder that is not ready ends the start and names the filter log.
func TestRunEgressNotReady(t *testing.T) {
	r := &recorder{failAt: "holder"}
	code, err, _ := doRun(t, r, t.Context())
	if code != 1 || err == nil || !strings.Contains(err.Error(), "see the filter log in "+r.holder.LogDir) {
		t.Fatalf("code=%d err=%v", code, err)
	}
}

// A failed mise install names the deny log.
func TestRunEgressMiseFails(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.installCode, r.installErr = container.ExitMise, errors.New("mise failed")
	m := doMiseStart(t, r, project, t.Context(), nil)
	if m.code != container.ExitMise || m.err == nil || !strings.Contains(m.err.Error(), "see the blocked targets in "+r.holder.LogDir) {
		t.Errorf("code=%d err=%v", m.code, m.err)
	}
}

// With open egress no holder runs, and both containers get the open network.
func TestRunEgressOpen(t *testing.T) {
	stubPodman(t, "")
	r, project := newMiseRecorder(t)
	m := doMiseStart(t, r, project, t.Context(), func(o *Options) { o.EgressOpen = true })
	if m.err != nil || contains(r.events, "egress net") || contains(r.events, "holder") {
		t.Fatalf("err=%v events: %v", m.err, r.events)
	}
	network := container.OpenNetwork(container.HostPlatform(t.Context()))
	if !reflect.DeepEqual(r.installSpec.Network, network) || !reflect.DeepEqual(r.spec.Network, network) {
		t.Errorf("install network %v, session network %v", r.installSpec.Network, r.spec.Network)
	}
}

func TestParseMachineNet(t *testing.T) {
	en, err := parseMachineNet("search dns.podman\nnameserver 169.254.1.1\nnameserver 10.0.0.1\n" +
		"127.0.0.1 localhost\n# 1.2.3.4 host.containers.internal\n192.168.127.254 host.containers.internal host.docker.internal\n")
	if err != nil || en.resolver.String() != "169.254.1.1:53" || en.host.String() != "192.168.127.254" {
		t.Errorf("got %+v, %v", en, err)
	}
	if _, err := parseMachineNet("nameserver fe80::1\n192.168.127.254 host.containers.internal\n"); err == nil ||
		!strings.Contains(err.Error(), "resolver") {
		t.Errorf("IPv6 resolver: %v", err)
	}
}

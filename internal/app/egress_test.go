package app

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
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

// testEgress is an egress list for tests that need any entry.
var testEgress = []config.EgressEntry{{Host: "api.anthropic.com", Port: 443}}

func TestRunEgress(t *testing.T) {
	r, project := newMiseRecorder(t)
	r.logPath = filepath.Join(t.TempDir(), "20260101T000000-0a1b2c3d.log")
	list := egressList(t, "localhost:3128", "git.example.com", "db.example.com:5432")
	m := doMiseStart(t, r, project, t.Context(), func(o *Options) { o.Egress = list })
	if m.err != nil || m.code != 0 {
		t.Fatalf("code=%d err=%v", m.code, m.err)
	}
	network := container.JoinNetwork("stillsuit-test")
	if r.holder.Name != "stillsuit-test" || !reflect.DeepEqual(r.installSpec.Network, network) || !reflect.DeepEqual(r.spec.Network, network) {
		t.Errorf("holder %s, install network %v, session network %v", r.holder.Name, r.installSpec.Network, r.spec.Network)
	}
	// Loopback entries get the host address. The ports of the GitHub proxy
	// and the SSH agent filter follow the list.
	e := r.holderEntries
	if len(e) != 5 || !reflect.DeepEqual(e[:3], []egress.Entry{{Host: "192.0.2.2", Port: 3128}, {Host: "git.example.com"}, {Host: "db.example.com", Port: 5432}}) ||
		e[3].Host != "192.0.2.2" || e[4].Host != "192.0.2.2" || e[3].Port == 0 || e[4].Port == 0 {
		t.Errorf("entries: %v", e)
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

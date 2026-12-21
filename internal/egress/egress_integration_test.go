//go:build integration

package egress

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestHolderIntegration starts a holder, joins a client container to it and
// checks the policy forms, a name add and the decision log. It never leaves
// the host: a fake resolver answers every name with the host address.
func TestHolderIntegration(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("builds its own pasta args, Linux only")
	}
	skipWithoutRootlessPasta(t)
	// g0efilter refuses a name that resolves to a link-local address, and
	// the host address of a session on Linux is link-local. So the test
	// maps the host loopback to a private address of its own.
	const hostAddr = "10.89.7.2"
	pasta := "pasta:--map-gw,-4,-a,10.89.7.3,-n,16,-g," + hostAddr
	open, closed := listenPort(t), listenPort(t)

	id := fmt.Sprint(time.Now().UnixNano())
	h := Holder{Name: "stillsuit-test-egress-" + id, SessionLabel: "stillsuit-test.session=" + id,
		NetworkArgs: []string{"--network", pasta},
		Resolver:    netip.AddrPortFrom(netip.MustParseAddr(hostAddr), fakeResolver(t, hostAddr)),
		PolicyDir:   t.TempDir(), LogDir: t.TempDir()}
	client := h.Name + "-client"
	// podman refuses to remove the holder while the client exists.
	t.Cleanup(func() {
		exec.Command("podman", "rm", "-f", "-t", "0", client).Run()
		exec.Command("podman", "rm", "-f", "-t", "0", h.Name).Run()
	})

	if err := h.Start(t.Context(), []Entry{{Host: "svc.test", Port: open}}); err != nil {
		t.Fatal(err)
	}
	if err := h.Ready(t.Context(), time.Now().Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("podman", "run", "-d", "--name", client, "--network", "container:"+h.Name,
		"docker.io/library/debian:trixie-slim", "sleep", "300").CombinedOutput(); err != nil {
		t.Fatalf("client: %v: %s", err, out)
	}
	// Blocked TCP is dropped, so a closed port waits for the timeout.
	reach := func(host string, port uint16) bool {
		return exec.Command("podman", "exec", client, "timeout", "1", "bash", "-c",
			fmt.Sprintf("exec 3<>/dev/tcp/%s/%d", host, port)).Run() == nil
	}
	if !reach("svc.test", open) {
		t.Error("a name with a port does not open its port")
	}
	if reach("svc.test", closed) {
		t.Error("a name with a port opens another port")
	}

	// A name without a port opens every port.
	if err := h.Apply(t.Context(), []Entry{{Host: "svc.test", Port: open}, {Host: "new.test"}}); err != nil {
		t.Fatal(err)
	}
	added := false
	for end := time.Now().Add(4 * time.Second); !added && time.Now().Before(end); {
		added = reach("new.test", closed)
	}
	if !added {
		t.Error("the added name does not apply")
	}
	// g0efilter also polls the policy every 5 s, so check that the SIGHUP
	// came through.
	if b, _ := os.ReadFile(h.LogDir + "/g0efilter.log"); !strings.Contains(string(b), "policy.reload_requested signal=SIGHUP") {
		t.Error("no reload on SIGHUP in the g0efilter log")
	}

	fi, err := os.Stat(h.LogDir + "/decisions.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if uid := fi.Sys().(*syscall.Stat_t).Uid; uid != uint32(os.Getuid()) || fi.Mode().Perm() != 0o600 {
		t.Errorf("decision log uid %d mode %v, want %d 0600", uid, fi.Mode().Perm(), os.Getuid())
	}
}

// skipWithoutRootlessPasta skips unless podman runs rootless and has pasta.
func skipWithoutRootlessPasta(t *testing.T) {
	t.Helper()
	out, err := exec.Command("podman", "info", "--format", "{{.Host.Security.Rootless}} {{.Host.Pasta.Executable}}").Output()
	if err != nil {
		t.Skipf("podman info: %v", err)
	}
	if f := strings.Fields(string(out)); len(f) != 2 || f[0] != "true" {
		t.Skipf("podman is not rootless or has no pasta: %s", out)
	}
}

// listenPort accepts and closes connections on a host loopback port.
func listenPort(t *testing.T) uint16 {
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
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// fakeResolver answers an A query for any name with addr and every other
// query with no answer. It returns its port on the host loopback.
func fakeResolver(t *testing.T, addr string) uint16 {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	ip := netip.MustParseAddr(addr).As4()
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := buf[:n]
			i := 12
			for i < n && q[i] != 0 {
				i += int(q[i]) + 1
			}
			if i+5 > n {
				continue
			}
			// The id, then flags: a response with recursion.
			r := append([]byte{q[0], q[1], 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0}, q[12:i+5]...)
			if q[i+1] == 0 && q[i+2] == 1 {
				r[7] = 1
				// A pointer to the name in the question, type A, class IN, TTL 60.
				r = append(r, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, ip[0], ip[1], ip[2], ip[3])
			}
			pc.WriteTo(r, from)
		}
	}()
	return uint16(pc.LocalAddr().(*net.UDPAddr).Port)
}

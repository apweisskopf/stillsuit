//go:build integration

package app

import (
	"context"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/egress"
	"stillsuit/internal/ghproxy/fakegithub"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/sshagent"
)

// testEgressSession runs a session with no egress list. A host loopback
// port off the list is blocked until it is added, and git reaches the fake
// GitHub through the GitHub proxy. The holder is gone after the stop, the
// deny log dir stays.
func testEgressSession(t *testing.T, h *sessionHarness) {
	port := acceptPort(t, "127.0.0.1")
	var holder egress.Holder
	h.autoEgress = true
	h.editSteps = func(st *steps) {
		startReal := st.startHolder
		st.startHolder = func(ctx context.Context, hd egress.Holder, e []egress.Entry) error {
			holder = hd
			return startReal(ctx, hd, e)
		}
	}
	addErr := addWhenBlocked(t, h, port, control.KindEgress, EgressArgs{[]string{"localhost:" + port}})
	defer func() { h.autoEgress, h.editSteps, h.started = false, nil, nil }()
	// Blocked TCP is dropped, so a blocked port waits for the timeout, and
	// a refused connection would fail at once. The filter applies the add
	// with no confirmation, so the container polls until the port opens.
	// On Linux the container has the address of the host, so a connect to it
	// is refused by the container itself and says nothing about the filter.
	lanCheck, lanWant := "", ""
	if runtime.GOOS != "linux" {
		lanCheck = `timeout 3 bash -c "exec 3<>/dev/tcp/` + lanAddr(t) + `/` + port + `"; echo lan_$?`
		lanWant = "lan_124\n"
	}
	script := `
reach() { timeout 3 bash -c "exec 3<>/dev/tcp/host.containers.internal/$1"; }
reach ` + port + ` || echo blocked
for i in 1 2 3 4 5; do reach ` + port + ` && echo opened_after_add && break; done
` + lanCheck + `
git ls-remote ` + fakegithub.RepoURL + ` HEAD && echo LSREMOTE_OK
`
	out, logData, _ := h.run(t, fakegithub.New(t), rules.Config{HasSection: true, Rules: []rules.Rule{{Match: fakegithub.Repo, Permission: rules.PermRead}}}, script)

	if err := <-addErr; err != nil {
		t.Errorf("add egress: %v", err)
	}
	for _, want := range []string{"blocked\n", lanWant, "opened_after_add", "LSREMOTE_OK"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	for _, want := range []string{"egress: list (empty)\n", "egress: auto api.anthropic.com:443\n", "egress: filter " + holder.Name + " ready\n"} {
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
	if b, err := os.ReadFile(holder.LogDir + "/decisions.jsonl"); err != nil || !strings.Contains(string(b), port) {
		t.Errorf("the decision log lacks the port %s: %v", port, err)
	}
}

// addWhenBlocked adds args in the next run after the filter blocked the port.
func addWhenBlocked(t *testing.T, h *sessionHarness, port, kind string, args any) <-chan error {
	// The add waits for the block of the port and the end of its
	// 3 s timeout, because a retransmitted SYN would pass after the add.
	addErr := make(chan error, 1)
	h.started = func(logPath, sessionDir string) {
		go func() {
			for b, end := []byte(nil), time.Now().Add(40*time.Second); !strings.Contains(string(b), ":"+port+`"`) && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
				b, _ = os.ReadFile(strings.TrimSuffix(logPath, ".log") + "-egress/decisions.jsonl")
			}
			time.Sleep(3500 * time.Millisecond)
			_, err := (&control.Client{Timeout: 20 * time.Second}).Add(t.Context(), sessionDir, kind, args)
			addErr <- err
		}()
	}
	return addErr
}

// testEgressBypass runs one session with an egress list and tries the
// bypass cases. At the end add ssh opens a port that was blocked. The holder
// gets pasta args that map the host loopback to a private address, because
// g0efilter refuses a name that resolves to a link-local address. A fake
// resolver answers every name with that address. The host address on the
// local network is a direct address that no listed name resolves to. Blocked
// TCP is dropped, so a blocked reach times out (124), where a closed port
// would fail at once (1).
func testEgressBypass(t *testing.T, h *sessionHarness) {
	if runtime.GOOS != "linux" {
		t.Skip("builds its own pasta args, Linux only")
	}
	const hostAddr = "10.89.7.2"
	lan := lanAddr(t)
	dns := strconv.Itoa(int(egress.FakeResolver(t, hostAddr)))
	sshPort, named := acceptPort(t, "127.0.0.1"), acceptPort(t, "0.0.0.0")
	added := acceptPort(t, "127.0.0.1")
	h.egress, h.autoEgress = egressList(t, "localhost:"+sshPort, "svc.test:"+named), true
	// No login is made, so nothing connects to the agent socket.
	h.ssh = sshSetup{agentSocket: "/unused"}
	addErr := addWhenBlocked(t, h, added, control.KindSSH, sshagent.KindArgs{Entries: []string{"git@" + hostAddr + ":" + added}})
	h.editSteps = func(st *steps) {
		st.sshCheck = func(string, string, []string) sshagent.Checker {
			return func(_ context.Context, hosts []config.SSHHost, _ []ssh.PublicKey) (sshagent.Checked, error) {
				return sshagent.Checked{Hosts: make([]sshagent.HostKeys, len(hosts))}, nil
			}
		}
		st.egressNet = func(context.Context, string) (egressNet, error) {
			return egressNet{host: netip.MustParseAddr(hostAddr), resolver: netip.MustParseAddrPort(hostAddr + ":" + dns),
				args: []string{"--network", "pasta:--map-gw,-4,-a,10.89.7.3,-n,16,-g," + hostAddr,
					"--add-host", "host.containers.internal:" + hostAddr}}, nil
		}
	}
	defer func() { h.egress, h.autoEgress, h.ssh, h.editSteps, h.started = nil, false, sshSetup{}, nil, nil }()
	// The unlisted name goes before the listed one. g0efilter passes the
	// answer for an unlisted name if its address is open, and the fake
	// answers every name with the host address.
	// udp sends a DNS query for svc.test. NF asks the kernel for the nft
	// tables and prints the netlink reply type and error, (2, -1) is EPERM.
	script := `
reach() { timeout 3 bash -c "exec 3<>/dev/tcp/$1/$2"; echo "$3 $?"; }
udp() { python3 -c 'import socket,sys;s=socket.socket(2,2);s.settimeout(3);s.sendto(bytes.fromhex("1234010000010000000000000373766304746573740000010001"),(sys.argv[1],int(sys.argv[2])));print(s.recv(512).hex())' $1 $2 >/dev/null 2>&1; echo "$3 $?"; }
export NF='import socket,struct;s=socket.socket(16,3,12);s.send(struct.pack("=IHHIIBBH",20,0xa01,0x301,1,0,0,0,0));print(struct.unpack_from("=Hxxxxxxxxxxi",s.recv(65536),4))'
reach ` + lan + ` ` + named + ` direct
reach unlisted.test ` + named + ` unlisted
reach svc.test ` + named + ` name
udp host.containers.internal ` + dns + ` resolver
curl -sk --max-time 3 -o /dev/null https://` + lan + `/dns-query; echo "doh $?"
reach 2001:db8::1 ` + named + ` ipv6
grep -v -e ' lo$' -e ^fe80 /proc/net/if_inet6; echo "ipv6addr $?"
unshare -r bash -c 'echo "nft_userns $(python3 -c "$NF" 2>&1)"'
echo "nft $(python3 -c "$NF" 2>&1)"
ssh -v -o BatchMode=yes -p ` + sshPort + ` host.containers.internal true 2>&1 | grep -q "remote software version stillsuit-test"; echo "ssh $?"
reach ` + lan + ` ` + named + ` still
reach ` + hostAddr + ` ` + added + ` before_ssh
for i in 1 2 3 4 5; do reach ` + hostAddr + ` ` + added + ` after_ssh | grep " 0" && break; done; true
`
	out, _, _ := h.run(t, fakegithub.New(t), rules.Config{}, script)
	if err := <-addErr; err != nil {
		t.Errorf("add ssh: %v", err)
	}
	for _, c := range []struct{ name, want string }{
		{"direct address", "direct 124"},
		{"unlisted name", "unlisted 124"},
		{"listed name", "name 0"},
		{"another resolver over udp", "resolver 1"},
		{"dns over https", "doh 28"},
		{"ipv6", "ipv6 1"},
		{"no global ipv6 address", "ipv6addr 1"},
		{"nft in a new user namespace", "nft_userns (2, -1)"},
		{"nft", "nft (2, -1)"},
		{"ssh to a listed port", "ssh 0"},
		{"still blocked at the end", "still 124"},
		{"blocked before add ssh", "before_ssh 124"},
		{"open after add ssh", "after_ssh 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains("\n"+out, "\n"+c.want+"\n") {
				t.Errorf("output lacks %q", c.want)
			}
		})
	}
}

// lanAddr returns an IPv4 address of the host on the local network.
func lanAddr(t *testing.T) string {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsGlobalUnicast() {
			return n.IP.String()
		}
	}
	t.Skip("the host has no IPv4 address on a network")
	return ""
}

// requireRootless fails the test unless podman runs rootless, so a rootful
// podman does not look like a passed suite.
func requireRootless(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("podman", "info", "--format", "{{.Host.Security.Rootless}}").Output(); err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Fatal("stillsuit needs rootless podman")
	}
}

// acceptPort returns the port of egress.AcceptPort as a string.
func acceptPort(t *testing.T, addr string) string {
	return strconv.Itoa(int(egress.AcceptPort(t, addr)))
}

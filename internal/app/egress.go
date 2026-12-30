package app

import (
	"cmp"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"stillsuit/internal/config"
	"stillsuit/internal/container"
	"stillsuit/internal/egress"
	"stillsuit/internal/session"
)

// egressReady is how long the holder has to pass its health check.
const egressReady = 10 * time.Second

// egressNet is what the holder needs from the platform.
type egressNet struct {
	// host is the address of the host loopback as the holder sees it.
	host     netip.Addr
	resolver netip.AddrPort
	args     []string
}

// listen opens n listeners on 127.0.0.1 on random ports. The cleanup
// closes them, also those that a service closed already.
func listen(n int, cl *cleanup) ([]net.Listener, error) {
	var lns []net.Listener
	cl.add("close listeners", func() error {
		for _, ln := range lns {
			ln.Close()
		}
		return nil
	})
	for range n {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("listen: %w", err)
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

// startEgress writes the policy, starts the holder and waits until it is
// ready. lns are the listeners of the stillsuit services, whose ports go
// into the policy. The deny log dir sits next to the session log. It
// returns the network that joins the holder.
func startEgress(ctx context.Context, st steps, o Options, s *session.Session, logPath, imageID string, lns []net.Listener, cl *cleanup) (container.Network, *egressKind, error) {
	en, err := st.egressNet(ctx, imageID)
	if err != nil {
		return container.Network{}, nil, fmt.Errorf("egress filter: %w", err)
	}
	logDir := strings.TrimSuffix(logPath, ".log") + "-egress"
	policyDir := filepath.Join(s.Dir, "egress")
	for _, d := range []string{logDir, policyDir} {
		if err := session.EnsurePrivateDir(d); err != nil {
			return container.Network{}, nil, fmt.Errorf("egress filter: %w", err)
		}
	}
	ports := listenerPorts(lns)
	var auto autoEntries
	if o.AutoEgress {
		auto = autoEgress(o.GitLab, o.SSHHosts, len(o.TFCTeams) > 0)
	}
	entries := egressPolicy(withAuto(o.Egress, auto.list), en.host, ports)
	s.Logf("egress: list %s", egressWords(o.Egress))
	s.Logf("egress: auto %s", egressWords(auto.list))
	h := egress.Holder{
		Name:         st.newName(),
		SessionLabel: container.LabelSession + "=" + filepath.Base(s.Dir),
		NetworkArgs:  en.args,
		Resolver:     en.resolver,
		PolicyDir:    policyDir,
		LogDir:       logDir,
	}
	// Registered before the run. Stop removes it after step 3, after the
	// mise install container.
	cl.add("remove egress filter", func() error { return st.removeContainer(h.Name) })
	if err := st.startHolder(ctx, h, entries); err != nil {
		return container.Network{}, nil, fmt.Errorf("egress filter: %w, see the filter log in %s", err, logDir)
	}
	s.Logf("egress: filter %s ready", h.Name)
	k := newEgressKind(egressKindConfig{
		List: o.Egress,
		Auto: auto,
		Apply: func(ctx context.Context, list []config.EgressEntry) error {
			return h.Apply(ctx, egressPolicy(list, en.host, ports))
		},
		DenyLog: logDir,
		Log:     s.Log,
	})
	return container.JoinNetwork(h.Name), k, nil
}

// autoEntries are the automatic egress entries of a session. services holds
// the services that need an entry by its key, joined with a comma.
type autoEntries struct {
	list     []config.EgressEntry
	services map[string]string
}

// autoEgress returns the automatic entries for the services of a session.
// The services that stay for the whole session, claude and gitlab, come
// first.
func autoEgress(gl *config.GitLab, sshHosts []config.SSHHost, tfc bool) autoEntries {
	auto := autoEntries{services: map[string]string{}}
	add := func(service, host string, port int) {
		e, err := config.ParseEgressEntry(host + ":" + strconv.Itoa(port))
		// A loopback entry would open that port on the developer's machine.
		// host.containers.internal and host.docker.internal are that machine
		// too, and the container finds them without a lookup, so an entry
		// opens nothing.
		if err != nil || e.Loopback || e.Host == "host.containers.internal" || e.Host == "host.docker.internal" {
			return
		}
		if have := auto.services[e.Key()]; have != "" {
			service = have + ", " + service
		} else {
			auto.list = append(auto.list, e)
		}
		auto.services[e.Key()] = service
	}
	add("claude", "api.anthropic.com", 443)
	if gl != nil {
		add("gitlab", gl.Host, 443)
	}
	for _, h := range sshHosts {
		add("ssh "+h.String(), h.Host, cmp.Or(h.Port, 22))
	}
	if tfc {
		for _, h := range []string{"app.terraform.io", "archivist.terraform.io", "registry.terraform.io", "releases.hashicorp.com"} {
			add("tfc", h, 443)
		}
	}
	return auto
}

// withAuto returns the list followed by the automatic entries that are not
// on it.
func withAuto(list, auto []config.EgressEntry) []config.EgressEntry {
	out := slices.Clone(list)
	for _, e := range auto {
		if findEgress(list, e) < 0 {
			out = append(out, e)
		}
	}
	return out
}

// listenerPorts returns the ports of the stillsuit service listeners.
func listenerPorts(lns []net.Listener) []uint16 {
	var ports []uint16
	for _, ln := range lns {
		ports = append(ports, uint16(ln.Addr().(*net.TCPAddr).Port))
	}
	return ports
}

// egressPolicy returns the policy entries for the list. A loopback entry
// means that port on the host, so it gets the host address. The ports of
// the stillsuit services on the host are added.
func egressPolicy(list []config.EgressEntry, host netip.Addr, ports []uint16) []egress.Entry {
	var entries []egress.Entry
	for _, e := range list {
		h := e.Host
		if e.Loopback {
			h = host.String()
		}
		entries = append(entries, egress.Entry{Host: h, Port: uint16(e.Port)})
	}
	for _, p := range ports {
		entries = append(entries, egress.Entry{Host: host.String(), Port: p})
	}
	return entries
}

// startHolder starts the holder and waits until it is ready.
func startHolder(ctx context.Context, h egress.Holder, entries []egress.Entry) error {
	if err := h.Start(ctx, entries); err != nil {
		return err
	}
	return h.Ready(ctx, time.Now().Add(egressReady))
}

// egressWords joins the entries as written in the config.
func egressWords(list []config.EgressEntry) string {
	if len(list) == 0 {
		return "(empty)"
	}
	var w []string
	for _, e := range list {
		w = append(w, egressString(e))
	}
	return strings.Join(w, " ")
}

// egressString is the entry as written in the config, in lower case.
func egressString(e config.EgressEntry) string {
	if e.Port == 0 {
		return e.Host
	}
	return e.Host + ":" + strconv.Itoa(e.Port)
}

// realEgressNet returns the fixed values on Linux. On macOS it reads them
// in one short run of the session image with the default network.
func realEgressNet(ctx context.Context, imageID string) (egressNet, error) {
	if runtime.GOOS == "linux" {
		return egressNet{
			host:     netip.MustParseAddr(container.HostLoopbackAddr),
			resolver: netip.AddrPortFrom(netip.MustParseAddr(container.DNSForwardAddr), 53),
			args:     container.HolderNetworkArgs(container.HostPlatform(ctx)),
		}, nil
	}
	out, err := exec.CommandContext(ctx, "podman", "run", "--rm", "--http-proxy=false", "--cap-drop=ALL",
		"--security-opt=no-new-privileges", imageID, "cat", "/etc/resolv.conf", "/etc/hosts").CombinedOutput()
	if err != nil {
		return egressNet{}, fmt.Errorf("read the addresses of the podman machine: %v: %s", err, lastLine(string(out), err))
	}
	return parseMachineNet(string(out))
}

// parseMachineNet reads the first nameserver and the address of
// host.containers.internal from resolv.conf and hosts. Both must be IPv4.
func parseMachineNet(out string) (egressNet, error) {
	var resolver, host string
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if f[0] == "nameserver" && resolver == "" {
			resolver = f[1]
		} else if host == "" && slices.Contains(f[1:], "host.containers.internal") {
			host = f[0]
		}
	}
	r, err := netip.ParseAddr(resolver)
	if err != nil || !r.Is4() {
		return egressNet{}, fmt.Errorf("the resolver %q of the podman machine is not an IPv4 address", resolver)
	}
	h, err := netip.ParseAddr(host)
	if err != nil || !h.Is4() {
		return egressNet{}, fmt.Errorf("the host address %q of the podman machine is not an IPv4 address", host)
	}
	return egressNet{host: h, resolver: netip.AddrPortFrom(r, 53)}, nil
}

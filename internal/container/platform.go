package container

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Platform holds the host differences that change the podman args. BuildArgs
// reads it from Spec, so tests set it directly. Run fills it with
// HostPlatform if it is the zero value.
type Platform struct {
	// PastaLoopback is true on Linux. The container then gets pasta with
	// the host loopback mapped to HostLoopbackAddr, and
	// host.containers.internal points to that address. Default pasta does
	// not reach a 127.0.0.1 listener on the host. It is false on macOS,
	// where podman machine forwards the name to the host loopback.
	PastaLoopback bool
	// PastaGateway is true if pasta has no --map-host-loopback. Pasta
	// added it in version 2024_08_14. The container then gets
	// HostLoopbackAddr as gateway, and pasta maps the gateway to the host
	// loopback. The container gets IPv4 only, because old pasta also maps
	// the IPv6 gateway, to the host ::1.
	PastaGateway bool
}

// HostLoopbackAddr is the address that host.containers.internal gets on
// Linux. Pasta maps it to the host loopback. It is a link-local address,
// so it never leaves the machine. Checked on Ubuntu 26.04 with podman 5.7
// and on Ubuntu 24.04 with podman 4.9.
const HostLoopbackAddr = "169.254.1.2"

// gatewayGuestAddr is the container address if PastaGateway is set. It is
// not 169.254.1.1, newer podman uses that one for DNS.
const gatewayGuestAddr = "169.254.1.3"

// NetworkArgs returns the podman network args of p. It is empty if p has
// none. BuildArgs and the integration tests use it, so the args have one
// source.
func NetworkArgs(p Platform) []string {
	if !p.PastaLoopback {
		return nil
	}
	pasta := "pasta:--map-host-loopback," + HostLoopbackAddr
	if p.PastaGateway {
		// --map-gw is a podman option. It drops the default --no-map-gw.
		// -4 keeps the IPv6 gateway, and so the host ::1, out of reach.
		pasta = "pasta:--map-gw,-4,-a," + gatewayGuestAddr + ",-n,16,-g," + HostLoopbackAddr
	}
	return []string{"--network", pasta,
		"--add-host", hostName + ":" + HostLoopbackAddr}
}

// DetectPlatform returns the Platform of a host. goos is runtime.GOOS.
// pastaHelp is the output of pasta --help, empty if it did not run.
// Only Linux has settings. On macOS podman runs in a VM and none of them
// apply.
func DetectPlatform(goos, pastaHelp string) Platform {
	if goos != "linux" {
		return Platform{}
	}
	return Platform{
		PastaLoopback: true,
		PastaGateway:  pastaHelp != "" && !strings.Contains(pastaHelp, "--map-host-loopback"),
	}
}

// HostPlatform returns the Platform of this host.
func HostPlatform(ctx context.Context) Platform {
	var help string
	if runtime.GOOS == "linux" {
		help = pastaHelp(ctx)
	}
	return DetectPlatform(runtime.GOOS, help)
}

// detectTimeout bounds each command that pastaHelp runs.
const detectTimeout = 5 * time.Second

// pastaHelp returns the output of pasta --help, empty if it did not run.
// It runs the pasta that podman uses, which may be outside PATH, for
// example in /usr/libexec/podman. If podman does not name one, it runs the
// pasta on PATH. Empty help gives the args for new pasta, so podman fails
// if pasta is missing or old.
func pastaHelp(ctx context.Context) string {
	cctx, cancel := context.WithTimeout(ctx, detectTimeout)
	defer cancel()
	out, _ := exec.CommandContext(cctx, "podman", "info", "--format", "{{.Host.Pasta.Executable}}").Output()
	pasta := strings.TrimSpace(string(out))
	if pasta == "" {
		pasta = "pasta"
	}
	hctx, cancel := context.WithTimeout(ctx, detectTimeout)
	defer cancel()
	out, _ = exec.CommandContext(hctx, pasta, "--help").CombinedOutput()
	return string(out)
}

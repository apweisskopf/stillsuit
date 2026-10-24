package container

import (
	"runtime"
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
}

// HostLoopbackAddr is the address that host.containers.internal gets on
// Linux. Pasta maps it to the host loopback. It is a link-local address,
// so it never leaves the machine. Checked on Ubuntu 26.04 with podman 5.7.
const HostLoopbackAddr = "169.254.1.2"

// NetworkArgs returns the podman network args of p. It is empty if p has
// none. BuildArgs and the integration tests use it, so the args have one
// source.
func NetworkArgs(p Platform) []string {
	if !p.PastaLoopback {
		return nil
	}
	return []string{"--network", "pasta:--map-host-loopback," + HostLoopbackAddr,
		"--add-host", hostName + ":" + HostLoopbackAddr}
}

// DetectPlatform returns the Platform of a host. goos is runtime.GOOS.
// Only Linux has settings. On macOS podman runs in a VM and none of them
// apply.
func DetectPlatform(goos string) Platform {
	if goos != "linux" {
		return Platform{}
	}
	return Platform{PastaLoopback: true}
}

// HostPlatform returns the Platform of this host.
func HostPlatform() Platform {
	return DetectPlatform(runtime.GOOS)
}

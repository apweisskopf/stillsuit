package dirmount

import (
	"embed"
)

// helpers holds the Linux builds of the helper, made by the mise task
// build-helper. Without them only the placeholder is here, and a plain
// go build still works.
//
//go:embed all:helpers
var helpers embed.FS

// HasHelper reports whether any build of the helper is embedded.
func HasHelper() bool { return len(embeddedHelpers(helpers)) > 0 }

// NewMachine returns the runner for macOS. It runs the embedded helper in the
// podman machine with the given name. shares are the paths of the machine
// shares inside the machine. The run picks the build for the arch of the
// machine. Without the embedded helper, Run returns ErrNotBuiltIn.
func NewMachine(name string, shares []string) Runner {
	return Machine{Name: name, Shares: shares, Helpers: embeddedHelpers(helpers)}
}

package mcplogin

import (
	"os"
	"os/exec"
	"runtime"
)

// OpenBrowser opens url in the browser of the host, in the background. It
// does not wait and ignores every failure, the printed URL is the
// fallback.
func OpenBrowser(url string) {
	openWith(runtime.GOOS, os.Getenv, startDetached, url)
}

// openWith picks the opener for goos and starts it through start.
func openWith(goos string, getenv func(string) string, start func(name string, args ...string) error, url string) {
	name := opener(goos, getenv)
	if name == "" {
		return
	}
	_ = start(name, url)
}

// opener returns the command that opens a URL, or "" for none. On Linux
// xdg-open runs only with a display. Without one, for example over ssh, it
// could start a terminal browser that takes over the terminal.
func opener(goos string, getenv func(string) string) string {
	switch goos {
	case "darwin":
		return "open"
	case "linux":
		if getenv("DISPLAY") != "" || getenv("WAYLAND_DISPLAY") != "" {
			return "xdg-open"
		}
	}
	return ""
}

// startDetached starts the command with its output discarded and reaps it
// in the background.
func startDetached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	// nil Stdin, Stdout and Stderr connect to the null device.
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

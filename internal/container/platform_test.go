package container

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestBuildArgsPastaLoopback(t *testing.T) {
	spec := baseSpec()
	spec.Platform = Platform{PastaLoopback: true}
	b, err := BuildArgs(spec, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(b.Args, "--network")
	if i < 0 || !reflect.DeepEqual(b.Args[i:i+4], []string{
		"--network", "pasta:--map-host-loopback,169.254.1.2",
		"--add-host", "host.containers.internal:169.254.1.2",
	}) {
		t.Errorf("args: %q", b.Args)
	}
}

func TestBuildArgsNoNetworkWithoutPasta(t *testing.T) {
	b, err := BuildArgs(baseSpec(), nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(b.Args, "--network") || slices.Contains(b.Args, "--add-host") {
		t.Errorf("args: %q", b.Args)
	}
}

func TestNetworkArgs(t *testing.T) {
	if got := NetworkArgs(Platform{}); len(got) != 0 {
		t.Errorf("empty platform: %q", got)
	}
	got := NetworkArgs(Platform{PastaLoopback: true})
	want := []string{"--network", "pasta:--map-host-loopback,169.254.1.2",
		"--add-host", "host.containers.internal:169.254.1.2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
	got = NetworkArgs(Platform{PastaLoopback: true, PastaGateway: true})
	want = []string{"--network", "pasta:--map-gw,-4,-a,169.254.1.3,-n,16,-g,169.254.1.2",
		"--add-host", "host.containers.internal:169.254.1.2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("gateway: got %q", got)
	}
}

func TestDetectPlatform(t *testing.T) {
	tests := []struct {
		name string
		goos string
		help string
		want Platform
	}{
		{"linux new pasta", "linux", "  --map-host-loopback ADDR\n  --no-map-gw\n", Platform{PastaLoopback: true}},
		{"linux old pasta", "linux", "  --no-map-gw\t\tDon't map gateway address to host\n", Platform{PastaLoopback: true, PastaGateway: true}},
		{"linux no pasta", "linux", "", Platform{PastaLoopback: true}},
		{"darwin", "darwin", "", Platform{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DetectPlatform(tt.goos, tt.help); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// writeScript writes an executable shell script name with body to dir.
func writeScript(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestPastaHelp(t *testing.T) {
	// helper is the dir podman names, it is not on PATH.
	helper := t.TempDir()
	writeScript(t, helper, "pasta", "echo helper pasta $1")
	tests := []struct {
		name   string
		podman string
		pasta  bool
		want   string
	}{
		{"podman names pasta", "echo '" + helper + "/pasta'", true, "helper pasta --help\n"},
		{"podman names none", "echo", true, "path pasta --help\n"},
		{"podman fails", "exit 1", true, "path pasta --help\n"},
		{"no pasta", "exit 1", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeScript(t, dir, "podman", tt.podman)
			if tt.pasta {
				writeScript(t, dir, "pasta", "echo path pasta $1")
			}
			t.Setenv("PATH", dir)
			if got := pastaHelp(t.Context()); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

package container

import (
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
}

func TestDetectPlatform(t *testing.T) {
	tests := []struct {
		name string
		goos string
		want Platform
	}{
		{"linux", "linux", Platform{PastaLoopback: true}},
		{"darwin", "darwin", Platform{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DetectPlatform(tt.goos); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

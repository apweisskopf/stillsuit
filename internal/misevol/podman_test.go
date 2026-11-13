//go:build unix

package misevol

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakePodmanBin puts a script named podman first in PATH. It records its
// args, one call per line, in the returned file, then runs body.
func fakePodmanBin(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}

func readCalls(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestExecPodmanArgs(t *testing.T) {
	calls := fakePodmanBin(t, `case "$1 $2" in
"volume ls") echo '[{"Name":"v1","Labels":{"k":"/p"}}]' ;;
"ps -a") printf 'c1\nc2\n' ;;
"images --no-trunc") printf 'localhost/stillsuit-test\tabc\tsha256:111\nlocalhost/stillsuit-test\t<none>\tsha256:222\nlocalhost/stillsuit\tabc\tsha256:333\nstillsuit-test\tdef\t444\n' ;;
esac`)
	var p ExecPodman
	ctx := context.Background()
	if ok, err := p.VolumeExists(ctx, "v1"); !ok || err != nil {
		t.Errorf("VolumeExists = %v, %v", ok, err)
	}
	if err := p.VolumeCreate(ctx, "v1", "k", "/p q"); err != nil {
		t.Fatal(err)
	}
	if err := p.VolumeRemove(ctx, "v1"); err != nil {
		t.Fatal(err)
	}
	vols, err := p.Volumes(ctx, "k")
	if err != nil || !reflect.DeepEqual(vols, []Volume{{Name: "v1", Labels: map[string]string{"k": "/p"}}}) {
		t.Errorf("Volumes = %v, %v", vols, err)
	}
	if got, err := p.ContainersUsing(ctx, "v1"); err != nil || !reflect.DeepEqual(got, []string{"c1", "c2"}) {
		t.Errorf("ContainersUsing = %v, %v", got, err)
	}
	if got, err := p.ImageIDs(ctx, "stillsuit-test"); err != nil || !reflect.DeepEqual(got, []string{"111", "444"}) {
		t.Errorf("ImageIDs = %v, %v", got, err)
	}
	want := []string{
		"volume exists v1",
		"volume create --label k=/p q v1",
		"volume rm v1",
		"volume ls --filter label=k --format json",
		"ps -a --filter volume=v1 --format {{.Names}}",
		"images --no-trunc --format {{.Repository}}\t{{.Tag}}\t{{.ID}}",
	}
	if got := readCalls(t, calls); !reflect.DeepEqual(got, want) {
		t.Errorf("calls\n%q\nwant\n%q", got, want)
	}
}

func TestExecPodmanErrors(t *testing.T) {
	fakePodmanBin(t, `case "$1 $2 $3" in
"volume exists v1") exit 1 ;;
"volume exists v2") echo broken >&2; exit 125 ;;
"volume rm v1") echo 'Error: volume v1 is being used by the following container(s): abc: volume is being used' >&2; exit 2 ;;
"volume rm v2") echo 'Error: no volume with name "v2" found: no such volume' >&2; exit 1 ;;
"volume rm v3") echo 'Error: storage broken' >&2; exit 125 ;;
esac`)
	var p ExecPodman
	ctx := context.Background()
	if ok, err := p.VolumeExists(ctx, "v1"); ok || err != nil {
		t.Errorf("VolumeExists(v1) = %v, %v", ok, err)
	}
	if _, err := p.VolumeExists(ctx, "v2"); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("VolumeExists(v2) error = %v", err)
	}
	if err := p.VolumeRemove(ctx, "v1"); !errors.Is(err, ErrVolumeInUse) {
		t.Errorf("rm v1 = %v", err)
	}
	if err := p.VolumeRemove(ctx, "v2"); !errors.Is(err, ErrNoSuchVolume) {
		t.Errorf("rm v2 = %v", err)
	}
	err := p.VolumeRemove(ctx, "v3")
	if err == nil || errors.Is(err, ErrVolumeInUse) || errors.Is(err, ErrNoSuchVolume) || !strings.Contains(err.Error(), "storage broken") {
		t.Errorf("rm v3 = %v", err)
	}
}

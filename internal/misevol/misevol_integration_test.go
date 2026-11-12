//go:build integration

package misevol

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"stillsuit/internal/image"
)

// TestVolumeInUseWithOverlay checks the two podman facts that the in-use
// check and prune rely on, with a test volume mounted with :O as in a
// session: podman ps -a --filter volume= sees the container, and podman
// volume rm without --force refuses the volume. Both hold for a running
// and for a stopped container.
func TestVolumeInUseWithOverlay(t *testing.T) {
	ctx := context.Background()
	tag, _, err := image.TestImage(t.Context())
	if err != nil {
		t.Fatalf("image: %v", err)
	}
	s := New(TestConfig(t.TempDir()), nil)
	// The project dir is gone after the test, so the name is new each run.
	project := t.TempDir()
	name := s.VolumeName(project)
	if !strings.HasPrefix(name, "stillsuit-test-mise-") {
		t.Fatalf("not a test volume: %s", name)
	}
	t.Cleanup(func() { exec.Command("podman", "volume", "rm", "-f", name).Run() })
	if _, err := s.EnsureVolume(ctx, name, project); err != nil {
		t.Fatal(err)
	}
	vols, err := s.Podman.Volumes(ctx, s.LabelKey)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range vols {
		if v.Name == name {
			found = v.Labels[s.LabelKey] == project
		}
	}
	if !found {
		t.Fatalf("volume %s with label %s=%s not listed: %v", name, s.LabelKey, project, vols)
	}
	if users, err := s.InUse(ctx, name); err != nil || len(users) != 0 {
		t.Fatalf("InUse before run = %v, %v", users, err)
	}

	cname := "stillsuit-test-misevol-" + strconv.Itoa(os.Getpid())
	exec.Command("podman", "rm", "-f", "-t0", cname).Run()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t0", cname).Run() })
	user := strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
	args := []string{"run", "-d", "--rm", "--init", "--name", cname,
		"--userns=keep-id", "--user", user,
		"--cap-drop=ALL", "--security-opt=no-new-privileges",
		"-v", name + ":/opt/mise:O",
		tag, "sleep", "infinity"}
	if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
		t.Fatalf("podman run: %v\n%s", err, out)
	}

	users, err := s.InUse(ctx, name)
	if err != nil || !reflect.DeepEqual(users, []string{cname}) {
		t.Errorf("InUse = %v, %v, want %s", users, err, cname)
	}
	if err := s.Podman.VolumeRemove(ctx, name); !errors.Is(err, ErrVolumeInUse) {
		t.Errorf("volume rm of a used volume = %v, want ErrVolumeInUse", err)
	}
	if ok, err := s.Podman.VolumeExists(ctx, name); !ok || err != nil {
		t.Errorf("volume gone after a refused rm: %v, %v", ok, err)
	}
	// Prune keeps it, also with a missing stamp.
	var stderr bytes.Buffer
	if err := s.Prune(ctx, PruneOptions{Command: true, Stderr: &stderr}); err != nil {
		t.Errorf("Prune: %v", err)
	}
	if !strings.Contains(stderr.String(), name+" of "+project+" is in use, kept") {
		t.Errorf("prune stderr %q", stderr.String())
	}
	if out, err := exec.Command("podman", "rm", "-f", "-t0", cname).CombinedOutput(); err != nil {
		t.Fatalf("podman rm: %v\n%s", err, out)
	}

	// A stopped container uses the volume too.
	stopped := cname + "-stopped"
	exec.Command("podman", "rm", "-f", "-t0", stopped).Run()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t0", stopped).Run() })
	args = []string{"create", "--name", stopped,
		"--userns=keep-id", "--user", user,
		"--cap-drop=ALL", "--security-opt=no-new-privileges",
		"-v", name + ":/opt/mise:O",
		tag, "true"}
	if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
		t.Fatalf("podman create: %v\n%s", err, out)
	}
	users, err = s.InUse(ctx, name)
	if err != nil || !reflect.DeepEqual(users, []string{stopped}) {
		t.Errorf("InUse with a stopped container = %v, %v, want %s", users, err, stopped)
	}
	if err := s.Podman.VolumeRemove(ctx, name); !errors.Is(err, ErrVolumeInUse) {
		t.Errorf("volume rm with a stopped container = %v, want ErrVolumeInUse", err)
	}
	stderr.Reset()
	if err := s.Prune(ctx, PruneOptions{Command: true, Stderr: &stderr}); err != nil {
		t.Errorf("Prune: %v", err)
	}
	if !strings.Contains(stderr.String(), name+" of "+project+" is in use, kept") {
		t.Errorf("prune stderr with a stopped container %q", stderr.String())
	}

	// Once no container uses it, wipe and prune work.
	if out, err := exec.Command("podman", "rm", "-f", "-t0", stopped).CombinedOutput(); err != nil {
		t.Fatalf("podman rm: %v\n%s", err, out)
	}
	if err := s.Wipe(ctx, name, project); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if err := s.Prune(ctx, PruneOptions{Stderr: &stderr}); err != nil {
		t.Errorf("Prune: %v", err)
	}
	if ok, err := s.Podman.VolumeExists(ctx, name); ok || err != nil {
		t.Errorf("volume with no stamp kept: %v, %v\n%s", ok, err, stderr.String())
	}
	if err := s.Podman.VolumeRemove(ctx, name); !errors.Is(err, ErrNoSuchVolume) {
		t.Errorf("volume rm of a missing volume = %v, want ErrNoSuchVolume", err)
	}
}

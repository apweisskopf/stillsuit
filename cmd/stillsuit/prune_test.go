package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"stillsuit/internal/misevol"
)

// fakePrunePodman keeps mise volumes, the containers that use them and
// the image ids in memory.
type fakePrunePodman struct {
	mu      sync.Mutex
	volumes map[string]string
	users   map[string][]string
	images  []string
	// listErr and rmErr make Volumes and VolumeRemove fail.
	listErr error
	rmErr   error
}

func (f *fakePrunePodman) VolumeExists(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.volumes[name]
	return ok, nil
}

func (f *fakePrunePodman) VolumeCreate(_ context.Context, name, _, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes[name] = value
	return nil
}

func (f *fakePrunePodman) VolumeRemove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rmErr != nil {
		return f.rmErr
	}
	if len(f.users[name]) > 0 {
		return misevol.ErrVolumeInUse
	}
	delete(f.volumes, name)
	return nil
}

func (f *fakePrunePodman) Volumes(_ context.Context, key string) ([]misevol.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var vols []misevol.Volume
	for name, project := range f.volumes {
		vols = append(vols, misevol.Volume{Name: name, Labels: map[string]string{key: project}})
	}
	return vols, nil
}

func (f *fakePrunePodman) ContainersUsing(_ context.Context, name string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.users[name], nil
}

func (f *fakePrunePodman) ImageIDs(context.Context, string) ([]string, error) {
	return f.images, nil
}

const liveImage = "4444444444444444444444444444444444444444444444444444444444444444"

// pruneHarness is a command harness with a test mise store. live is a
// volume with a current stamp and a project dir that exists. gone is a
// volume whose project dir does not exist.
func pruneHarness(t *testing.T) (*harness, *fakePrunePodman, string, string) {
	t.Helper()
	h := newHarness(t)
	p := &fakePrunePodman{volumes: map[string]string{}, users: map[string][]string{}, images: []string{liveImage}}
	s := misevol.New(misevol.TestConfig(t.TempDir()), p)
	h.env.Mise = s
	liveDir := t.TempDir()
	goneDir := filepath.Join(t.TempDir(), "gone")
	live, gone := s.VolumeName(liveDir), s.VolumeName(goneDir)
	for name, dir := range map[string]string{live: liveDir, gone: goneDir} {
		p.volumes[name] = dir
		if err := s.WriteStamp(name, liveImage); err != nil {
			t.Fatal(err)
		}
	}
	return h, p, live, gone + " of " + goneDir
}

func TestPruneRemovesUnneededVolumes(t *testing.T) {
	h, p, live, gone := pruneHarness(t)
	if code := h.run("", "prune"); code != 0 {
		t.Fatalf("code %d, stderr %q", code, h.errb.String())
	}
	if h.errb.String() != "stillsuit: removed mise volume "+gone+"\n" || h.out.Len() != 0 {
		t.Errorf("stdout %q, stderr %q", h.out.String(), h.errb.String())
	}
	if _, ok := p.volumes[live]; !ok || len(p.volumes) != 1 {
		t.Errorf("volumes %v", p.volumes)
	}
	// Nothing left to remove is exit 0 with no output.
	if code := h.run("", "prune"); code != 0 || h.errb.Len() != 0 || h.out.Len() != 0 {
		t.Errorf("second run: code %d, stdout %q, stderr %q", code, h.out.String(), h.errb.String())
	}
}

func TestPruneKeepsVolumeInUse(t *testing.T) {
	h, p, _, gone := pruneHarness(t)
	for name := range p.volumes {
		p.users[name] = []string{"stillsuit-x"}
	}
	if code := h.run("", "prune"); code != 0 {
		t.Fatalf("code %d, stderr %q", code, h.errb.String())
	}
	if h.errb.String() != "stillsuit: mise volume "+gone+" is in use, kept\n" {
		t.Errorf("stderr %q", h.errb.String())
	}
	if len(p.volumes) != 2 {
		t.Errorf("volumes %v", p.volumes)
	}
}

func TestPruneExitCodes(t *testing.T) {
	t.Run("podman not usable", func(t *testing.T) {
		h, p, _, _ := pruneHarness(t)
		p.listErr = errors.New("podman: not found")
		if code := h.run("", "prune"); code != 1 {
			t.Errorf("code %d", code)
		}
		if !strings.Contains(h.errb.String(), "stillsuit: list mise volumes: podman: not found") {
			t.Errorf("stderr %q", h.errb.String())
		}
	})
	t.Run("removal fails", func(t *testing.T) {
		h, p, _, gone := pruneHarness(t)
		p.rmErr = errors.New("disk on fire")
		if code := h.run("", "prune"); code != 1 {
			t.Errorf("code %d", code)
		}
		if !strings.Contains(h.errb.String(), "stillsuit: warning: cannot remove mise volume "+gone+": disk on fire\n") {
			t.Errorf("stderr %q", h.errb.String())
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		h, _, _, _ := pruneHarness(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if code := h.runCtx(ctx, "", "prune"); code != 130 {
			t.Errorf("code %d", code)
		}
	})
}

func TestPruneArgs(t *testing.T) {
	for _, args := range [][]string{
		{"prune", "x"},
		{"prune", "--bogus"},
		{"prune", "-s", "x"},
		{"prune", "--session=x"},
		{"prune", "--last"},
		{"prune", "--"},
		{"prune", "--rebuild-image"},
		{"prune", "--rebuild-mise"},
		{"prune", "--config", "c.json"},
	} {
		h, p, _, _ := pruneHarness(t)
		if code := h.run("", args...); code != 2 {
			t.Errorf("%q: code %d", args, code)
		}
		if !strings.Contains(h.errb.String(), "Usage: stillsuit prune") {
			t.Errorf("%q: stderr %q", args, h.errb.String())
		}
		if len(p.volumes) != 2 {
			t.Errorf("%q: removed a volume", args)
		}
	}
	h, p, _, _ := pruneHarness(t)
	if code := h.run("", "prune", "-h"); code != 0 || !strings.HasPrefix(h.out.String(), "Usage: stillsuit prune\n") || h.errb.Len() != 0 {
		t.Errorf("-h: code %d, stdout %q, stderr %q", code, h.out.String(), h.errb.String())
	}
	if len(p.volumes) != 2 {
		t.Error("-h removed a volume")
	}
}

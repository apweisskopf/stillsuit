package misevol

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakePodman keeps volumes, the containers that use them and image ids in
// memory.
type fakePodman struct {
	mu      sync.Mutex
	volumes map[string]map[string]string
	users   map[string][]string
	images  map[string][]string
	calls   []string
	// rmErr makes VolumeRemove of a volume fail with this error.
	rmErr map[string]error
}

func newFakePodman() *fakePodman {
	return &fakePodman{
		volumes: map[string]map[string]string{},
		users:   map[string][]string{},
		images:  map[string][]string{},
		rmErr:   map[string]error{},
	}
}

func (f *fakePodman) call(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakePodman) VolumeExists(ctx context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("exists %s", name)
	_, ok := f.volumes[name]
	return ok, nil
}

func (f *fakePodman) VolumeCreate(ctx context.Context, name, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("create %s %s=%s", name, key, value)
	f.volumes[name] = map[string]string{key: value}
	return nil
}

func (f *fakePodman) VolumeRemove(ctx context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("rm %s", name)
	if err := f.rmErr[name]; err != nil {
		return err
	}
	if len(f.users[name]) > 0 {
		return ErrVolumeInUse
	}
	if _, ok := f.volumes[name]; !ok {
		return ErrNoSuchVolume
	}
	delete(f.volumes, name)
	return nil
}

func (f *fakePodman) Volumes(ctx context.Context, key string) ([]Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var vols []Volume
	for name, labels := range f.volumes {
		if _, ok := labels[key]; ok {
			vols = append(vols, Volume{Name: name, Labels: labels})
		}
	}
	return vols, nil
}

func (f *fakePodman) ContainersUsing(ctx context.Context, volume string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call("ps %s", volume)
	return f.users[volume], nil
}

func (f *fakePodman) ImageIDs(ctx context.Context, repo string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[repo], nil
}

func testStore(t *testing.T) (*Store, *fakePodman) {
	t.Helper()
	p := newFakePodman()
	return New(TestConfig(filepath.Join(t.TempDir(), "mise")), p), p
}

func TestConfigs(t *testing.T) {
	c := DefaultConfig("/home/u")
	want := Config{"stillsuit-mise-", "stillsuit.mise.project", "stillsuit", "/home/u/.local/state/stillsuit/mise"}
	if c != want {
		t.Errorf("DefaultConfig = %+v", c)
	}
	c = TestConfig("/tmp/x")
	want = Config{"stillsuit-test-mise-", "stillsuit-test.mise.project", "stillsuit-test", "/tmp/x"}
	if c != want {
		t.Errorf("TestConfig = %+v", c)
	}
}

func TestVolumeName(t *testing.T) {
	s := New(DefaultConfig("/home/u"), nil)
	got := s.VolumeName("/home/u/project")
	if !s.validName(got) || len(got) != len("stillsuit-mise-")+12 {
		t.Errorf("VolumeName = %s", got)
	}
	if got != s.VolumeName("/home/u/project") {
		t.Error("not stable")
	}
	if got == s.VolumeName("/home/u/project2") || got == s.VolumeName("/home/u/project/") {
		t.Error("two dirs share a name")
	}
	ts, _ := testStore(t)
	if n := ts.VolumeName("/home/u/project"); n != "stillsuit-test-mise-"+strings.TrimPrefix(got, "stillsuit-mise-") {
		t.Errorf("test name = %s", n)
	}
}

func TestVolumeNameHash(t *testing.T) {
	s := New(DefaultConfig("/h"), nil)
	// printf %s /a | sha256sum
	if got := s.VolumeName("/a"); got != "stillsuit-mise-6a50dc858413" {
		t.Errorf("VolumeName(/a) = %s", got)
	}
}

func TestValidName(t *testing.T) {
	s, _ := testStore(t)
	for name, want := range map[string]bool{
		"stillsuit-test-mise-0123456789ab":  true,
		"stillsuit-test-mise-0123456789AB":  false,
		"stillsuit-test-mise-0123456789a":   false,
		"stillsuit-test-mise-0123456789abc": false,
		"stillsuit-mise-0123456789ab":       false,
		"stillsuit-test-mise-../../../etc/": false,
	} {
		if got := s.validName(name); got != want {
			t.Errorf("validName(%q) = %v", name, got)
		}
	}
	if _, err := s.ReadStamp("../x"); err == nil {
		t.Error("ReadStamp took a bad name")
	}
}

func TestStamp(t *testing.T) {
	s, _ := testStore(t)
	name := s.VolumeName("/p")
	if got, err := s.ReadStamp(name); err != nil || got != "" {
		t.Fatalf("missing stamp = %q, %v", got, err)
	}
	if err := s.DeleteStamp(name); err != nil {
		t.Fatalf("delete missing stamp: %v", err)
	}
	if err := s.WriteStamp(name, "sha256:abc123"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReadStamp(name); err != nil || got != "abc123" {
		t.Fatalf("ReadStamp = %q, %v", got, err)
	}
	path, _ := s.StampPath(name)
	if path != filepath.Join(s.Dir, name+".stamp") {
		t.Errorf("stamp path %s", path)
	}
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("stamp mode %v, %v", st.Mode(), err)
	}
	if st, err := os.Stat(s.Dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v, %v", st.Mode(), err)
	}
	if err := s.WriteStamp(name, "def"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ReadStamp(name); got != "def" {
		t.Errorf("overwritten stamp = %q", got)
	}
	for _, bad := range []string{"", "a b", "a\nb"} {
		if err := s.WriteStamp(name, bad); err == nil {
			t.Errorf("WriteStamp(%q) passed", bad)
		}
	}
	if err := s.DeleteStamp(name); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ReadStamp(name); got != "" {
		t.Errorf("deleted stamp = %q", got)
	}
	// No temp files are left.
	entries, _ := os.ReadDir(s.Dir)
	if len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
}

func TestStale(t *testing.T) {
	s, p := testStore(t)
	p.images["stillsuit-test"] = []string{"aaa", "bbb"}
	p.images["stillsuit"] = []string{"ccc"}
	name := s.VolumeName("/p")
	ctx := context.Background()
	check := func(want bool) {
		t.Helper()
		got, err := s.Stale(ctx, name)
		if err != nil || got != want {
			t.Errorf("Stale = %v, %v, want %v", got, err, want)
		}
	}
	// A missing stamp is stale.
	check(true)
	s.WriteStamp(name, "aaa")
	check(false)
	s.WriteStamp(name, "sha256:bbb")
	check(false)
	// Only stillsuit-test: images count in tests.
	s.WriteStamp(name, "ccc")
	check(true)
	s.WriteStamp(name, "ddd")
	check(true)
}

func TestEnsureVolumeAndWipe(t *testing.T) {
	s, p := testStore(t)
	ctx := context.Background()
	name := s.VolumeName("/p")
	if created, err := s.EnsureVolume(ctx, name, "/p"); err != nil || !created {
		t.Fatal(created, err)
	}
	if created, err := s.EnsureVolume(ctx, name, "/p"); err != nil || created {
		t.Fatal(created, err)
	}
	if err := s.Wipe(ctx, name, "/p"); err != nil {
		t.Fatal(err)
	}
	// Wipe of a volume that is gone creates it.
	delete(p.volumes, name)
	if err := s.Wipe(ctx, name, "/p"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"exists " + name,
		"create " + name + " stillsuit-test.mise.project=/p",
		"exists " + name,
		"rm " + name,
		"create " + name + " stillsuit-test.mise.project=/p",
		"rm " + name,
		"create " + name + " stillsuit-test.mise.project=/p",
	}
	if !reflect.DeepEqual(p.calls, want) {
		t.Errorf("calls\n%q\nwant\n%q", p.calls, want)
	}
	p.rmErr[name] = errors.New("boom")
	if err := s.Wipe(ctx, name, "/p"); err == nil || !strings.Contains(err.Error(), name) {
		t.Errorf("Wipe error = %v", err)
	}
	p.users[name] = []string{"stillsuit-x"}
	if got, err := s.InUse(ctx, name); err != nil || !reflect.DeepEqual(got, []string{"stillsuit-x"}) {
		t.Errorf("InUse = %v, %v", got, err)
	}
}

func TestShowPath(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b c":  "/a/b c",
		"/a/b\n":  `"/a/b\n"`,
		"/a/\x1b": `"/a/\x1b"`,
		" /a":     `" /a"`,
		"":        `""`,
	} {
		if got := showPath(in); got != want {
			t.Errorf("showPath(%q) = %s", in, got)
		}
	}
}

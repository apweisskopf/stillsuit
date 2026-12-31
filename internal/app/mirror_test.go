package app

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"stillsuit/internal/control"
	"stillsuit/internal/session"
)

// The grants mirror holds the session ID and the list text before the control
// channel starts.
// AfterChange rewrites it, and a failed rewrite keeps the old file.
func TestGrantsMirror(t *testing.T) {
	r := &recorder{}
	var file string
	var atControl []byte
	var startWant string
	var afterAdd, afterFail []byte
	var fileMode, dirMode os.FileMode
	r.onRun = func() {
		fileMode, dirMode = mode(t, file), mode(t, filepath.Dir(file))
		r.listNote = "added\n"
		r.controlConfig.AfterChange()
		afterAdd, _ = os.ReadFile(file)
		r.listErr = errors.New("render broke")
		r.controlConfig.AfterChange()
		afterFail, _ = os.ReadFile(file)
	}
	base := r.steps(t, newCA(t))
	st := wrapControl(base, func(c control.Config) {
		lists, _ := c.Kinds.List()
		startWant, _ = base.formatList(lists)
		file = filepath.Join(c.Dir, "info", "list.txt")
		atControl, _ = os.ReadFile(file)
	})
	r.home = t.TempDir()
	code, err := run(t.Context(), t.Context(), st, Options{ConfigDir: t.TempDir(), Home: r.home, ProjectDir: t.TempDir()})
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}

	lists, _ := r.controlConfig.Kinds.List()
	text, _ := st.formatList(lists)
	idLine := "session " + filepath.Base(r.session.Dir) + "\n"
	want := idLine + text
	if string(atControl) != idLine+startWant {
		t.Errorf("mirror at control start %q, want %q", atControl, idLine+startWant)
	}
	if string(afterAdd) != want {
		t.Errorf("mirror after a change %q, want %q", afterAdd, want)
	}
	if string(afterFail) != want || !strings.Contains(r.log.String(), "control: write list.txt failed: render broke\n") {
		t.Errorf("after a failed write: mirror %q, log %q", afterFail, r.log.String())
	}
	if fileMode != 0o600 || dirMode != 0o700 {
		t.Errorf("list.txt mode %o, info dir mode %o", fileMode, dirMode)
	}
	mount := session.Mount{Host: filepath.Dir(file), Container: "/etc/stillsuit/info", ReadOnly: true}
	if !slices.Contains(r.spec.Contribution.Mounts, mount) {
		t.Errorf("no read-only info mount in %+v", r.spec.Contribution.Mounts)
	}
}

func TestGrantsMirrorStartFailure(t *testing.T) {
	r := &recorder{listErr: errors.New("render broke")}
	code, err, _ := doRun(t, r, t.Context())
	file := filepath.Join(r.session.Dir, "info", "list.txt")
	if code != 1 || err == nil || !strings.Contains(err.Error(), file+": render broke") {
		t.Errorf("code=%d err=%v", code, err)
	}
	if contains(r.events, "control") || contains(r.events, "run") {
		t.Errorf("the start went on: %v", r.events)
	}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

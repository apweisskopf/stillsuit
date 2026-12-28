package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stillsuit/internal/config"
	"stillsuit/internal/picker"
)

func newInitHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t)
	h.env.Interactive = true
	return h, filepath.Join(h.home, ".config", "stillsuit", "config.json")
}

func TestInitWrites(t *testing.T) {
	const listed = `"api.anthropic.com:443",
    "github.com:443",
    "api.github.com:443",
    "release-assets.githubusercontent.com:443"`
	tests := []struct {
		name  string
		picks []int
		// stdin is the GitLab host and the answer to the write question.
		stdin string
		want  string
		steps []string
	}{
		{name: "defaults", picks: []int{0, 0}, stdin: "\n\n", want: `{
  "egress": [
    ` + listed + `
  ],
  "github": [
    {
      "match": "@origin",
      "permissions": "read"
    }
  ]
}
`, steps: []string{"Run stillsuit to start", "stillsuit add egress HOST:PORT"}},
		{name: "gitlab", picks: []int{1, 1, 0}, stdin: "GitLab.Example.com/git/\ny\n", want: `{
  "egress": [
    ` + listed + `,
    "gitlab.example.com:443"
  ],
  "github": [
    {
      "match": "@origin",
      "permissions": "write"
    }
  ],
  "gitlab": {
    "host": "gitlab.example.com/git",
    "rules": [
      {
        "match": "@origin",
        "permissions": "write"
      }
    ]
  }
}
`, steps: []string{"glab auth login --hostname gitlab.example.com/git"}},
		{name: "no access, open network", picks: []int{2, 2, 1}, stdin: "gitlab.example.com\nYes\n", want: `{
  "egress": [
    "*"
  ],
  "gitlab": {
    "host": "gitlab.example.com"
  }
}
`, steps: []string{"glab auth login --hostname gitlab.example.com"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, path := newInitHarness(t)
			for _, i := range tc.picks {
				h.steps = append(h.steps, pickItem(i))
			}
			if code := h.run(tc.stdin, "init"); code != 0 {
				t.Fatalf("code %d: %s", code, h.errb.String())
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(b) != tc.want {
				t.Errorf("file:\n%s\nwant:\n%s", b, tc.want)
			}
			if _, err := config.Load(path, true); err != nil {
				t.Errorf("load: %v", err)
			}
			out := h.errb.String()
			for _, w := range append(tc.steps, "whatever dir you start stillsuit in", path+":\n"+tc.want, "see the README") {
				if !strings.Contains(out, w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			if strings.Contains(out, "add egress") != strings.Contains(tc.want, "api.anthropic.com") {
				t.Errorf("egress step: %s", out)
			}
			for p, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
				if st, err := os.Stat(p); err != nil || st.Mode().Perm() != mode {
					t.Errorf("%s: %v %v", p, st.Mode(), err)
				}
			}
			if e, err := os.ReadDir(filepath.Dir(path)); err != nil || len(e) != 1 {
				t.Errorf("dir: %v %v", e, err)
			}
		})
	}
}

func TestInitCancelAndBadInput(t *testing.T) {
	tests := []struct {
		name  string
		steps []pickStep
		stdin string
		code  int
		msg   string
	}{
		{name: "esc", steps: []pickStep{pickErr(picker.ErrAborted)}, code: 1, msg: "aborted, nothing changed"},
		{name: "ctrl-c in a menu", steps: []pickStep{pickErr(picker.ErrInterrupted)}, code: 130},
		{name: "end of input at the host", steps: []pickStep{pickItem(0)}, code: 1, msg: "aborted"},
		{name: "end of input at the end", steps: []pickStep{pickItem(0), pickItem(0)}, stdin: "\n", code: 1, msg: "aborted"},
		{name: "other answer", steps: []pickStep{pickItem(0), pickItem(0)}, stdin: "\nx\n", code: 1, msg: "aborted"},
		{name: "bad host", steps: []pickStep{pickItem(0)}, stdin: "https://gitlab.example.com\n", code: 2, msg: "has a scheme"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, path := newInitHarness(t)
			h.script(tc.steps...)
			if code := h.run(tc.stdin, "init"); code != tc.code {
				t.Errorf("code %d, want %d", code, tc.code)
			}
			if !strings.Contains(h.errb.String(), tc.msg) {
				t.Errorf("stderr %q", h.errb.String())
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Errorf("file: %v", err)
			}
		})
	}
}

func TestInitCtrlCAtPrompt(t *testing.T) {
	h, path := newInitHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	defer w.Close()
	h.env.Stdin = r
	h.env.Picker = func(context.Context, picker.Config) (int, error) {
		cancel()
		return 0, nil
	}
	if code := runCommand(ctx, h.env, []string{"init"}); code != 130 {
		t.Errorf("code %d: %s", code, h.errb.String())
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("file: %v", err)
	}
}

func TestInitNeedsTerminal(t *testing.T) {
	h, _ := newInitHarness(t)
	h.env.Interactive = false
	if code := h.run("", "init"); code != 2 || !strings.Contains(h.errb.String(), "run it in a terminal") {
		t.Errorf("code %d: %s", code, h.errb.String())
	}
}

// A dangling symlink counts as an existing file. Nothing is asked.
func TestInitExisting(t *testing.T) {
	h, path := newInitHarness(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(h.home, "none"), path); err != nil {
		t.Fatal(err)
	}
	if code := h.run("", "init"); code != 1 || !strings.Contains(h.errb.String(), "already exists, edit it by hand") || len(h.menus) != 0 {
		t.Errorf("code %d, %d menus: %s", code, len(h.menus), h.errb.String())
	}
}

// A file that appears while the questions are open stays as it is.
func TestInitFileAppears(t *testing.T) {
	h, path := newInitHarness(t)
	h.env.Picker = func(context.Context, picker.Config) (int, error) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		return 0, os.WriteFile(path, []byte("mine"), 0o600)
	}
	if code := h.run("\n\n", "init"); code != 1 || !strings.Contains(h.errb.String(), "already exists") {
		t.Errorf("code %d: %s", code, h.errb.String())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "mine" {
		t.Errorf("file %q %v", b, err)
	}
	if e, err := os.ReadDir(filepath.Dir(path)); err != nil || len(e) != 1 {
		t.Errorf("dir: %v %v", e, err)
	}
}

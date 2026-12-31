package claudedir

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"stillsuit/internal/session"
)

func TestProjectDirName(t *testing.T) {
	// Expected values come from the Claude Code function run in node.
	tests := []struct{ path, want string }{
		{"/Users/dev/projects/stillsuit", "-Users-dev-projects-stillsuit"},
		{"/Users/dev/my.project_v2", "-Users-dev-my-project-v2"},
		{"/home/dev/café/\U0001F600x", "-home-dev-caf----x"},
		{"/home/dev/" + strings.Repeat("a", 250), "-home-dev-" + strings.Repeat("a", 190) + "-u4xdh7"},
		{"/home/dev/" + strings.Repeat("very-long-dir-name/", 15) + "end",
			"-home-dev-" + strings.Repeat("very-long-dir-name-", 10) + "-5sbp2s"},
	}
	for _, tt := range tests {
		if got := ProjectDirName(tt.path); got != tt.want {
			t.Errorf("ProjectDirName(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestClaudeJSON(t *testing.T) {
	b, err := claudeJSON("/home/dev/proj", MCP{})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"hasCompletedOnboarding":      true,
		"hasSeenAutoModeEntryWarning": true,
		"projects": map[string]any{
			"/home/dev/proj": map[string]any{"hasTrustDialogAccepted": true},
		},
	}
	if !jsonEqual(got, want) {
		t.Errorf("got %s", b)
	}
}

func TestClaudeJSONMCPServers(t *testing.T) {
	mcp := MCP{Key: "k3y", KeyHeader: "X-Key", Servers: []MCPServer{
		{Name: "atlassian", URL: "http://host.containers.internal:41234/mcp/atlassian"},
		{Name: "other", URL: "http://host.containers.internal:41234/mcp/other"},
	}}
	home := t.TempDir()
	s, err := session.New(t.TempDir(), home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := Prepare(context.Background(), s, nil, mcp); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(s.Dir, "claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	entry := func(name string) map[string]any {
		return map[string]any{
			"type":    "http",
			"url":     "http://host.containers.internal:41234/mcp/" + name,
			"headers": map[string]any{"X-Key": "k3y"},
		}
	}
	want := map[string]any{"atlassian": entry("atlassian"), "other": entry("other")}
	if !jsonEqual(got["mcpServers"], want) {
		t.Errorf("mcpServers = %v", got["mcpServers"])
	}
	if _, ok := got["projects"]; !ok {
		t.Error("projects key lost")
	}
}

func TestManagedSettings(t *testing.T) {
	b, err := managedSettings()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"permissions":       map[string]any{"defaultMode": "auto"},
		"env":               map[string]any{"DISABLE_AUTOUPDATER": "1"},
		"autoMemoryEnabled": false,
		"claudeMd":          instructions,
	}
	if !jsonEqual(got, want) {
		t.Errorf("got %s", b)
	}
	if !strings.Contains(instructions, "-s ID") {
		t.Error("instructions do not ask for -s ID")
	}
	// The text holds no host specific value.
	for _, bad := range []string{"/home/", "/Users/", "ghp_", "gho_", "github_pat_"} {
		if strings.Contains(instructions, bad) {
			t.Errorf("instructions contain %q", bad)
		}
	}
}

func TestProcessSettings(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"status.sh", "bin/hook.sh", "dir name.sh"} {
		if err := os.WriteFile(filepath.Join(claudeDir, f), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A file outside ~/.claude, a denied file, and links to both.
	outside := filepath.Join(home, "outside.sh")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(claudeDir, ".credentials.json"), filepath.Join(claudeDir, "hard.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(claudeDir, "link-out.sh")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(claudeDir, ".credentials.json"), filepath.Join(claudeDir, "link-cred.sh")); err != nil {
		t.Fatal(err)
	}
	hook := func(event, cmd string) string {
		return `{"hooks":{"` + event + `":[{"matcher":"","hooks":[{"type":"command","command":"` + cmd + `"}]}]}}`
	}
	status := func(cmd string) string {
		return `{"statusLine":{"type":"command","command":"` + cmd + `"}}`
	}
	tests := []struct {
		name     string
		settings string
		kept     bool     // the command stays in the copy
		mounts   []string // paths under ~/.claude, in order
	}{
		{"status line tilde", status("~/.claude/status.sh"), true, []string{"status.sh"}},
		{"status line HOME", status("$HOME/.claude/status.sh --x"), true, []string{"status.sh"}},
		{"status line braced HOME", status("${HOME}/.claude/status.sh"), true, []string{"status.sh"}},
		{"status line absolute", status(home + "/.claude/status.sh"), true, []string{"status.sh"}},
		{"status line quoted", status(`\"$HOME/.claude/dir name.sh\" x`), true, []string{"dir name.sh"}},
		{"status line pipe", status("~/.claude/status.sh | tee x"), true, []string{"status.sh"}},
		{"hook in subdir", hook("Stop", "~/.claude/bin/hook.sh"), true, []string{"bin/hook.sh"}},
		{"status line tool by name", status("echo hi"), false, nil},
		{"status line via bash", status("bash ~/.claude/status.sh"), true, []string{"status.sh"}},
		{"status line via sh and HOME", status(`sh \"${HOME}/.claude/status.sh\" --x`), true, []string{"status.sh"}},
		{"status line via sh and absolute", status("sh " + home + "/.claude/status.sh"), true, []string{"status.sh"}},
		{"interpreter with option first", status("bash -c ~/.claude/status.sh"), false, nil},
		{"interpreter with outside file", status("bash ~/bin/status.sh"), false, nil},
		{"interpreter alone", status("bash"), false, nil},
		{"other interpreter", status("node ~/.claude/status.sh"), false, nil},
		{"python3 is not in the image", status("python3 ~/.claude/status.sh"), false, nil},
		{"zsh is not in the image", status("zsh ~/.claude/status.sh"), false, nil},
		{"hard link to denied file", status("~/.claude/hard.sh"), false, nil},
		{"hard link to denied file with bash", status("bash ~/.claude/hard.sh"), false, nil},
		{"status line missing file", status("~/.claude/nope.sh"), false, nil},
		{"status line outside claude dir", status("~/bin/status.sh"), false, nil},
		{"status line escapes claude dir", status("~/.claude/../bin/x"), false, nil},
		{"status line other home", status("/home/other/.claude/status.sh"), false, nil},
		{"status line directory", status("~/.claude/bin"), false, nil},
		{"status line relative", status("status.sh"), false, nil},
		{"hook tool by name", hook("Stop", "osascript -e done"), false, nil},
		{"hook absolute outside", hook("PreToolUse", "/opt/tool/check"), false, nil},
		{"hook redirect", hook("Stop", "echo x > /dev/null"), false, nil},
		{"quoted tilde is not expanded", status(`\"~/.claude/status.sh\"`), false, nil},
		{"single quoted HOME is not expanded", status(`'$HOME/.claude/status.sh'`), false, nil},
		{"unterminated quote", status(`\"$HOME/.claude/status.sh`), false, nil},
		{"quote glued to text", status(`\"$HOME/.claude/status.sh\"x`), false, nil},
		{"quote inside word", status(`~/.claude/sta\"tus\".sh`), false, nil},
		{"denied credentials", status("~/.claude/.credentials.json"), false, nil},
		{"denied history", status("~/.claude/history.jsonl"), false, nil},
		{"denied projects", status("~/.claude/projects/x/memory/MEMORY.md"), false, nil},
		{"denied todos", status("~/.claude/todos/x"), false, nil},
		{"denied shell snapshots", hook("Stop", "~/.claude/shell-snapshots/x.sh"), false, nil},
		{"denied settings", status("~/.claude/settings.json"), false, nil},
		{"denied settings local", status("~/.claude/settings.local.json"), false, nil},
		{"denied claude json", status("~/.claude/.claude.json"), false, nil},
		{"denied with bash", status("bash ~/.claude/.credentials.json"), false, nil},
		{"denied with sh", status("sh ~/.claude/projects/x"), false, nil},
		{"denied through dotdot", status("~/.claude/bin/../.credentials.json"), false, nil},
		{"link to outside", status("~/.claude/link-out.sh"), false, nil},
		{"link to outside with sh", status("sh ~/.claude/link-out.sh"), false, nil},
		{"link to denied file", status("~/.claude/link-cred.sh"), false, nil},
		{"link to denied file with bash", status("bash ~/.claude/link-cred.sh"), false, nil},
	}
	for _, tt := range tests {
		out, scripts, removed, err := processSettings([]byte(tt.settings), home)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		var got map[string]any
		if err := json.Unmarshal(out, &got); err != nil {
			t.Errorf("%s: output is not json: %v", tt.name, err)
			continue
		}
		if len(got) == 0 != !tt.kept {
			t.Errorf("%s: kept=%v, output %s", tt.name, !(len(got) == 0), out)
		}
		if tt.kept && len(removed) != 0 || !tt.kept && len(removed) != 1 {
			t.Errorf("%s: removed = %q", tt.name, removed)
		}
		var paths []string
		for _, sc := range scripts {
			rel, _ := filepath.Rel(claudeDir, sc.container)
			paths = append(paths, rel)
			if sc.host != sc.container && !strings.HasSuffix(sc.host, rel) {
				t.Errorf("%s: host %s, container %s", tt.name, sc.host, sc.container)
			}
		}
		if strings.Join(paths, ",") != strings.Join(tt.mounts, ",") {
			t.Errorf("%s: scripts %v, want %v", tt.name, paths, tt.mounts)
		}
	}
}

func TestProcessSettingsKeepsUnknownKeys(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "ok.sh"), []byte("x\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	in := `{
  "model": "opus",
  "future": {"a": [1, 2.50, null], "b": "<&>"},
  "statusLine": {"type": "command", "command": "tool --x", "padding": 2},
  "fileSuggestion": {"type": "command", "command": "~/.claude/ok.sh"},
  "hooks": {
    "Stop": [
      {"matcher": "m<&>x",
       "hooks": [{"type": "command", "command": "~/.claude/ok.sh", "timeout": 5},
                 {"type": "command", "command": "notify-send done"},
                 {"type": "prompt", "prompt": "check <&>"}],
       "extra": true}
    ],
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "other"}]}
    ]
  }
}`
	out, scripts, removed, err := processSettings([]byte(in), home)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "model": "opus",
  "future": {"a": [1, 2.50, null], "b": "<&>"},
  "fileSuggestion": {"type": "command", "command": "~/.claude/ok.sh"},
  "hooks": {
    "Stop": [
      {"matcher": "m<&>x",
       "hooks": [{"type": "command", "command": "~/.claude/ok.sh", "timeout": 5},
                 {"type": "prompt", "prompt": "check <&>"}],
       "extra": true}
    ]
  }
}`
	var g, w map[string]any
	if err := json.Unmarshal(out, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(g, w) {
		t.Errorf("got %s", out)
	}
	// HTML characters stay as they are, also inside the hooks.
	if !strings.Contains(string(out), "2.50") || !strings.Contains(string(out), `"b": "<&>"`) ||
		!strings.Contains(string(out), "m<&>x") || !strings.Contains(string(out), "check <&>") {
		t.Errorf("values were rewritten: %s", out)
	}
	if len(scripts) != 1 {
		t.Errorf("scripts = %+v", scripts)
	}
	if len(removed) != 3 {
		t.Errorf("removed = %q", removed)
	}
	for _, r := range removed {
		if !strings.Contains(r, "not a file under ~/.claude") {
			t.Errorf("no reason in %q", r)
		}
	}
}

// TestProcessSettingsDenied creates every denied file under its real name,
// also in other cases, so the removal can only come from the deny list. It
// checks the reason of the removal.
func TestProcessSettingsDenied(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	write := func(rel string) {
		p := filepath.Join(claudeDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	status := func(cmd string) string {
		return `{"statusLine":{"type":"command","command":"` + cmd + `"}}`
	}
	// Each name is a real file. The upper case ones differ from the deny
	// list in case only. A case-sensitive host has both kinds as
	// different files.
	files := []string{
		".credentials.json", "history.jsonl", "projects/x/memory/MEMORY.md", "todos/x",
		"shell-snapshots/x.sh", "ide/x", "file-history/x", "session-env/x", "debug/x",
		".claude.json", "settings.json", "settings.local.json", "settings-extra.json",
		"Projects/y", ".Credentials.JSON", "HISTORY.jsonl", "Settings.Local.JSON",
		"IDE/y", "Debug/y", "File-History/y", "Session-Env/y", "TODOS/y", "Shell-Snapshots/y.sh",
		".CLAUDE.json", "SETTINGS.json",
	}
	for _, f := range files {
		write(f)
	}
	// Hard links to denied files, also to one in other case.
	for link, target := range map[string]string{
		"hard1.sh": ".credentials.json", "hard2.sh": "Settings.Local.JSON", "hard3.sh": "history.jsonl",
	} {
		if err := os.Link(filepath.Join(claudeDir, target), filepath.Join(claudeDir, link)); err != nil {
			t.Fatal(err)
		}
		files = append(files, link)
	}
	// A file that is allowed.
	write("bin/ok.sh")

	for _, f := range files {
		for _, prefix := range []string{"", "bash ", "sh "} {
			cmd := prefix + "~/.claude/" + f
			_, scripts, removed, err := processSettings([]byte(status(cmd)), home)
			if err != nil {
				t.Errorf("%s: %v", cmd, err)
				continue
			}
			if len(scripts) != 0 || len(removed) != 1 || !strings.Contains(removed[0], "never mounted") {
				t.Errorf("%s: scripts %+v, removed %q", cmd, scripts, removed)
			}
		}
	}
	_, scripts, removed, err := processSettings([]byte(status("~/.claude/bin/ok.sh")), home)
	if err != nil || len(scripts) != 1 || len(removed) != 0 {
		t.Errorf("ok.sh: scripts %+v, removed %q, err %v", scripts, removed, err)
	}
}

func TestSymlinkLoop(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(claudeDir, "b"), filepath.Join(claudeDir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(claudeDir, "a"), filepath.Join(claudeDir, "b")); err != nil {
		t.Fatal(err)
	}
	in := `{"statusLine":{"type":"command","command":"~/.claude/a"}}`
	_, scripts, removed, err := processSettings([]byte(in), home)
	if err != nil || len(scripts) != 0 || len(removed) != 1 || !strings.Contains(removed[0], "cannot be resolved") {
		t.Errorf("scripts %+v, removed %q, err %v", scripts, removed, err)
	}
}

func TestHasDirPrefixFold(t *testing.T) {
	tests := []struct {
		path, dir string
		want      bool
	}{
		{"/h/.claude/skills/a.sh", "/h/.claude/skills", true},
		{"/h/.claude/Skills/a.sh", "/h/.claude/skills", true},
		{"/h/.claude/SKILLS", "/h/.claude/skills", true},
		{"/h/.claude/skills2/a.sh", "/h/.claude/skills", false},
		{"/h/.claude", "/h/.claude/skills", false},
		{"/h/.claude/agents/a.sh", "/h/.claude/skills", false},
	}
	for _, tt := range tests {
		if got := hasDirPrefixFold(tt.path, tt.dir); got != tt.want {
			t.Errorf("hasDirPrefixFold(%q, %q) = %v, want %v", tt.path, tt.dir, got, tt.want)
		}
	}
}

func TestProcessSettingsMountedDir(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	for _, d := range []string{"skills", "bin"} {
		if err := os.MkdirAll(filepath.Join(claudeDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"skills/a.sh", "bin/b.sh"} {
		if err := os.WriteFile(filepath.Join(claudeDir, f), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A link inside skills/ to a file that is in ~/.claude but not in skills/.
	if err := os.Symlink(filepath.Join(claudeDir, "bin", "b.sh"), filepath.Join(claudeDir, "skills", "link.sh")); err != nil {
		t.Fatal(err)
	}
	status := func(cmd string) string {
		return `{"statusLine":{"type":"command","command":"` + cmd + `"}}`
	}

	// A script in a mounted dir needs no mount of its own.
	_, scripts, removed, err := processSettings([]byte(status("~/.claude/skills/a.sh")), home)
	if err != nil || len(removed) != 0 || len(scripts) != 1 || !scripts[0].mounted {
		t.Errorf("skills/a.sh: scripts %+v, removed %q, err %v", scripts, removed, err)
	}
	// A script elsewhere does.
	_, scripts, removed, err = processSettings([]byte(status("~/.claude/bin/b.sh")), home)
	if err != nil || len(removed) != 0 || len(scripts) != 1 || scripts[0].mounted {
		t.Errorf("bin/b.sh: scripts %+v, removed %q, err %v", scripts, removed, err)
	}
	// A link out of a mounted dir would be dead there.
	for _, cmd := range []string{"~/.claude/skills/link.sh", "bash ~/.claude/skills/link.sh"} {
		_, scripts, removed, err = processSettings([]byte(status(cmd)), home)
		if err != nil || len(removed) != 1 || len(scripts) != 0 {
			t.Errorf("%s: scripts %+v, removed %q, err %v", cmd, scripts, removed, err)
		}
	}
}

func TestProcessSettingsEmptyFile(t *testing.T) {
	for _, in := range []string{"", " \n\t"} {
		out, scripts, removed, err := processSettings([]byte(in), "/home/dev")
		var got map[string]any
		if err != nil || json.Unmarshal(out, &got) != nil || len(got) != 0 || len(scripts) != 0 || len(removed) != 0 {
			t.Errorf("%q: out %q, err %v", in, out, err)
		}
	}
}

func TestProcessSettingsMessageNamesInterpreter(t *testing.T) {
	in := `{"statusLine":{"type":"command","command":"bash /opt/x.sh --flag"}}`
	_, _, removed, err := processSettings([]byte(in), "/home/dev")
	if err != nil || len(removed) != 1 || !strings.Contains(removed[0], `"bash /opt/x.sh"`) {
		t.Errorf("removed %q, err %v", removed, err)
	}
}

func TestProcessSettingsInvalidJSON(t *testing.T) {
	for _, in := range []string{`{"hooks":`, `[]`, `null`} {
		if _, _, _, err := processSettings([]byte(in), "/home/dev"); err == nil {
			t.Errorf("%q: no error", in)
		}
	}
}

func TestProcessSettingsOddStructure(t *testing.T) {
	for _, in := range []string{
		`{"hooks":[]}`,
		`{"statusLine":"x"}`,
		`{"hooks":{"Stop":"x"}}`,
		`{"hooks":{"Stop":[]}}`,
		`{"hooks":{"Stop":[{"hooks":[]}]}}`,
		`{"hooks":{"Stop":[{"hooks":null}]}}`,
		`{"hooks":{"Stop":[{"matcher":"x"}]}}`,
		`{"hooks":{"Stop":[{"hooks":["x"]}]}}`,
		`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":5}]}]}}`,
	} {
		out, _, removed, err := processSettings([]byte(in), "/home/dev")
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if len(removed) != 1 {
			t.Errorf("%s: removed = %q", in, removed)
		}
		var got map[string]any
		if err := json.Unmarshal(out, &got); err != nil || len(got) != 0 {
			t.Errorf("%s: output %s", in, out)
		}
	}
	// The rest of the file stays.
	in := `{"model":"x","hooks":{"Stop":[{"matcher":"x"}],"Start":[{"hooks":[{"type":"prompt"}]}]}}`
	out, _, removed, err := processSettings([]byte(in), "/home/dev")
	if err != nil || len(removed) != 1 || !strings.Contains(string(out), `"Start"`) || !strings.Contains(string(out), `"model"`) {
		t.Errorf("got %s, removed %q, err %v", out, removed, err)
	}
}

func TestProcessSettingsEmptyHooksDropped(t *testing.T) {
	in := `{"model":"x","hooks":{"Stop":[{"hooks":[{"type":"command","command":"tool"}]}]}}`
	out, _, removed, err := processSettings([]byte(in), "/home/dev")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(got, map[string]any{"model": "x"}) || len(removed) != 1 {
		t.Errorf("got %s, removed %q", out, removed)
	}
}

func TestPrepare(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	for _, d := range []string{"plugins", "skills", "projects/-other-project/memory"} {
		if err := os.MkdirAll(filepath.Join(claudeDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := `{"model":"opus","statusLine":{"type":"command","command":"$HOME/.claude/s.sh"}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "s.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// CLAUDE.md is a symlink, as with a dotfiles manager.
	realMD := filepath.Join(home, "dotfiles", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(realMD), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(realMD, []byte("# hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realMD, filepath.Join(claudeDir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	// The host home path itself may contain symlinks, for example on macOS.
	realHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}

	proj := filepath.Join(home, "work", "my.proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c, err := Prepare(context.Background(), s, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}

	projDir := filepath.Join(claudeDir, "projects", ProjectDirName(s.ProjectPath))
	memDir := filepath.Join(projDir, "memory")
	if fi, err := os.Stat(memDir); err != nil || !fi.IsDir() {
		t.Fatalf("project memory dir not created on host: %v", err)
	}

	byContainer := map[string]session.Mount{}
	for _, m := range c.Mounts {
		byContainer[m.Container] = m
	}
	want := map[string]struct {
		host string
		ro   bool
	}{
		claudeDir:                                   {filepath.Join(s.Dir, "claude"), false},
		filepath.Join(home, ".claude.json"):         {filepath.Join(s.Dir, "claude.json"), false},
		ManagedSettingsPath:                         {filepath.Join(s.Dir, "managed-settings.json"), true},
		filepath.Join(claudeDir, "s.sh"):            {filepath.Join(realHome, ".claude", "s.sh"), true},
		filepath.Join(claudeDir, "plugins"):         {filepath.Join(realHome, ".claude", "plugins"), true},
		filepath.Join(claudeDir, "skills"):          {filepath.Join(realHome, ".claude", "skills"), true},
		filepath.Join(claudeDir, "plugins", "data"): {filepath.Join(s.Dir, "claude-plugin-data"), false},
		filepath.Join(claudeDir, "CLAUDE.md"):       {filepath.Join(realHome, "dotfiles", "CLAUDE.md"), true},
		projDir:                                     {filepath.Join(realHome, ".claude", "projects", ProjectDirName(s.ProjectPath)), false},
		memDir:                                      {filepath.Join(s.Dir, "claude-memory"), false},
	}
	if len(c.Mounts) != len(want) {
		t.Errorf("got %d mounts, want %d: %+v", len(c.Mounts), len(want), c.Mounts)
	}
	for ctr, w := range want {
		m, ok := byContainer[ctr]
		if !ok {
			t.Errorf("no mount at %s", ctr)
			continue
		}
		if m.Host != w.host || m.ReadOnly != w.ro {
			t.Errorf("mount at %s: got %s ro=%v, want %s ro=%v", ctr, m.Host, m.ReadOnly, w.host, w.ro)
		}
	}
	for _, m := range c.Mounts {
		if strings.Contains(m.Container, "-other-project") {
			t.Errorf("other project mounted: %s", m.Container)
		}
	}

	// Parent mounts come first.
	for i, m := range c.Mounts {
		for _, n := range c.Mounts[i+1:] {
			if strings.HasPrefix(m.Container, n.Container+"/") {
				t.Errorf("%s comes before its parent %s", m.Container, n.Container)
			}
		}
	}

	// ~/.claude.json trusts the resolved project path.
	var cfg struct {
		Projects map[string]map[string]any `json:"projects"`
	}
	readJSON(t, filepath.Join(s.Dir, "claude.json"), &cfg)
	if cfg.Projects[s.ProjectPath]["hasTrustDialogAccepted"] != true {
		t.Errorf("project %s not trusted: %+v", s.ProjectPath, cfg.Projects)
	}

	// The status line script is supported, so the copy keeps the status
	// line. The host file is not changed.
	var managed map[string]any
	readJSON(t, filepath.Join(s.Dir, "managed-settings.json"), &managed)
	var cp map[string]any
	// The copy sits inside the writable claude dir, not on its own mount.
	readJSON(t, filepath.Join(s.Dir, "claude", "settings.json"), &cp)
	if cp["model"] != "opus" || cp["statusLine"] == nil {
		t.Errorf("settings copy: %+v", cp)
	}
	if b, _ := os.ReadFile(filepath.Join(claudeDir, "settings.json")); string(b) != settings {
		t.Errorf("host settings.json changed: %s", b)
	}
	if managed["claudeMd"] != instructions {
		t.Error("written managed settings lack the claudeMd text")
	}
	if managed["autoMemoryEnabled"] != false {
		t.Errorf("auto memory not off: %+v", managed)
	}
	if _, ok := managed["autoMemoryDirectory"]; ok {
		t.Errorf("autoMemoryDirectory set: %+v", managed)
	}

	if c.Env["DISABLE_AUTOUPDATER"] != "1" || c.Env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Errorf("env: %+v", c.Env)
	}
}

// newTestSession returns a session for a project under a fake home.
func newTestSession(t *testing.T, home string) *session.Session {
	t.Helper()
	proj := filepath.Join(home, "work", "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func captureStderr(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := stderr
	stderr = &buf
	t.Cleanup(func() { stderr = old })
	return &buf
}

func TestPrepareHooksStayOn(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"~/.claude/done.sh > /dev/null"}]}]}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "done.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	errOut := captureStderr(t)
	s := newTestSession(t, home)
	if _, err := Prepare(context.Background(), s, nil, MCP{}); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 {
		t.Errorf("unexpected stderr: %q", errOut.String())
	}
}

func TestPrepareRemovedNotice(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"statusLine":{"type":"command","command":"bash $HOME/s.sh"}}`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut := captureStderr(t)
	s := newTestSession(t, home)
	if _, err := Prepare(context.Background(), s, nil, MCP{}); err != nil {
		t.Fatal(err)
	}
	got := errOut.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "removed status line") || !strings.Contains(got, "not a file under ~/.claude") {
		t.Errorf("stderr = %q", got)
	}
	var cp map[string]any
	readJSON(t, filepath.Join(s.Dir, "claude", "settings.json"), &cp)
	if _, ok := cp["statusLine"]; ok {
		t.Errorf("status line stayed in the copy: %+v", cp)
	}
}

func TestPrepareUnparseableSettings(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := `{"hooks":`
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestSession(t, home)
	_, err := Prepare(context.Background(), s, nil, MCP{})
	if err == nil {
		t.Fatal("no error for invalid settings.json")
	}
	if !strings.Contains(err.Error(), filepath.Join(claudeDir, "settings.json")) {
		t.Errorf("error does not name the file: %v", err)
	}
}

func TestPrepareMissingClaudeDir(t *testing.T) {
	home := t.TempDir()
	s := newTestSession(t, home)
	c, err := Prepare(context.Background(), s, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(home, ".claude"))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("claude dir: %v %v", fi, err)
	}
	// No shared entries exist, so only the generated mounts and the
	// project mounts are left.
	if len(c.Mounts) != 5 {
		t.Errorf("got %d mounts: %+v", len(c.Mounts), c.Mounts)
	}
}

func TestPrepareTwoSessions(t *testing.T) {
	home := t.TempDir()
	s1 := newTestSession(t, home)
	c1, err := Prepare(context.Background(), s1, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := session.New(s1.ProjectPath, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	c2, err := Prepare(context.Background(), s2, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}
	if s1.Dir == s2.Dir {
		t.Fatal("sessions share a dir")
	}
	projDir := filepath.Join(home, ".claude", "projects", ProjectDirName(s1.ProjectPath))
	host := func(c session.Contribution) string {
		for _, m := range c.Mounts {
			if m.Container == projDir {
				return m.Host
			}
		}
		t.Fatal("no project mount")
		return ""
	}
	if host(c1) != host(c2) {
		t.Errorf("project dir differs: %s vs %s", host(c1), host(c2))
	}
	for _, m := range c2.Mounts {
		if strings.HasPrefix(m.Host, s1.Dir) {
			t.Errorf("session 2 mounts session 1 dir: %s", m.Host)
		}
	}
}

func TestPrepareSymlinkedProjectDir(t *testing.T) {
	home := t.TempDir()
	s := newTestSession(t, home)
	name := ProjectDirName(s.ProjectPath)
	target := filepath.Join(home, "elsewhere", "transcripts")
	if err := os.MkdirAll(filepath.Join(target, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	projects := filepath.Join(home, ".claude", "projects")
	if err := os.MkdirAll(projects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(projects, name)); err != nil {
		t.Fatal(err)
	}
	c, err := Prepare(context.Background(), s, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}
	wantHost, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(projects, name)
	found := false
	for _, m := range c.Mounts {
		if m.Container == projDir {
			found = true
			if m.Host != wantHost {
				t.Errorf("host = %s, want %s", m.Host, wantHost)
			}
		}
	}
	if !found {
		t.Error("no project mount")
	}
}

func TestPrepareOddProjectPath(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "work", "my proj:x")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	c, err := Prepare(context.Background(), s, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}
	// The name under projects/ replaces ':' and ' ', so the mounts for the
	// project dir have none of them.
	name := ProjectDirName(s.ProjectPath)
	if strings.ContainsAny(name, ": ") {
		t.Fatalf("name %q has ':' or ' '", name)
	}
	projDir := filepath.Join(s.HomeDir, ".claude", "projects", name)
	found := false
	for _, m := range c.Mounts {
		if strings.ContainsAny(m.Host+m.Container, ":,") {
			t.Errorf("mount with ':' or ',': %+v", m)
		}
		if m.Container == projDir {
			found = true
		}
	}
	if !found {
		t.Error("no project mount")
	}
}

func TestProjectDirNameUnicodeForms(t *testing.T) {
	// Claude Code normalizes to NFC first. This code does not, so the
	// decomposed form of e-acute maps to another name. This pins that.
	nfc := "/home/dev/caf\u00e9"
	nfd := "/home/dev/cafe\u0301"
	if got, want := ProjectDirName(nfc), "-home-dev-caf-"; got != want {
		t.Errorf("NFC: got %q, want %q", got, want)
	}
	if got, want := ProjectDirName(nfd), "-home-dev-cafe-"; got != want {
		t.Errorf("NFD: got %q, want %q", got, want)
	}
	// Invalid UTF-8 becomes U+FFFD, one unit, one dash.
	if got, want := ProjectDirName("/home/dev/a\xffb"), "-home-dev-a-b"; got != want {
		t.Errorf("invalid UTF-8: got %q, want %q", got, want)
	}
}

// Podman creates missing mount targets as container root, which leaves dirs
// the user cannot delete on Linux. Prepare must create them.
func TestPrepareCreatesMountTargets(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	for _, d := range []string{"plugins", "skills"} {
		if err := os.MkdirAll(filepath.Join(claudeDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"settings.json", "CLAUDE.md"} {
		if err := os.WriteFile(filepath.Join(claudeDir, f), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	proj := filepath.Join(home, "work", "p")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := session.New(proj, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, err := Prepare(context.Background(), s, nil, MCP{})
	if err != nil {
		t.Fatal(err)
	}

	var base string
	for _, m := range c.Mounts {
		if m.Container == claudeDir {
			base = m.Host
		}
	}
	if base == "" {
		t.Fatal("no mount for the claude dir")
	}
	checked := 0
	for _, m := range c.Mounts {
		rel, err := filepath.Rel(claudeDir, m.Container)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		// The memory and plugins/data targets sit in host dirs.
		if filepath.Base(rel) == "memory" || rel == filepath.Join("plugins", "data") {
			continue
		}
		fi, err := os.Stat(filepath.Join(base, rel))
		if err != nil {
			t.Errorf("mount target %s missing: %v", rel, err)
			continue
		}
		hostFi, err := os.Stat(m.Host)
		if err != nil {
			t.Fatal(err)
		}
		if fi.IsDir() != hostFi.IsDir() {
			t.Errorf("mount target %s: dir=%v, host dir=%v", rel, fi.IsDir(), hostFi.IsDir())
		}
		checked++
	}
	// plugins, skills, CLAUDE.md and the project dir. settings.json is a
	// copy in the claude dir and has no mount.
	if checked != 4 {
		t.Errorf("checked %d targets, want 4", checked)
	}
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestPrepareModel(t *testing.T) {
	tests := []struct {
		name     string
		settings string
		args     []string
		want     []string
	}{
		{"present", `{"model":"opus"}`, nil, []string{"--model", "opus"}},
		{"absent", `{"theme":"dark"}`, nil, nil},
		{"no file", "", nil, nil},
		{"empty", `{"model":""}`, nil, nil},
		{"not a string", `{"model":{"name":"opus"}}`, nil, nil},
		{"wrong key case", `{"Model":"opus"}`, nil, nil},
		{"both key cases", `{"model":"sonnet","Model":"opus"}`, nil, []string{"--model", "sonnet"}},
		{"env model", `{"model":"opus","env":{"ANTHROPIC_MODEL":"haiku"}}`, nil, nil},
		{"env model empty", `{"model":"opus","env":{"ANTHROPIC_MODEL":""}}`, nil, []string{"--model", "opus"}},
		{"env model not a string", `{"model":"opus","env":{"ANTHROPIC_MODEL":1}}`, nil, []string{"--model", "opus"}},
		{"developer flag", `{"model":"opus"}`, []string{"-p", "hi", "--model", "haiku"}, nil},
		{"developer flag with value", `{"model":"opus"}`, []string{"--model=haiku"}, nil},
		{"after bare --", `{"model":"opus"}`, []string{"--", "--model"}, []string{"--model", "opus"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			claudeDir := filepath.Join(home, ".claude")
			if err := os.MkdirAll(claudeDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tt.settings != "" {
				if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(tt.settings), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			proj := filepath.Join(home, "work", "proj")
			if err := os.MkdirAll(proj, 0o700); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			s, err := session.New(proj, home, &log)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			c, err := Prepare(context.Background(), s, tt.args, MCP{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(c.ClaudeArgs, tt.want) {
				t.Errorf("claude args = %q, want %q", c.ClaudeArgs, tt.want)
			}
			logged := strings.Contains(log.String(), "claudedir: model ")
			if logged != (tt.want != nil) {
				t.Errorf("log = %q", log.String())
			}
		})
	}
}

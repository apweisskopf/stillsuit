// Package claudedir prepares the Claude config for the container.
//
// The container sees parts of the host ~/.claude at the same paths. Shared
// config is read-only. Only the transcripts of this project are writable.
// ~/.claude.json and a managed settings file are generated per run.
package claudedir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"

	"stillsuit/internal/session"
)

// ManagedSettingsPath is where Claude Code reads managed settings on Linux.
const ManagedSettingsPath = "/etc/claude-code/managed-settings.json"

// stderr is where the notice about disabled hooks goes.
var stderr io.Writer = os.Stderr

// readOnlyEntries are the parts of ~/.claude shared read-only.
var readOnlyEntries = []string{"settings.json", "plugins", "skills", "agents", "commands", "CLAUDE.md"}

// Prepare writes ~/.claude.json and the managed settings into the session
// dir and returns the mounts for the parts of ~/.claude to share.
func Prepare(ctx context.Context, s *session.Session) (session.Contribution, error) {
	if err := ctx.Err(); err != nil {
		return session.Contribution{}, err
	}
	claudeDir := filepath.Join(s.HomeDir, ".claude")
	projDir := filepath.Join(claudeDir, "projects", ProjectDirName(s.ProjectPath))
	memDir := filepath.Join(projDir, "memory")

	// The projects dir must exist on the host before it can be mounted.
	// memory/ is created too, so podman does not create the mount point.
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		return session.Contribution{}, fmt.Errorf("create project dir: %w", err)
	}

	// base becomes ~/.claude in the container. It is writable, so Claude
	// Code can keep its caches and state there. It is deleted with the
	// session.
	base, err := s.Subdir("claude")
	if err != nil {
		return session.Contribution{}, err
	}
	emptyMem, err := s.Subdir("claude-memory")
	if err != nil {
		return session.Contribution{}, err
	}

	cfg, err := claudeJSON(s.ProjectPath)
	if err != nil {
		return session.Contribution{}, err
	}
	cfgPath := filepath.Join(s.Dir, "claude.json")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return session.Contribution{}, err
	}

	disableHooks, reason := hooksNeedDisabling(filepath.Join(claudeDir, "settings.json"), s.HomeDir)
	if disableHooks {
		s.Logf("claudedir: hooks and status line off: %s", reason)
		fmt.Fprintf(stderr, "stillsuit: hooks and status line are off in the container: %s\n", reason)
	}
	managed, err := managedSettings(disableHooks)
	if err != nil {
		return session.Contribution{}, err
	}
	managedPath := filepath.Join(s.Dir, "managed-settings.json")
	if err := os.WriteFile(managedPath, managed, 0o644); err != nil {
		return session.Contribution{}, err
	}

	// Parent mounts come before the mounts nested in them.
	mounts := []session.Mount{
		{Host: base, Container: claudeDir},
		{Host: cfgPath, Container: filepath.Join(s.HomeDir, ".claude.json")},
		{Host: managedPath, Container: ManagedSettingsPath, ReadOnly: true},
	}
	for _, name := range readOnlyEntries {
		p := filepath.Join(claudeDir, name)
		host, err := filepath.EvalSymlinks(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return session.Contribution{}, err
		}
		if err := makeTarget(filepath.Join(base, name), host); err != nil {
			return session.Contribution{}, err
		}
		mounts = append(mounts, session.Mount{Host: host, Container: p, ReadOnly: true})
	}
	hostProj, err := filepath.EvalSymlinks(projDir)
	if err != nil {
		return session.Contribution{}, err
	}
	// Mount targets in base are created here, owned by the user. If podman
	// creates them, they belong to the subuid of container root and the
	// session dir can no longer be deleted on Linux.
	if err := makeTarget(filepath.Join(base, "projects", ProjectDirName(s.ProjectPath)), hostProj); err != nil {
		return session.Contribution{}, err
	}
	mounts = append(mounts,
		session.Mount{Host: hostProj, Container: projDir},
		session.Mount{Host: emptyMem, Container: memDir},
	)
	s.Logf("claudedir: project dir %s", projDir)

	return session.Contribution{
		Mounts: mounts,
		// Turns off Claude Code and plugin marketplace auto-update. The
		// managed settings set it too. The env var also covers the time
		// before settings load.
		// CLAUDE_CODE_DISABLE_AUTO_MEMORY turns auto memory off. It wins
		// over the autoMemoryEnabled setting in either direction.
		Env: map[string]string{
			"DISABLE_AUTOUPDATER":             "1",
			"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1",
		},
	}, nil
}

// makeTarget creates the mount target for host at target. It is a dir if
// host is a dir, else an empty file.
func makeTarget(target, host string) error {
	fi, err := os.Stat(host)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return os.MkdirAll(target, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// maxDirName is the length after which Claude Code shortens a project dir
// name and adds a hash.
const maxDirName = 200

// ProjectDirName returns the name Claude Code uses under ~/.claude/projects/
// for a project path. Every UTF-16 code unit that is not an ASCII letter or
// digit becomes "-". Names over 200 units are cut to 200 and get "-" plus a
// base 36 hash of the path. This copies Claude Code 2.1.303 and 2.1.308.
// Claude Code normalizes paths to NFC first. This function does not, so a
// path in NFD form with non-ASCII letters may map to another name.
func ProjectDirName(path string) string {
	units := utf16.Encode([]rune(path))
	out := make([]byte, len(units))
	for i, u := range units {
		if u < 128 && isAlnum(byte(u)) {
			out[i] = byte(u)
		} else {
			out[i] = '-'
		}
	}
	if len(out) <= maxDirName {
		return string(out)
	}
	return string(out[:maxDirName]) + "-" + strconv.FormatInt(jsHashAbs(units), 36)
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// jsHashAbs is Math.abs of the 32-bit hash h = h*31 + c over UTF-16 units.
func jsHashAbs(units []uint16) int64 {
	var h int32
	for _, u := range units {
		h = h*31 + int32(u)
	}
	v := int64(h)
	if v < 0 {
		v = -v
	}
	return v
}

// claudeJSON returns a minimal ~/.claude.json. It skips the welcome screen
// and trusts the project. Nothing comes from the host file.
func claudeJSON(projectPath string) ([]byte, error) {
	cfg := map[string]any{
		"hasCompletedOnboarding": true,
		"projects": map[string]any{
			projectPath: map[string]any{"hasTrustDialogAccepted": true},
		},
	}
	return marshal(cfg)
}

// managedSettings returns the managed settings for the container.
//
// Auto memory is off. The empty mount over projects/<this>/memory/ is a
// second layer. Claude Code keys auto memory on the git root, so the mount
// alone misses subdirs and worktrees.
func managedSettings(disableHooks bool) ([]byte, error) {
	m := map[string]any{
		"permissions":       map[string]any{"defaultMode": "auto"},
		"env":               map[string]any{"DISABLE_AUTOUPDATER": "1"},
		"autoMemoryEnabled": false,
	}
	if disableHooks {
		// Also turns off the status line and the file suggestion command.
		m["disableAllHooks"] = true
	}
	return marshal(m)
}

func marshal(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// hostSettings is the part of settings.json that runs commands.
type hostSettings struct {
	Hooks map[string][]struct {
		Hooks []command `json:"hooks"`
	} `json:"hooks"`
	StatusLine     *command `json:"statusLine"`
	FileSuggestion *command `json:"fileSuggestion"`
}

type command struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// hooksNeedDisabling reports whether a hook, the status line or the file
// suggestion command in the host settings.json references a host path. Such commands fail in the
// container. Only paths are detected. Commands that call a host tool by
// name are not. A missing file needs nothing. A file that
// does not parse turns hooks off to be safe.
func hooksNeedDisabling(settingsPath, home string) (bool, string) {
	b, err := os.ReadFile(settingsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, ""
	}
	if err != nil {
		return true, "cannot read settings.json"
	}
	var hs hostSettings
	if err := json.Unmarshal(b, &hs); err != nil {
		return true, "cannot parse settings.json"
	}
	for event, groups := range hs.Hooks {
		for _, g := range groups {
			for _, c := range g.Hooks {
				if c.Type == "command" && referencesHostPath(c.Command, home) {
					return true, "a " + event + " hook references a host path"
				}
			}
		}
	}
	if c := hs.StatusLine; c != nil && referencesHostPath(c.Command, home) {
		return true, "the status line references a host path"
	}
	if c := hs.FileSuggestion; c != nil && referencesHostPath(c.Command, home) {
		return true, "the file suggestion command references a host path"
	}
	return false, ""
}

// referencesHostPath reports whether a shell command names an absolute path
// or a path in the home dir. It is a rough check on words, not a parser.
func referencesHostPath(cmd, home string) bool {
	if hasPathPrefix(cmd, home) {
		return true
	}
	for _, w := range strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '"' || r == '\'' || r == '=' || r == ';' || r == '|' || r == '&' || r == '(' || r == ')' || r == '<' || r == '>' || r == '`'
	}) {
		// /dev/null and friends exist in the container.
		if w == "/dev" || strings.HasPrefix(w, "/dev/") {
			continue
		}
		if strings.HasPrefix(w, "/") || strings.HasPrefix(w, "~") ||
			strings.HasPrefix(w, "$HOME") || strings.HasPrefix(w, "${HOME}") {
			return true
		}
	}
	return false
}

// hasPathPrefix reports whether cmd contains the dir home as a whole path,
// so /home/dev matches /home/dev/x but not /home/devops.
func hasPathPrefix(cmd, home string) bool {
	if home == "" || home == "/" {
		return false
	}
	home = strings.TrimSuffix(home, "/")
	for i := 0; ; {
		j := strings.Index(cmd[i:], home)
		if j < 0 {
			return false
		}
		end := i + j + len(home)
		if end == len(cmd) || cmd[end] == '/' || !isNameChar(cmd[end]) {
			return true
		}
		i += j + 1
	}
}

func isNameChar(c byte) bool {
	return isAlnum(c) || c == '-' || c == '_' || c == '.'
}

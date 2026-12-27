// Package claudedir prepares the Claude config for the container.
//
// The container sees parts of the host ~/.claude at the same paths. Shared
// config is read-only. Only the transcripts of this project are writable.
// ~/.claude.json and a managed settings file are generated per run.
package claudedir

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"

	"stillsuit/internal/nfs"
	"stillsuit/internal/session"
)

// instructions is the fixed text for the claudeMd key of the managed
// settings. It is the same in every session.
//
//go:embed instructions.md
var instructions string

// ManagedSettingsPath is where Claude Code reads managed settings on Linux.
const ManagedSettingsPath = "/etc/claude-code/managed-settings.json"

// stderr is where the notices about removed hooks go.
var stderr io.Writer = os.Stderr

// IsNFS reports whether a path is on NFS. Tests replace it, also tests
// in internal/app.
var IsNFS = nfs.Is

// readOnlyEntries are the parts of ~/.claude shared read-only.
var readOnlyEntries = []string{"plugins", "skills", "agents", "commands", "CLAUDE.md"}

// MCP is the MCP proxy of the session as claude in the container sees it.
// The zero value means no offered server.
type MCP struct {
	// Key is the session key. It goes into each entry as the header
	// KeyHeader.
	Key       string
	KeyHeader string
	// Servers are the offered servers.
	Servers []MCPServer
}

// MCPServer is one offered server.
type MCPServer struct {
	Name string
	// URL is the address of the server on the MCP proxy, as the container
	// reaches it.
	URL string
}

// Prepare writes ~/.claude.json and the managed settings into the session
// dir and returns the mounts for the parts of ~/.claude to share. claudeArgs
// are the developer's claude args. If they set no model, the model from the
// host settings.json is passed with --model. mcp lists the servers for
// ~/.claude.json.
func Prepare(ctx context.Context, s *session.Session, claudeArgs []string, mcp MCP) (session.Contribution, error) {
	if err := ctx.Err(); err != nil {
		return session.Contribution{}, err
	}
	claudeDir := filepath.Join(s.HomeDir, ".claude")
	projDir := ProjectDir(s.HomeDir, s.ProjectPath)
	memDir := filepath.Join(projDir, "memory")

	// The projects dir must exist on the host before it can be mounted.
	// memory/ is created too, so podman does not create the mount point.
	if err := makeProjectDir(projDir); err != nil {
		return session.Contribution{}, fmt.Errorf("create project dir: %w", err)
	}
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
	pluginData, err := s.Subdir("claude-plugin-data")
	if err != nil {
		return session.Contribution{}, err
	}

	cfg, err := claudeJSON(s.ProjectPath, mcp)
	if err != nil {
		return session.Contribution{}, err
	}
	cfgPath := filepath.Join(s.Dir, "claude.json")
	if err := os.WriteFile(cfgPath, cfg, 0o600); err != nil {
		return session.Contribution{}, err
	}

	// The container gets a writable copy of settings.json inside base. A
	// bind mount of the file itself would make Claude Code fail with
	// EBUSY, because a rename cannot replace a mount point. The host file
	// is never modified.
	var scripts []script
	var model string
	hostSettings := filepath.Join(claudeDir, "settings.json")
	raw, err := os.ReadFile(hostSettings)
	if err == nil {
		out, found, removed, perr := processSettings(raw, s.HomeDir)
		if perr != nil {
			return session.Contribution{}, fmt.Errorf("parse %s: %w", hostSettings, perr)
		}
		scripts = found
		model = hostModel(raw)
		for _, r := range removed {
			s.Logf("claudedir: removed %s", r)
			fmt.Fprintf(stderr, "stillsuit: removed %s\n", r)
		}
		if err := os.WriteFile(filepath.Join(base, "settings.json"), out, 0o600); err != nil {
			return session.Contribution{}, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return session.Contribution{}, fmt.Errorf("read %s: %w", hostSettings, err)
	}
	managed, err := managedSettings()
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
		if name == "plugins" {
			// Claude Code writes plugin state to plugins/data. The agent gets an
			// empty writable dir there. The host dir is never writable. The
			// target is an empty dir in the host plugins dir, because the
			// plugins mount is read-only.
			dataDir := filepath.Join(host, "data")
			if err := mkdirAllTraversable(dataDir); err != nil {
				return session.Contribution{}, fmt.Errorf("create plugin data mount target %s: %w", dataDir, err)
			}
			mounts = append(mounts, session.Mount{Host: pluginData, Container: filepath.Join(p, "data")})
		}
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
	// Hook and status line files come last. They may sit in a dir that is
	// mounted above, so they must follow that mount.
	for _, sc := range scripts {
		if sc.mounted {
			continue
		}
		rel, err := filepath.Rel(claudeDir, sc.container)
		if err != nil {
			return session.Contribution{}, err
		}
		if err := makeTarget(filepath.Join(base, rel), sc.host); err != nil {
			return session.Contribution{}, err
		}
		mounts = append(mounts, session.Mount{Host: sc.host, Container: sc.container, ReadOnly: true})
	}
	s.Logf("claudedir: project dir %s", projDir)

	// Claude Code drops model from settings.json when the org default
	// looks newer than what ~/.claude.json has seen. ~/.claude.json is
	// fresh every run, so the host model goes in as a flag. A model on
	// the command line wins.
	var args []string
	if model != "" && !hasModelFlag(claudeArgs) {
		args = []string{"--model", model}
		s.Logf("claudedir: model %s", model)
	}

	return session.Contribution{
		Mounts:     mounts,
		ClaudeArgs: args,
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

// makeProjectDir creates dir and its parents if dir is missing. dir is
// the outer mount of the empty memory/ mount. On NFS the container
// runtime needs go+x on it to create the memory/ target, so there it is
// created 0711. Elsewhere it is 0700. A dir that exists is left as it is.
func makeProjectDir(dir string) error {
	if _, err := os.Stat(dir); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	onNFS, err := IsNFS(parent)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o700)
	if onNFS {
		mode = 0o711
	}
	if err := os.Mkdir(dir, mode); err != nil {
		// Another session created it in between. It is not ours to change.
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		return err
	}
	// The umask may have removed go+x.
	return os.Chmod(dir, mode)
}

// mkdirAllTraversable is os.MkdirAll with mode 0755 for the dirs it creates,
// whatever the umask. Mount targets in the session claude/ dir lie inside
// the claude/ mount, so on NFS the container runtime needs go+x on the
// dirs on their way. Dirs that exist are left as they are.
func mkdirAllTraversable(dir string) error {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		_, err := os.Stat(d)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || d == filepath.Dir(d) {
			return err
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o755); err != nil {
			return err
		}
		if err := os.Chmod(missing[i], 0o755); err != nil {
			return err
		}
	}
	return nil
}

// makeTarget creates the mount target for host at target. It is a dir if
// host is a dir, else an empty file.
func makeTarget(target, host string) error {
	fi, err := os.Stat(host)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		return mkdirAllTraversable(target)
	}
	if err := mkdirAllTraversable(filepath.Dir(target)); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// ProjectDir returns the host dir ~/.claude/projects/<name> for a project
// path. It is mounted read-write into the container.
func ProjectDir(home, project string) string {
	return filepath.Join(home, ".claude", "projects", ProjectDirName(project))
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
// and the auto mode intro, and trusts the project. It has one http MCP
// server per offered server and no mcpServers key without one. Nothing
// comes from the host file.
func claudeJSON(projectPath string, mcp MCP) ([]byte, error) {
	cfg := map[string]any{
		"hasCompletedOnboarding":      true,
		"hasSeenAutoModeEntryWarning": true,
		"projects": map[string]any{
			projectPath: map[string]any{"hasTrustDialogAccepted": true},
		},
	}
	if len(mcp.Servers) > 0 {
		servers := map[string]any{}
		for _, m := range mcp.Servers {
			servers[m.Name] = map[string]any{
				"type":    "http",
				"url":     m.URL,
				"headers": map[string]string{mcp.KeyHeader: mcp.Key},
			}
		}
		cfg["mcpServers"] = servers
	}
	return marshal(cfg)
}

// managedSettings returns the managed settings for the container.
//
// Auto memory is off. The empty mount over projects/<this>/memory/ is a
// second layer. Claude Code keys auto memory on the git root, so the mount
// alone misses subdirs and worktrees.
func managedSettings() ([]byte, error) {
	m := map[string]any{
		"permissions":       map[string]any{"defaultMode": "auto"},
		"env":               map[string]any{"DISABLE_AUTOUPDATER": "1"},
		"autoMemoryEnabled": false,
		"claudeMd":          instructions,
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

// script is a hook or status line file under ~/.claude that is mounted
// read-only at the same path.
type script struct {
	host      string
	container string
	// mounted is true if the file sits in a dir of ~/.claude that is
	// already mounted read-only, so it needs no mount of its own.
	mounted bool
}

// interpreters may come before the script in a command. These are the ones
// that exist in the image.
var interpreters = []string{"bash", "sh"}

// deniedEntries are the entries of ~/.claude that never mount as a script.
// They hold credentials, history, other projects, the memory that is hidden
// from the container and session state. The settings*.json files are
// denied too.
var deniedEntries = []string{
	".credentials.json", "history.jsonl", "projects", "todos", "shell-snapshots",
	".claude.json", "ide", "file-history", "session-env", "debug",
}

// denied reports whether a path relative to ~/.claude is not allowed as a
// script. The match ignores case, because macOS file systems do.
func denied(rel string) bool {
	rel = strings.ToLower(rel)
	first, _, _ := strings.Cut(rel, "/")
	if slices.Contains(deniedEntries, first) {
		return true
	}
	ok, _ := filepath.Match("settings*.json", rel)
	return ok
}

// sameAsDenied reports whether fi is a hard link to a file that exists as a
// denied entry of the resolved claudeDir. Only the top-level entries are
// compared.
func sameAsDenied(fi os.FileInfo, claudeDir string) bool {
	names := slices.Clone(deniedEntries)
	if entries, err := os.ReadDir(claudeDir); err == nil {
		for _, e := range entries {
			if ok, _ := filepath.Match("settings*.json", strings.ToLower(e.Name())); ok {
				names = append(names, e.Name())
			}
		}
	}
	for _, n := range names {
		if d, err := os.Stat(filepath.Join(claudeDir, n)); err == nil && os.SameFile(fi, d) {
			return true
		}
	}
	return false
}

// hostModel returns the model from the host settings.json, or "" if it is
// missing or not a string. Keys match case-sensitively, like in Claude
// Code. It also returns "" if env sets ANTHROPIC_MODEL to a non-empty
// string. Claude Code ranks --model above that env var, so the flag would
// override the host model. raw must have passed processSettings.
func hostModel(raw []byte) string {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return ""
	}
	var env map[string]json.RawMessage
	if json.Unmarshal(top["env"], &env) == nil {
		var em string
		if json.Unmarshal(env["ANTHROPIC_MODEL"], &em) == nil && em != "" {
			return ""
		}
	}
	var m string
	if json.Unmarshal(top["model"], &m) != nil {
		return ""
	}
	return m
}

// hasModelFlag reports whether args set --model before a bare "--".
func hasModelFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--model" || strings.HasPrefix(a, "--model=") {
			return true
		}
	}
	return false
}

// processSettings returns the settings.json copy for the container.
//
// A command is supported if its first word is a file under ~/.claude, or if
// its first word is an interpreter and the next word is such a file. Every
// other hook command, an unsupported status line and an unsupported file
// suggestion command are removed. So is an entry with an odd structure.
// removed holds one line for each. Unknown keys stay as they are. An error
// means the file is not valid JSON. An empty file, or one with only white
// space, counts as {}.
func processSettings(raw []byte, home string) (out []byte, scripts []script, removed []string, err error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte("{}")
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, nil, nil, err
	}
	if top == nil {
		return nil, nil, nil, errors.New("the top level is not an object")
	}
	seen := map[string]bool{}
	drop := func(what, why string) {
		removed = append(removed, fmt.Sprintf("%s: %s", what, why))
	}
	// keep reports whether a command stays. It records the script to mount.
	keep := func(cmd, what string) bool {
		sc, reason := supportedScript(cmd, home)
		if reason != "" {
			drop(fmt.Sprintf("%s %q", what, describe(cmd)), reason)
			return false
		}
		if !seen[sc.container] {
			seen[sc.container] = true
			scripts = append(scripts, sc)
		}
		return true
	}

	for _, key := range []struct{ name, what string }{
		{"statusLine", "status line"},
		{"fileSuggestion", "file suggestion command"},
	} {
		v, ok := top[key.name]
		if !ok || string(v) == "null" {
			continue
		}
		var c map[string]json.RawMessage
		if json.Unmarshal(v, &c) != nil || c == nil {
			drop(key.what, "the entry is not an object")
			delete(top, key.name)
			continue
		}
		cmd, isCmd, ok := commandOf(c)
		if !ok {
			drop(key.what, "the command is not a string")
			delete(top, key.name)
		} else if isCmd && !keep(cmd, key.what) {
			delete(top, key.name)
		}
	}

	if v, ok := top["hooks"]; ok && string(v) != "null" {
		hooks := filterHooks(v, keep, drop)
		if hooks == nil {
			delete(top, "hooks")
		} else {
			top["hooks"] = hooks
		}
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(top); err != nil {
		return nil, nil, nil, err
	}
	sort.Strings(removed)
	return buf.Bytes(), scripts, removed, nil
}

// encode returns the compact JSON of v. HTML characters are not escaped.
func encode(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// filterHooks drops the hook commands for which keep returns false, odd
// entries, and the groups and events that become empty. Every drop is
// reported through drop. It returns nil if nothing is left.
func filterHooks(v json.RawMessage, keep func(cmd, what string) bool, drop func(what, why string)) json.RawMessage {
	var events map[string]json.RawMessage
	if json.Unmarshal(v, &events) != nil || events == nil {
		drop("hooks", "the entry is not an object")
		return nil
	}
	for event, ev := range events {
		what := event + " hook"
		var groups []json.RawMessage
		if json.Unmarshal(ev, &groups) != nil {
			drop(what, "the event is not a list of groups")
			delete(events, event)
			continue
		}
		if len(groups) == 0 {
			drop(what, "the event has no groups")
			delete(events, event)
			continue
		}
		keptGroups := []json.RawMessage{}
		for _, gv := range groups {
			var g map[string]json.RawMessage
			var entries []json.RawMessage
			if json.Unmarshal(gv, &g) != nil || g == nil {
				drop(what, "the group is not an object")
				continue
			}
			if json.Unmarshal(g["hooks"], &entries) != nil {
				drop(what, "the group has no hooks list")
				continue
			}
			if len(entries) == 0 {
				drop(what, "the group has no hooks")
				continue
			}
			kept := []json.RawMessage{}
			for _, hv := range entries {
				var h map[string]json.RawMessage
				if json.Unmarshal(hv, &h) != nil || h == nil {
					drop(what, "the entry is not an object")
					continue
				}
				cmd, isCmd, ok := commandOf(h)
				if !ok {
					drop(what, "the command is not a string")
					continue
				}
				if isCmd && !keep(cmd, what) {
					continue
				}
				kept = append(kept, hv)
			}
			if len(kept) == 0 {
				// Each entry was reported when it was removed.
				continue
			}
			b, err := encode(kept)
			if err != nil {
				drop(what, "cannot encode the hooks of a group")
				continue
			}
			g["hooks"] = b
			if b, err = encode(g); err != nil {
				drop(what, "cannot encode a group")
				continue
			}
			keptGroups = append(keptGroups, b)
		}
		if len(keptGroups) == 0 {
			delete(events, event)
			continue
		}
		b, err := encode(keptGroups)
		if err != nil {
			drop(what, "cannot encode the groups")
			delete(events, event)
			continue
		}
		events[event] = b
	}
	if len(events) == 0 {
		return nil
	}
	b, err := encode(events)
	if err != nil {
		drop("hooks", "cannot encode the hooks")
		return nil
	}
	return b
}

// commandOf returns the command of a hook or status line entry. isCmd is
// false for entries of another type, which stay untouched. ok is false if
// the type or the command is not a string.
func commandOf(e map[string]json.RawMessage) (cmd string, isCmd, ok bool) {
	var typ string
	if t, has := e["type"]; has {
		if json.Unmarshal(t, &typ) != nil {
			return "", false, false
		}
	}
	if typ != "command" {
		return "", false, true
	}
	if c, has := e["command"]; has {
		if json.Unmarshal(c, &cmd) != nil {
			return "", true, false
		}
	}
	return cmd, true, true
}

// supportedScript checks the first word of a command, or the word after an
// interpreter. It returns the file to mount, or the reason why the command
// is not supported.
//
// The file must resolve to a path inside the resolved ~/.claude, and neither
// the path nor the resolved path may be a denied entry.
func supportedScript(cmd, home string) (script, string) {
	const (
		noFile     = "not a file under ~/.claude, also not an interpreter (bash, sh) with such a file"
		deniedFile = "this file of ~/.claude is never mounted"
	)
	w, rest, quote, ok := nextWord(cmd)
	if !ok {
		return script{}, "the command has a broken quote"
	}
	if slices.Contains(interpreters, w) {
		if w, _, quote, ok = nextWord(rest); !ok {
			return script{}, "the command has a broken quote"
		}
	}
	p, ok := expandPath(w, quote, home)
	claudeDir := filepath.Join(home, ".claude")
	rel, inside := strings.CutPrefix(p, claudeDir+"/")
	if !ok || !inside {
		return script{}, noFile
	}
	if denied(rel) {
		return script{}, deniedFile
	}
	host, err := filepath.EvalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		return script{}, "the file does not exist"
	}
	if err != nil {
		return script{}, "the path cannot be resolved, for example because of a symlink loop"
	}
	realClaude, err := filepath.EvalSymlinks(claudeDir)
	if err != nil {
		return script{}, "~/.claude cannot be resolved"
	}
	hostRel, inside := strings.CutPrefix(host, realClaude+"/")
	if !inside {
		return script{}, "the file is a link to a path outside ~/.claude"
	}
	if denied(hostRel) {
		return script{}, deniedFile
	}
	fi, err := os.Stat(host)
	if err != nil || !fi.Mode().IsRegular() {
		return script{}, "not a regular file"
	}
	if sameAsDenied(fi, realClaude) {
		return script{}, deniedFile
	}
	// A file in a dir that is mounted read-only needs no mount, if the
	// file is really in that dir. A link to another place would be dead
	// there, and a mount point cannot be added inside a read-only mount.
	mounted := false
	for _, name := range readOnlyEntries {
		e := filepath.Join(claudeDir, name)
		if !hasDirPrefixFold(p, e) {
			continue
		}
		re, err := filepath.EvalSymlinks(e)
		if err != nil {
			continue
		}
		if !hasDirPrefixFold(host, re) {
			return script{}, "the file is a link out of a dir that is mounted read-only"
		}
		mounted = true
	}
	return script{host: host, container: p, mounted: mounted}, ""
}

// hasDirPrefixFold reports whether path is dir or inside dir. Each path
// element is compared without regard to case, as denied does.
func hasDirPrefixFold(path, dir string) bool {
	p := strings.Split(path, "/")
	d := strings.Split(dir, "/")
	if len(p) < len(d) {
		return false
	}
	for i := range d {
		if !strings.EqualFold(p[i], d[i]) {
			return false
		}
	}
	return true
}

// describe returns the command words that matter for a message: the first
// word, and the next one after an interpreter. A command with a broken
// quote is returned whole.
func describe(cmd string) string {
	w, rest, _, ok := nextWord(cmd)
	if !ok {
		return strings.TrimSpace(cmd)
	}
	if slices.Contains(interpreters, w) {
		if next, _, _, ok := nextWord(rest); ok && next != "" {
			return w + " " + next
		}
	}
	return w
}

// nextWord returns the first word of a shell command, the rest and the
// quote char of the word, or 0. A word may be in single or double quotes.
// ok is false for a quote that is not closed, a quote glued to other text,
// and a quote inside an unquoted word.
func nextWord(cmd string) (word, rest string, quote byte, ok bool) {
	cmd = strings.TrimLeft(cmd, " \t\n")
	if cmd != "" && (cmd[0] == '"' || cmd[0] == '\'') {
		end := strings.IndexByte(cmd[1:], cmd[0])
		if end < 0 {
			return "", "", 0, false
		}
		rest = cmd[end+2:]
		if rest != "" && !strings.ContainsRune(" \t\n", rune(rest[0])) {
			return "", "", 0, false
		}
		return cmd[1 : end+1], rest, cmd[0], true
	}
	word = cmd
	if i := strings.IndexAny(cmd, " \t\n"); i >= 0 {
		word, rest = cmd[:i], cmd[i:]
	}
	if strings.ContainsAny(word, `"'`) {
		return "", "", 0, false
	}
	return word, rest, 0, true
}

// expandPath resolves ~, $HOME and ${HOME} at the start of a word, as the
// shell does. The shell does not expand ~ inside quotes, and does not
// expand $HOME inside single quotes. It returns false for a word that is
// not an absolute path after that.
func expandPath(w string, quote byte, home string) (string, bool) {
	for _, pre := range []string{"~", "${HOME}", "$HOME"} {
		if rest, ok := strings.CutPrefix(w, pre); ok && (rest == "" || rest[0] == '/') {
			if quote != 0 && pre == "~" || quote == '\'' {
				return "", false
			}
			w = home + rest
			break
		}
	}
	if !strings.HasPrefix(w, "/") || strings.ContainsAny(w, "$`") {
		return "", false
	}
	return filepath.Clean(w), true
}

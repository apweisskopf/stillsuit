// Package miseglobal finds, reads and writes the host global mise tools.
//
// stillsuit passes only the [tools] table of the host global mise config
// to the containers. It reads the host file itself, with a TOML library,
// and runs no mise on the host. Find looks up the host mise dir, the host
// file and its lockfile from the host env and the home dir. Read parses
// the host file. Write puts the generated files into a session dir.
package miseglobal

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
)

// Names of the files in the host mise dir, in lookup order. This is the
// file mise config get -g reads.
var configNames = []string{"config.toml", "mise.toml", "config.local.toml"}

// selfTool is the tools key of stillsuit itself. It has no use in the
// containers.
const selfTool = "github:apweisskopf/stillsuit"

// Names of the generated dirs and files in the session dir.
const (
	// SessionDir is the dir for the session mount. It has no lockfile.
	SessionDir = "mise"
	// InstallDir is the dir for the install step mount. It also holds the
	// lockfile copy.
	InstallDir = "mise-install"
	// ConfigFile is the generated config in both dirs.
	ConfigFile = "config.toml"
	// LockFile is the name of the lockfile copy, whatever the host name.
	LockFile = "mise.lock"
)

// Files are the host global files.
type Files struct {
	// Dir is the host mise dir, absolute and clean. It may not exist.
	Dir string
	// Config is the host file as named. It is empty when there is none.
	Config string
	// ConfigTarget is the final target of Config when Config is a
	// symlink, else empty.
	ConfigTarget string
	// Lock is the host lockfile as named, next to Config. It is empty
	// without Config. The file may not exist.
	Lock string
	// LockTarget is the final target of Lock when Lock is a symlink that
	// is not broken, else empty.
	LockTarget string
}

// Refused returns the dirs that no project dir or added dir may overlap:
// the host mise dir and the dirs of the final targets of the host file
// and the host lockfile, when they are symlinks.
func (f Files) Refused() []string {
	var dirs []string
	if f.Dir != "" {
		dirs = append(dirs, f.Dir)
	}
	for _, t := range []string{f.ConfigTarget, f.LockTarget} {
		if t != "" {
			dirs = append(dirs, filepath.Dir(t))
		}
	}
	return dirs
}

// Find looks up the host global files. getenv reads the host env, nil
// counts as an empty env. home is the host home dir.
//
// The host mise dir is the dir of MISE_GLOBAL_CONFIG_FILE, else
// MISE_CONFIG_DIR, else $XDG_CONFIG_HOME/mise, else ~/.config/mise. An
// empty or relative value counts as unset. The host file is
// MISE_GLOBAL_CONFIG_FILE if set, else the first of configNames that
// exists in the host mise dir. A broken symlink counts as missing. A
// symlink loop, or a path that cannot be resolved for another reason, is
// an error that names the path.
func Find(getenv func(string) string, home string) (Files, error) {
	env := func(key string) string {
		if getenv == nil {
			return ""
		}
		v := getenv(key)
		if !filepath.IsAbs(v) {
			return ""
		}
		return filepath.Clean(v)
	}
	var f Files
	var candidates []string
	if file := env("MISE_GLOBAL_CONFIG_FILE"); file != "" {
		f.Dir = filepath.Dir(file)
		candidates = []string{file}
	} else {
		switch {
		case env("MISE_CONFIG_DIR") != "":
			f.Dir = env("MISE_CONFIG_DIR")
		case env("XDG_CONFIG_HOME") != "":
			f.Dir = filepath.Join(env("XDG_CONFIG_HOME"), "mise")
		default:
			f.Dir = filepath.Join(home, ".config", "mise")
		}
		for _, n := range configNames {
			candidates = append(candidates, filepath.Join(f.Dir, n))
		}
	}
	for _, c := range candidates {
		target, found, err := resolve(c)
		if err != nil {
			return Files{}, err
		}
		if found {
			f.Config = c
			if target != c {
				f.ConfigTarget = target
			}
			break
		}
	}
	if f.Config == "" {
		return f, nil
	}
	f.Lock = lockPath(f.Config)
	target, found, err := resolve(f.Lock)
	if err != nil {
		return Files{}, err
	}
	if found && target != f.Lock {
		f.LockTarget = target
	}
	return f, nil
}

// lockPath returns the lockfile of the host file config as named. mise
// lock -g writes mise.local.lock for a *.local.toml file, else mise.lock,
// next to the file, also when it is a symlink.
func lockPath(config string) string {
	name := "mise.lock"
	if strings.HasSuffix(filepath.Base(config), ".local.toml") {
		name = "mise.local.lock"
	}
	return filepath.Join(filepath.Dir(config), name)
}

// resolve follows a chain of symlinks at p to the end. found is false for
// a missing path and a broken symlink. target is p itself when p is not a
// symlink. A loop, or a path that cannot be resolved for another reason,
// is an error that names p.
func resolve(p string) (target string, found bool, err error) {
	fi, err := os.Lstat(p)
	if missing(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cannot resolve the mise global file %s: %w", p, err)
	}
	if fi.Mode()&fs.ModeSymlink == 0 {
		return p, true, nil
	}
	t, err := filepath.EvalSymlinks(p)
	if missing(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("cannot resolve the symlink %s: %w", p, err)
	}
	return t, true, nil
}

// missing reports whether err says that a path does not exist. A file
// where a dir is expected counts as missing too.
func missing(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// Global are the global tools read from the host.
type Global struct {
	// File is the host file the tools come from.
	File string
	// Tools is the [tools] table of the host file without stillsuit
	// itself. It is empty without global tools.
	Tools map[string]any
	// Lock holds the bytes of the host lockfile when HasLock is set.
	Lock    []byte
	HasLock bool
}

// Read reads the global tools from the host files f. It drops the entry of
// stillsuit itself, in any case of letters. A table with no other entry
// counts as empty.
//
// No host file, no [tools] table or an empty one give no global tools and
// no warning. A host file that cannot be read or parsed, or whose tools
// key is not a table, gives no global tools and a warning. The warning
// names the file and, for a parse error, the line. It never holds the
// error text of the TOML library, because that can quote the file.
//
// With global tools, Read also reads the host lockfile. A missing one, or
// a broken symlink, is no lockfile. One that exists but cannot be read is
// an error that names the file.
func Read(f Files) (g Global, warning string, err error) {
	if f.Config == "" {
		return Global{}, "", nil
	}
	data, err := os.ReadFile(f.Config)
	if err != nil {
		return Global{}, fmt.Sprintf("cannot read the mise global config %s, no global tools", f.Config), nil
	}
	var doc map[string]any
	if _, err := toml.Decode(string(data), &doc); err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) && pe.Position.Line > 0 {
			return Global{}, fmt.Sprintf("cannot parse the mise global config %s, line %d, no global tools", f.Config, pe.Position.Line), nil
		}
		return Global{}, fmt.Sprintf("cannot parse the mise global config %s, no global tools", f.Config), nil
	}
	raw, ok := doc["tools"]
	if !ok {
		return Global{}, "", nil
	}
	tools, ok := raw.(map[string]any)
	if !ok {
		return Global{}, fmt.Sprintf("the tools key of the mise global config %s is not a table, no global tools", f.Config), nil
	}
	maps.DeleteFunc(tools, func(name string, _ any) bool { return strings.EqualFold(name, selfTool) })
	if len(tools) == 0 {
		return Global{}, "", nil
	}
	g = Global{File: f.Config, Tools: tools}
	if f.Lock == "" {
		return g, "", nil
	}
	lock, err := os.ReadFile(f.Lock)
	if missing(err) {
		return g, "", nil
	}
	if err != nil {
		return Global{}, "", fmt.Errorf("cannot read the mise global lockfile %s: %w", f.Lock, err)
	}
	g.Lock, g.HasLock = lock, true
	return g, "", nil
}

// Write puts the generated files for g into dir, the session dir:
//   - mise/config.toml with one [tools] table, for the session
//   - mise-install/config.toml, the same file, and mise-install/mise.lock,
//     a copy of the host lockfile if there is one, for the install step
//
// The dirs get mode 0700 and the files 0600. Without global tools Write
// writes nothing. An error names the file or dir that failed.
func Write(dir string, g Global) error {
	if len(g.Tools) == 0 {
		return nil
	}
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(map[string]any{"tools": g.Tools}); err != nil {
		return fmt.Errorf("write %s: cannot encode the global tools", filepath.Join(dir, SessionDir, ConfigFile))
	}
	config := buf.Bytes()
	type file struct {
		dir, name string
		data      []byte
	}
	files := []file{
		{SessionDir, ConfigFile, config},
		{InstallDir, ConfigFile, config},
	}
	if g.HasLock {
		files = append(files, file{InstallDir, LockFile, g.Lock})
	}
	for _, f := range files {
		d := filepath.Join(dir, f.dir)
		if err := makeDir(d); err != nil {
			return fmt.Errorf("write: %w", err)
		}
		p := filepath.Join(d, f.name)
		if err := writeFile(p, f.data); err != nil {
			return fmt.Errorf("write: %w", err)
		}
	}
	return nil
}

// makeDir creates d with mode 0700. MkdirAll alone keeps the mode of a
// dir that already exists.
func makeDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	return os.Chmod(d, 0o700)
}

func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

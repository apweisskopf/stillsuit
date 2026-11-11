package currentrepo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"stillsuit/internal/config"
)

// File names in the pins dir, ~/.config/stillsuit.
const (
	pinsName     = "pins.json"
	pinsLockName = "pins.lock"
)

// pinsLockWait is how long a write waits for the lock. pinsLockPoll is the
// pause between two tries. Tests shorten them.
var (
	pinsLockWait = 10 * time.Second
	pinsLockPoll = 50 * time.Millisecond
)

var errLockTimeout = errors.New("timed out")

// pinsReadRepo is Read. Tests replace it.
var pinsReadRepo = Read

// Pins is the pins file. It records the remotes of each dir at its first
// start, so a later start can tell when the agent changed a remote. See
// "Pins" in docs/spec/current-repo.md.
//
// Use it in two steps:
//
//  1. Check in the preflight, before any side effect. It reads the remotes
//     and compares them with the entry of the dir.
//  2. Start.Write right after the preflight. On a first start it adds the
//     entry and returns the lines to print.
type Pins struct {
	// Dir holds pins.json and pins.lock, ~/.config/stillsuit. --config does
	// not change it.
	Dir string
	// Home is the home dir. Messages name the files with "~" for it.
	Home string
	// Warn gets the warning about a loose file or dir mode.
	Warn io.Writer
	// Now is the clock for pinned_at. Default time.Now.
	Now func() time.Time
}

// entry is the entry of one dir in the pins file.
type entry struct {
	PinnedAt string `json:"pinned_at"`
	// Remotes maps the remote name, as git has it, to its URLs without user
	// and password.
	Remotes map[string][]string `json:"remotes"`
}

type pinsDoc struct {
	Dirs map[string]entry `json:"dirs"`
}

// Start is the result of Check.
type Start struct {
	// Read is false when no level can grant anything. Then the pins file was
	// not read. Git runs only when HintLevel is true.
	Read bool
	// Repo is what git reported. It is zero when git did not run or failed.
	// Grants takes Repo.Remotes.
	Repo Repo
	// GitErr is ErrGitMissing or a *GitError. The start goes on with no
	// default grant and nothing is pinned. The caller prints one line.
	GitErr error

	pins Pins
	key  string
	cfg  config.Config
	// pending is the entry to write on a first start, else nil.
	pending *entry
}

// AnyLevel tells whether a level in cfg can grant something. The GitLab
// levels count only with a gitlab section.
func AnyLevel(cfg config.Config) bool {
	can := func(l config.ForgeLevels) bool {
		return Level(l, originRemote) != config.LevelNo || Level(l, "") != config.LevelNo
	}
	return can(cfg.CurrentRepo.GitHub) || (cfg.GitLab != nil && can(cfg.CurrentRepo.GitLab))
}

// HintLevel tells whether the GitLab hint can show: there is no gitlab
// section and a GitLab level is not "no".
func HintLevel(cfg config.Config) bool {
	l := cfg.CurrentRepo.GitLab
	return cfg.GitLab == nil && (Level(l, originRemote) != config.LevelNo || Level(l, "") != config.LevelNo)
}

// Check reads the remotes of dir with the host git and compares them with
// the entry of dir in the pins file. dir is the current dir with symlinks
// resolved. It is also the key of the entry.
//
// It returns an error only when the start must fail: dir, a remote name or
// a remote URL is not valid UTF-8, the pins file is unreadable or has another shape, or
// a remote changed (*ChangedError). It writes nothing, apart from fixing a
// loose file or dir mode.
func (p Pins) Check(ctx context.Context, dir string, cfg config.Config) (*Start, error) {
	s := &Start{pins: p, key: dir, cfg: cfg}
	if !AnyLevel(cfg) {
		// No default grant, so no pins and no warning. The remotes are read
		// for the hint only, so without the container view of the SSH
		// check. An error gives no hint.
		if HintLevel(cfg) {
			if repo, err := pinsReadRepo(ctx, dir, cfg.GitLab, false); err == nil {
				s.Repo = repo
			}
		}
		return s, nil
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("pins: the dir %s is not an absolute path", escapeBytes(dir))
	}
	// JSON cannot hold bytes that are not valid UTF-8. encoding/json would
	// replace them, so the stored key or name would never match again.
	if !utf8.ValidString(dir) {
		return nil, fmt.Errorf("pins: the dir %s is not valid UTF-8, so it cannot be pinned. Rename it or start from another dir", escapeBytes(dir))
	}
	s.Read = true
	repo, err := pinsReadRepo(ctx, dir, cfg.GitLab, true)
	var ge *GitError
	if errors.Is(err, ErrGitMissing) || errors.As(err, &ge) {
		s.GitErr = err
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	for _, r := range repo.Remotes {
		if !utf8.ValidString(r.Name) {
			return nil, fmt.Errorf("pins: the remote %s of %s is not valid UTF-8, so it cannot be pinned. Rename it with `git remote rename` or start from another dir", EscapeName(r.Name), escapeBytes(dir))
		}
		for _, u := range r.URLs {
			if !utf8.ValidString(u) {
				return nil, fmt.Errorf("pins: the remote %s of %s has the URL %s, which is not valid UTF-8, so it cannot be pinned. Fix the URL with `git remote set-url` or start from another dir", EscapeName(r.Name), escapeBytes(dir), EscapeURL(StripURL(u)))
			}
		}
	}
	s.Repo = repo

	dirs, err := p.load()
	if err != nil {
		return nil, err
	}
	if e, ok := dirs[dir]; ok {
		if err := p.compare(dir, e, repo.Remotes, cfg); err != nil {
			return nil, err
		}
		return s, nil
	}
	s.pending = newEntry(repo.Remotes)
	return s, nil
}

// FirstStart tells whether Write will try to add an entry.
func (s *Start) FirstStart() bool { return s.pending != nil }

// Write adds the entry of a first start to the pins file and returns the
// lines to print, each with the "stillsuit: " prefix. It does nothing when
// Check found an entry, git did not run or git failed.
//
// It takes the lock, reads the file again, adds the entry and renames a temp
// file over the old one. When another start added an entry for the dir in
// the meantime, Write does not write. It compares with that entry instead
// and returns a *ChangedError on a mismatch.
func (s *Start) Write() ([]string, error) {
	if s.pending == nil {
		return nil, nil
	}
	p := s.pins
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("pins: %w", err)
	}
	lockPath := filepath.Join(p.Dir, pinsLockName)
	lock, err := lockPins(lockPath)
	if errors.Is(err, errLockTimeout) {
		return nil, fmt.Errorf("pins: waited %s for the lock %s, another stillsuit start holds it", pinsLockWait, p.tilde(lockPath))
	}
	if err != nil {
		return nil, fmt.Errorf("pins: lock %s: %w", p.tilde(lockPath), unwrapPath(err))
	}
	if lock != nil {
		defer lock.Close()
	}

	dirs, err := p.load()
	if err != nil {
		return nil, err
	}
	if e, ok := dirs[s.key]; ok {
		if err := p.compare(s.key, e, s.Repo.Remotes, s.cfg); err != nil {
			return nil, err
		}
		return nil, nil
	}
	e := *s.pending
	e.PinnedAt = p.now().UTC().Format(time.RFC3339)
	dirs[s.key] = e
	if err := p.save(dirs); err != nil {
		return nil, err
	}
	return p.pinnedLines(s.key, s.Repo.Remotes), nil
}

// newEntry makes the entry for the remotes, without user and password in
// the URLs. A remote with no URL gets an empty list.
func newEntry(remotes []Remote) *entry {
	e := &entry{Remotes: map[string][]string{}}
	for _, r := range remotes {
		urls := []string{}
		seen := map[string]bool{}
		for _, u := range r.URLs {
			su := StripURL(u)
			if !seen[su] {
				seen[su] = true
				urls = append(urls, su)
			}
		}
		e.Remotes[r.Name] = urls
	}
	return e
}

// pinnedLines are the lines of a first start: one line that names the file,
// then one line per remote URL. A remote with no URL gets a line with its
// name only.
func (p Pins) pinnedLines(dir string, remotes []Remote) []string {
	file := p.tilde(filepath.Join(p.Dir, pinsName))
	if len(remotes) == 0 {
		return []string{fmt.Sprintf("stillsuit: pinned %s with no remotes in %s", escapeBytes(dir), file)}
	}
	lines := []string{fmt.Sprintf("stillsuit: pinned the remotes of %s in %s", escapeBytes(dir), file)}
	e := newEntry(remotes)
	for _, r := range remotes {
		urls := e.Remotes[r.Name]
		if len(urls) == 0 {
			lines = append(lines, "stillsuit:   "+EscapeName(r.Name))
		}
		for _, u := range urls {
			lines = append(lines, "stillsuit:   "+EscapeName(r.Name)+" "+EscapeURL(u))
		}
	}
	return lines
}

// mismatch is one remote URL that failed the check.
type mismatch struct {
	remote string
	url    string
	// pinned are the pinned URLs of the remote. nil means the remote is not
	// in the entry.
	pinned []string
}

// ChangedError means a remote that gets a default grant changed since the
// dir was pinned. Error is the message for the developer, with every
// failing remote.
type ChangedError struct {
	Dir  string
	file string
	bad  []mismatch
}

func (e *ChangedError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the remotes of %s changed since they were pinned\n", escapeBytes(e.Dir))
	for _, m := range e.bad {
		fmt.Fprintf(&b, "  remote %s: %s, ", EscapeName(m.remote), EscapeURL(StripURL(m.url)))
		switch {
		case m.pinned == nil:
			b.WriteString("not pinned\n")
		case len(m.pinned) == 0:
			b.WriteString("pinned with no URL\n")
		default:
			out := make([]string, len(m.pinned))
			for i, u := range m.pinned {
				out[i] = EscapeURL(StripURL(u))
			}
			fmt.Fprintf(&b, "pinned: %s\n", strings.Join(out, ", "))
		}
	}
	b.WriteString("The agent can edit .git/config. Check the remotes with `git remote -v`.\n")
	fmt.Fprintf(&b, "If the change is yours, delete the entry %s from %s and start again.", jsonKey(e.Dir), e.file)
	return b.String()
}

// jsonKey writes the dir as the JSON string that names its entry. It is
// what json.Marshal writes, with each rune outside printable ASCII as
// \uXXXX, so the output is safe and still the same JSON key.
func jsonKey(dir string) string {
	b, _ := json.Marshal(dir)
	var out strings.Builder
	for _, r := range string(b) {
		switch {
		case r >= ' ' && r <= '~':
			out.WriteRune(r)
		case r > 0xffff:
			r1, r2 := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, r1, r2)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.String()
}

// compare checks each remote URL that gets a default grant against the
// entry: a URL on a forge, of a remote whose level is read or write. It
// passes when the entry has the same remote name with a URL for the same
// repo. Both sides are parsed with cfg. Remotes with level "no", on other
// hosts or missing now never fail.
func (p Pins) compare(dir string, e entry, remotes []Remote, cfg config.Config) error {
	var bad []mismatch
	for _, r := range remotes {
		for _, u := range r.URLs {
			fr, err := ParseURL(u, cfg.GitLab)
			if err != nil || Level(ForgeLevels(cfg, fr.Forge), r.Name) == config.LevelNo {
				continue
			}
			pinned, ok := e.Remotes[r.Name]
			if !ok {
				bad = append(bad, mismatch{remote: r.Name, url: u})
				continue
			}
			if !holdsRepo(pinned, fr, cfg) {
				if pinned == nil {
					pinned = []string{}
				}
				bad = append(bad, mismatch{remote: r.Name, url: u, pinned: pinned})
			}
		}
	}
	if bad == nil {
		return nil
	}
	return &ChangedError{Dir: dir, file: p.tilde(filepath.Join(p.Dir, pinsName)), bad: bad}
}

// holdsRepo tells whether one of the pinned URLs points at repo. A pinned
// URL that does not parse never matches.
func holdsRepo(pinned []string, repo ForgeRepo, cfg config.Config) bool {
	for _, u := range pinned {
		fr, err := ParseURL(u, cfg.GitLab)
		if err == nil && fr.Key() == repo.Key() {
			return true
		}
	}
	return false
}

// load reads the pins file strictly. A missing file means no entries. It
// first tightens a loose file or dir mode, with a warning.
func (p Pins) load() (map[string]entry, error) {
	path := filepath.Join(p.Dir, pinsName)
	p.fixModes(path)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]entry{}, nil
	}
	file := p.tilde(path)
	if err != nil {
		return nil, fmt.Errorf("pins file %s cannot be read: %v. Fix or delete it", file, unwrapPath(err))
	}
	dirs, err := parsePins(b)
	if err != nil {
		return nil, fmt.Errorf("pins file %s %v. Fix or delete it", file, err)
	}
	return dirs, nil
}

// parsePins reads the file strictly. Each shape other than the one in the
// spec is an error.
func parsePins(b []byte) (map[string]entry, error) {
	if !json.Valid(b) {
		var v any
		err := json.Unmarshal(b, &v)
		return nil, fmt.Errorf("is not valid JSON: %v", err)
	}
	top, ok := object(b)
	if !ok {
		return nil, errors.New("has another shape: the top level is not an object")
	}
	dirs := map[string]entry{}
	for k := range top {
		if k != "dirs" {
			return nil, fmt.Errorf("has another shape: the top level has the key %q", k)
		}
	}
	raw, ok := top["dirs"]
	if !ok {
		return dirs, nil
	}
	rawDirs, ok := object(raw)
	if !ok {
		return nil, errors.New("has another shape: dirs is not an object")
	}
	for dir, rawEntry := range rawDirs {
		if !filepath.IsAbs(dir) {
			return nil, fmt.Errorf("has another shape: the entry key %q is not an absolute path", dir)
		}
		e, err := parseEntry(rawEntry)
		if err != nil {
			return nil, fmt.Errorf("has another shape: the entry %q %v", dir, err)
		}
		dirs[dir] = e
	}
	return dirs, nil
}

func parseEntry(raw json.RawMessage) (entry, error) {
	fields, ok := object(raw)
	if !ok {
		return entry{}, errors.New("is not an object")
	}
	for k := range fields {
		if k != "pinned_at" && k != "remotes" {
			return entry{}, fmt.Errorf("has the key %q", k)
		}
	}
	rawAt, ok := fields["pinned_at"]
	if !ok {
		return entry{}, errors.New("misses pinned_at")
	}
	rawRemotes, ok := fields["remotes"]
	if !ok {
		return entry{}, errors.New("misses remotes")
	}
	var e entry
	if !isString(rawAt) || json.Unmarshal(rawAt, &e.PinnedAt) != nil {
		return entry{}, errors.New("has a pinned_at that is not a string")
	}
	remotes, ok := object(rawRemotes)
	if !ok {
		return entry{}, errors.New("has remotes that is not an object of lists of strings")
	}
	e.Remotes = map[string][]string{}
	for name, rawList := range remotes {
		var items []json.RawMessage
		if !startsWith(rawList, '[') || json.Unmarshal(rawList, &items) != nil {
			return entry{}, errors.New("has remotes that is not an object of lists of strings")
		}
		urls := make([]string, 0, len(items))
		for _, it := range items {
			var u string
			if !isString(it) || json.Unmarshal(it, &u) != nil {
				return entry{}, errors.New("has remotes that is not an object of lists of strings")
			}
			urls = append(urls, u)
		}
		e.Remotes[name] = urls
	}
	return e, nil
}

// object decodes a JSON object into its raw members. null is not an object.
func object(b []byte) (map[string]json.RawMessage, bool) {
	if !startsWith(b, '{') {
		return nil, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil {
		return nil, false
	}
	return m, true
}

func isString(b []byte) bool { return startsWith(b, '"') }

func startsWith(b []byte, c byte) bool {
	b = bytes.TrimLeft(b, " \t\r\n")
	return len(b) > 0 && b[0] == c
}

// save writes the file through a temp file in the same dir and a rename. A
// reader never sees half a file. The temp file has mode 0600 from the start.
func (p Pins) save(dirs map[string]entry) error {
	b, err := json.MarshalIndent(pinsDoc{Dirs: dirs}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(p.Dir, pinsName+"-*.tmp")
	if err != nil {
		return fmt.Errorf("pins: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("pins: writing %s: %w", p.tilde(tmp), errors.Join(werr, serr, cerr))
	}
	if err := os.Rename(tmp, filepath.Join(p.Dir, pinsName)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("pins: %w", err)
	}
	return nil
}

// fixModes tightens the pins file to 0600 and its dir to 0700 if they are
// looser, and warns. Errors are ignored, the read that follows reports them.
func (p Pins) fixModes(path string) {
	for _, f := range []struct {
		path string
		mode os.FileMode
	}{{path, 0o600}, {p.Dir, 0o700}} {
		fi, err := os.Stat(f.path)
		if err != nil || fi.Mode().Perm()&^f.mode == 0 {
			continue
		}
		if os.Chmod(f.path, f.mode) == nil && p.Warn != nil {
			fmt.Fprintf(p.Warn, "warning: %s had mode %04o, changed to %04o\n", p.tilde(f.path), fi.Mode().Perm(), f.mode)
		}
	}
}

func (p Pins) now() time.Time {
	if p.Now == nil {
		return time.Now()
	}
	return p.Now()
}

// tilde writes path with "~" for the home dir.
func (p Pins) tilde(path string) string { return Tilde(path, p.Home) }

// Tilde writes path with "~" for the home dir. An empty home leaves path as
// it is.
func Tilde(path, home string) string {
	if home == "" {
		return path
	}
	home = strings.TrimSuffix(home, string(filepath.Separator))
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}

// unwrapPath drops the path from an *os.PathError, as messages name the
// file with "~" themselves.
func unwrapPath(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

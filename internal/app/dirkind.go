package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"stillsuit/internal/container"
	"stillsuit/internal/control"
	"stillsuit/internal/currentrepo"
	"stillsuit/internal/dirmount"
	"stillsuit/internal/miseglobal"
)

// Roles of a dir in the list.
const (
	// DirProject is the project dir.
	DirProject = "project"
	// DirAdded is a dir from --add-dir.
	DirAdded = "added"
)

// containerCheckTimeout is the time the container check of a dir command
// has. With the helper run and the helper copy it keeps a dir command
// below the 30 seconds of the control channel.
const containerCheckTimeout = 5 * time.Second

// dirMode is the mode of every dir. All dirs are mounted read-write.
const dirMode = "rw"

// DirItem is one line of the dir list.
type DirItem struct {
	// Path is the dir with the home dir written as ~, already escaped.
	Path string `json:"path"`
	Mode string `json:"mode"`
	// Role is DirProject or DirAdded.
	Role string `json:"role"`
	// Abs is the resolved path as it is on the host, not escaped. The
	// remove menu sends it back, so a path with odd characters still matches.
	Abs string `json:"abs"`
}

// DirAddArgs is the payload of add dir. Paths are resolved, absolute paths.
type DirAddArgs struct {
	Paths []string `json:"paths"`
}

// DirRemoveArgs is the payload of remove dir. Paths are absolute. A path
// that no longer exists on the host is as written.
type DirRemoveArgs struct {
	Paths []string `json:"paths"`
}

// Outcomes of one dir of add dir.
const (
	// DirOutcomeMounted is a dir that got a mount.
	DirOutcomeMounted = "mounted"
	// DirOutcomeSame is a dir equal to the project dir or an added dir.
	DirOutcomeSame = "same"
	// DirOutcomeCovered is a dir inside the project dir or a dir with a
	// mount of its own. DirAddItem.By names that dir.
	DirOutcomeCovered = "covered"
)

// DirAddItem is the answer for one path of add dir.
type DirAddItem struct {
	// Path is the dir with the home dir written as ~, already escaped.
	Path string `json:"path"`
	// Abs is the resolved path for the claude hint, not escaped.
	Abs     string `json:"abs"`
	Outcome string `json:"outcome"`
	// By is the outer dir of DirOutcomeCovered, written like Path.
	By string `json:"by,omitempty"`
	// Hint says whether the command prints the claude hint. It is false for
	// the project dir.
	Hint bool `json:"hint"`
}

// DirAddResult is the result of add dir, one item per path in the given
// order.
type DirAddResult struct {
	Dirs []DirAddItem `json:"dirs"`
}

// DirRemoveItem is the answer for one path of remove dir.
type DirRemoveItem struct {
	// Path is the dir with the home dir written as ~, already escaped.
	Path string `json:"path"`
	// Gone says that the mount was gone already and the dir only lost its
	// line.
	Gone bool `json:"gone,omitempty"`
	// Dropped are the dirs from --add-dir with no mount of their own that
	// lost their line with this dir, written like Path.
	Dropped []string `json:"dropped,omitempty"`
}

// DirRemoveResult is the result of remove dir, one item per path in the
// order removed.
type DirRemoveResult struct {
	Dirs []DirRemoveItem `json:"dirs"`
}

// dirEntry is one dir the session knows: the project dir, a dir from
// --add-dir or a dir added during the session. The order of the entries
// is the order of the list and of the mounts, so a later entry with a
// mount lies on top of an earlier one.
type dirEntry struct {
	// path is the resolved absolute host path, also the path in the
	// container.
	path string
	// role is DirProject or DirAdded.
	role string
	// start says that the dir is the project dir or from --add-dir.
	start bool
	// line says that the dir has a line in the list. Only a dir from
	// --add-dir that equals the project dir has none.
	line bool
	// mount says that the dir has a mount of its own.
	mount bool
	// mountID is the unique mount id from the record or the attach. It is
	// 0 when the session does not know it.
	mountID uint64
}

// States of the start record.
type recordState int

const (
	// recordPending: the record has not run yet or still runs.
	recordPending recordState = iota
	// recordDone: the session has the mount namespace.
	recordDone
	// recordFailed: the record failed. The session cannot change dirs.
	recordFailed
	// recordRootful: podman runs rootful, the record did not run.
	recordRootful
)

// dirKindConfig is the input of newDirKind.
type dirKindConfig struct {
	// Project is the resolved project dir.
	Project string
	Home    string
	// ConfigDir is refused like at start.
	ConfigDir string
	// Getenv reads the host env for the mise global dirs, which are
	// refused like at start. Nil counts as an empty env.
	Getenv func(string) string
	// Added are the planned dirs from --add-dir, see planAddedDirs.
	Added []AddedDir
	// Container returns the name of the container while it runs, and an
	// error otherwise. Nil means it never runs.
	Container func(ctx context.Context) (string, error)
	Platform  dirPlatform
	// Log is the session log.
	Log io.Writer
}

// dirKind is the session side of the dir kind. It holds the dirs of the
// session and changes the mounts of the running container through the dir
// mount helper.
type dirKind struct {
	cfg dirKindConfig

	mu      sync.Mutex
	entries []dirEntry
	state   recordState
	pid     int
	mntNS   uint64
	// runner runs the dir mount helper, after a record that worked. On
	// macOS the record makes it for the machine it read.
	runner dirmount.Runner
	// shares are the machine shares from the record. sharesErr is the
	// failed read of them, which fails the record. Only on macOS.
	shares    []string
	sharesErr error
	// missingCall names the call the kernel lacks, after a failed record.
	missingCall string
	// recordErr is the error of a failed record.
	recordErr error
	// recordDone is closed when the record step ends.
	recordDone chan struct{}
}

// newDirKind returns the dir kind for the project dir and the planned added
// dirs. The project dir comes first. An added dir that equals the project
// dir has no line, planAddedDirs marks it with no claude arg. A dir inside
// the project dir or inside another added dir has a line.
func newDirKind(cfg dirKindConfig) *dirKind {
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	projectMount := true
	for _, d := range cfg.Added {
		if d.Mount && isInside(cfg.Project, d.Path) {
			projectMount = false
		}
	}
	k := &dirKind{cfg: cfg, recordDone: make(chan struct{})}
	k.entries = append(k.entries, dirEntry{path: cfg.Project, role: DirProject, start: true, line: true, mount: projectMount})
	for _, d := range cfg.Added {
		if d.ClaudeArg {
			k.entries = append(k.entries, dirEntry{path: d.Path, role: DirAdded, start: true, line: true, mount: d.Mount})
		}
	}
	return k
}

func (k *dirKind) logf(format string, args ...any) {
	fmt.Fprintf(k.cfg.Log, "control: "+format+"\n", args...)
}

// show writes a path for the command: ~ for the home dir, escaped.
func (k *dirKind) show(p string) string {
	return currentrepo.EscapePath(currentrepo.Tilde(p, k.cfg.Home))
}

// logPath writes a path for the log: absolute, escaped.
func logPath(p string) string { return currentrepo.EscapePath(p) }

func logPaths(ps []string) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = logPath(p)
	}
	return strings.Join(out, " ")
}

// record is start step 18. It waits until the container runs, then asks
// podman for the rootless mode and runs the helper once. It records the
// mount namespace of the container and the mount id of each start dir
// with a mount of its own. On macOS it first reads the machine and its
// shares, once for the session, and makes the runner for that machine. A
// change of the shares needs a restart of the machine,
// which ends the container too. A failure goes to the session log only.
// ctx ends when the container ends.
func (k *dirKind) record(ctx context.Context, name string) {
	defer close(k.recordDone)
	p := k.cfg.Platform
	if !p.builtIn() {
		fmt.Fprintf(k.cfg.Log, "dir record: skipped, the dir mount helper is not built in\n")
		return
	}
	pid, err := k.waitPid(ctx, name)
	if ctx.Err() != nil {
		k.recordCancelled()
		return
	}
	if err != nil {
		k.recordFail(err, "")
		return
	}
	rootless, err := p.rootless(ctx)
	if ctx.Err() != nil {
		k.recordCancelled()
		return
	}
	if err != nil {
		k.recordFail(err, "")
		return
	}
	if !rootless {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.state = recordRootful
		fmt.Fprintf(k.cfg.Log, "dir record: skipped, podman runs rootful\n")
		return
	}
	// Without the shares the helper cannot check its copy in the machine,
	// so a failed read fails the record.
	runner := p.runner
	var shares []string
	if p.machine != nil {
		shares, runner, err = p.machine(ctx)
		if ctx.Err() != nil {
			k.recordCancelled()
			return
		}
		if err != nil {
			k.mu.Lock()
			k.sharesErr = err
			k.mu.Unlock()
			k.recordFail(err, "")
			return
		}
	}
	k.mu.Lock()
	var items []dirmount.Item
	for _, e := range k.entries {
		if e.mount {
			items = append(items, dirmount.Item{Path: e.path})
		}
	}
	k.mu.Unlock()
	res, err := runner.Run(ctx, dirmount.Request{Op: dirmount.OpRecord, Pid: pid, Items: items})
	if ctx.Err() != nil {
		k.recordCancelled()
		return
	}
	if err != nil {
		k.recordFail(err, "")
		return
	}
	if res.Err != "" {
		k.recordFail(errors.New(res.Err), res.MissingCall)
		return
	}
	if res.MntNS == 0 || len(res.Items) != len(items) {
		k.recordFail(errors.New("the dir mount helper gave no mount namespace"), "")
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.state, k.pid, k.mntNS = recordDone, pid, res.MntNS
	k.runner, k.shares = runner, shares
	fmt.Fprintf(k.cfg.Log, "dir record: pid=%d mnt_ns=%d\n", pid, res.MntNS)
	for _, it := range res.Items {
		i := k.find(it.Path)
		if i < 0 || !k.entries[i].mount {
			continue
		}
		if it.State == dirmount.StateRecorded && it.MountID != 0 && it.Err == "" {
			k.entries[i].mountID = it.MountID
			fmt.Fprintf(k.cfg.Log, "dir record: %s mount=%d\n", logPath(it.Path), it.MountID)
		} else {
			fmt.Fprintf(k.cfg.Log, "dir record: %s no mount id: %s\n", logPath(it.Path), oneLine(it.Err))
		}
	}
}

// pidTries is the number of podman errors in a row that fail the wait for
// the pid. A single error can be a hiccup of podman.
const pidTries = 5

// waitPid asks podman for the pid of the container until it runs. It
// retries a podman error, and fails only on pidTries errors in a row.
func (k *dirKind) waitPid(ctx context.Context, name string) (int, error) {
	poll := k.cfg.Platform.poll
	if poll <= 0 {
		poll = 200 * time.Millisecond
	}
	errs := 0
	for {
		pid, err := k.cfg.Platform.pid(ctx, name)
		switch {
		case err == nil && pid > 0:
			return pid, nil
		case err == nil:
			errs = 0
		default:
			errs++
			if errs >= pidTries {
				return 0, err
			}
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// recordCancelled logs a record that the end of the container cut off.
func (k *dirKind) recordCancelled() {
	k.mu.Lock()
	defer k.mu.Unlock()
	fmt.Fprintf(k.cfg.Log, "dir record: cancelled, the container ended\n")
}

// recordFail sets the state and writes the log line under mu, so the line
// comes before the fail line of any add or remove that sees the state.
func (k *dirKind) recordFail(err error, missingCall string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.state, k.missingCall, k.recordErr = recordFailed, missingCall, err
	fmt.Fprintf(k.cfg.Log, "dir record: failed: %s\n", oneLine(err.Error()))
}

// oneLine folds the text of the helper into one line and writes control
// characters as \xNN. The text can hold a path that the agent controls.
func oneLine(s string) string {
	if s == "" {
		return "no reason given"
	}
	var b strings.Builder
	for _, r := range strings.Join(strings.Fields(s), " ") {
		if unicode.IsControl(r) {
			fmt.Fprintf(&b, `\x%02x`, r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// find returns the index of the entry with exactly this path, or -1.
func (k *dirKind) find(p string) int {
	for i, e := range k.entries {
		if e.path == p {
			return i
		}
	}
	return -1
}

// missingCallError is the message for a kernel without the calls.
func missingCallError(call string) error {
	return control.FailedError("the kernel lacks the call %s. Changing dirs in a running session needs Linux 6.8 or later", call)
}

// helperFail returns the fail reason for the log and the error for an error
// of the runner. timeoutHint follows the message of a helper timeout. In all
// other cases the helper did not run or failed as a whole, so nothing
// changed.
func helperFail(err error, timeoutHint string) (string, error) {
	// The error can hold the stderr of the helper.
	msg := oneLine(err.Error())
	switch {
	case errors.Is(err, dirmount.ErrTimeout):
		return "helper-timeout", control.FailedError("%s. %s", msg, timeoutHint)
	case errors.Is(err, dirmount.ErrNotBuiltIn):
		return "no-helper", control.FailedError("%s, so this session cannot change dirs", msg)
	case errors.Is(err, dirmount.ErrCopyTimeout):
		return "helper-copy-timeout", control.FailedError("%s. Nothing changed. Try again", msg)
	case errors.Is(err, dirmount.ErrCopy):
		return "helper-copy", control.FailedError("%s. Nothing changed", msg)
	case errors.Is(err, dirmount.ErrShared):
		return "helper-shared", control.FailedError("%s. Nothing changed", msg)
	}
	return "helper", control.FailedError("%s", msg)
}

// ready checks that the session can change dirs now. It returns the fail
// reason for the log and the error. The caller holds mu.
func (k *dirKind) ready(ctx context.Context) (string, error) {
	if !k.cfg.Platform.builtIn() {
		return helperFail(dirmount.ErrNotBuiltIn, "")
	}
	if k.cfg.Container == nil {
		return "no-container", control.FailedError("the container does not run")
	}
	cctx, cancel := context.WithTimeout(ctx, containerCheckTimeout)
	defer cancel()
	if _, err := k.cfg.Container(cctx); err != nil {
		return "no-container", control.FailedError("%v", err)
	}
	switch k.state {
	case recordPending:
		return "starting", control.FailedError("the session is starting, try again in a moment")
	case recordRootful:
		return "rootful", control.FailedError("a running session can change dirs only with rootless podman. Start a new session with --add-dir")
	case recordFailed:
		if k.missingCall != "" {
			return "missing-call", missingCallError(k.missingCall)
		}
		if k.sharesErr != nil {
			return "machine-config", control.FailedError("%v", k.sharesErr)
		}
		if errors.Is(k.recordErr, dirmount.ErrNotBuiltIn) || errors.Is(k.recordErr, dirmount.ErrShared) {
			return helperFail(k.recordErr, "")
		}
		return "no-record", control.FailedError("this session could not record the mounts of its container, see the session log. Start a new session to change dirs")
	}
	return "", nil
}

func parseDirPaths(args json.RawMessage, op string) ([]string, error) {
	var a DirAddArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, control.UsageError("bad %s dir payload", op)
	}
	if len(a.Paths) == 0 {
		return nil, control.UsageError("%s dir needs a PATH", op)
	}
	for _, p := range a.Paths {
		if p == "" || !strings.HasPrefix(p, "/") || filepath.Clean(p) != p || strings.ContainsRune(p, 0) {
			return nil, control.UsageError("%s dir: %q is not a clean absolute path", op, p)
		}
	}
	return a.Paths, nil
}

// innermost returns the innermost dir of cands that strictly contains p.
func innermost(p string, cands []string) (string, bool) {
	best, found := "", false
	for _, c := range cands {
		if _, inside := relate(p, c); inside && (!found || len(c) > len(best)) {
			best, found = c, true
		}
	}
	return best, found
}

// Add mounts the dirs into the running container. All paths pass the
// checks, or nothing changes. A dir the session has already, or one that a
// mount covers, needs no change.
func (k *dirKind) Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	paths, err := parseDirPaths(args, control.OpAdd)
	if err != nil {
		k.logf("fail add dir reason=bad-request")
		return nil, err
	}
	fail := func(reason string, err error) (json.RawMessage, error) {
		k.logf("fail add dir %s reason=%s", logPaths(paths), reason)
		return nil, err
	}
	if reason, err := k.ready(ctx); err != nil {
		return fail(reason, err)
	}

	// The checks of the start, on every path. The storage dir check needs
	// podman, as in the preflight.
	var storage []string
	if k.cfg.Platform.storage != nil {
		s, err := k.cfg.Platform.storage(ctx)
		if err != nil {
			return fail("storage-dir", control.FailedError("podman is not usable, is the podman machine or service running? %s", oneLine(err.Error())))
		}
		storage = s
	}
	// The mise global files are found again, as they may have changed
	// since the start.
	miseFiles, err := miseglobal.Find(k.cfg.Getenv, k.cfg.Home)
	if err != nil {
		return fail("mise-global", control.FailedError("%v", err))
	}
	for _, p := range paths {
		reason := refusedReason(p, k.cfg.Home, k.cfg.ConfigDir, miseFiles.Refused())
		if reason == "" {
			reason = storageReason(p, storage)
		}
		if reason != "" {
			return fail("refused", control.UsageError("refusing add dir %s, %s", p, reason))
		}
		if err := container.CheckPath(p); err != nil {
			return fail("bad-path", control.FailedError("%v", err))
		}
	}

	// The overlaps, with the dirs of the session and the earlier paths of
	// this command.
	outers := []string{k.entries[0].path}
	for _, e := range k.entries {
		if e.mount && e.role != DirProject {
			outers = append(outers, e.path)
		}
	}
	var res DirAddResult
	var plain, byOf []string
	var toMount []string
	for _, p := range paths {
		item := DirAddItem{Path: k.show(p), Abs: p, Hint: true}
		by := ""
		for _, e := range k.entries {
			if !e.line {
				continue
			}
			if same, _ := relate(p, e.path); same {
				item.Outcome, by = DirOutcomeSame, e.path
				item.Hint = e.role != DirProject
				break
			}
		}
		if item.Outcome == "" {
			for _, q := range plain {
				if same, _ := relate(p, q); same {
					item.Outcome, by = DirOutcomeSame, q
					break
				}
			}
		}
		if item.Outcome == "" {
			if o, ok := innermost(p, append(outers, toMount...)); ok {
				item.Outcome, by = DirOutcomeCovered, o
				item.By = k.show(o)
			}
		}
		if item.Outcome == "" {
			item.Outcome = DirOutcomeMounted
			toMount = append(toMount, p)
		}
		plain = append(plain, p)
		res.Dirs = append(res.Dirs, item)
		byOf = append(byOf, by)
	}
	// done writes the log lines in the given order. A no-change dir names
	// the dir that has it. covered-by= of an equal dir is that same dir.
	done := func(ids map[string]uint64) (json.RawMessage, error) {
		for i, p := range paths {
			if res.Dirs[i].Outcome == DirOutcomeMounted {
				k.logf("add dir %s mount=%d", logPath(p), ids[p])
			} else {
				k.logf("add dir %s covered-by=%s", logPath(p), logPath(byOf[i]))
			}
		}
		return json.Marshal(res)
	}
	if len(toMount) == 0 {
		return done(nil)
	}

	if k.cfg.Platform.machine != nil {
		for _, p := range toMount {
			if !shared(p, k.shares) {
				return fail("machine-share", control.FailedError("the podman machine does not share %s at the same path. A new share needs a restart of the machine", k.show(p)))
			}
		}
	}
	req := dirmount.Request{Op: dirmount.OpAttach, Pid: k.pid, MntNS: k.mntNS}
	for _, p := range toMount {
		req.Items = append(req.Items, dirmount.Item{Path: p})
	}
	// A change that runs when the session stops is finished. The helper
	// has its own timeout.
	hr, err := k.runner.Run(context.WithoutCancel(ctx), req)
	if err != nil {
		return fail(helperFail(err, "Dirs it mounted before stay in the container until the session ends"))
	}
	if hr.Err != "" {
		if hr.MissingCall != "" {
			return fail("missing-call", missingCallError(hr.MissingCall))
		}
		return fail("helper", control.FailedError("the dir mount helper failed: %s", oneLine(hr.Err)))
	}

	ok := len(hr.Items) == len(toMount)
	for i, it := range hr.Items {
		if !ok || it.Path != toMount[i] || it.State != dirmount.StateMounted || it.MountID == 0 || it.Err != "" {
			ok = false
		}
	}
	if ok {
		ids := map[string]uint64{}
		for i, it := range hr.Items {
			k.entries = append(k.entries, dirEntry{path: toMount[i], role: DirAdded, line: true, mount: true, mountID: it.MountID})
			ids[toMount[i]] = it.MountID
		}
		return done(ids)
	}

	// A mount failed. The helper undid the others, except where the undo
	// failed too. Those dirs stay.
	var msgs []string
	for _, it := range hr.Items {
		if it.State == dirmount.StateFailed {
			msgs = append([]string{fmt.Sprintf("add dir %s failed: %s", k.show(it.Path), oneLine(it.Err))}, msgs...)
		}
	}
	if len(msgs) == 0 {
		msgs = append(msgs, "the dir mount helper gave an incomplete answer")
	}
	for i, it := range hr.Items {
		if it.State != dirmount.StateMounted || i >= len(toMount) || it.Path != toMount[i] {
			continue
		}
		k.entries = append(k.entries, dirEntry{path: it.Path, role: DirAdded, line: true, mount: true, mountID: it.MountID})
		k.logf("add dir %s mount=%d", logPath(it.Path), it.MountID)
		why := ""
		if it.Err != "" {
			why = ": " + oneLine(it.Err)
		}
		msgs = append(msgs, fmt.Sprintf("%s stays mounted, the undo failed%s", k.show(it.Path), why))
	}
	return fail("mount", control.FailedError("%s", strings.Join(msgs, "\n")))
}

// removePlan is one dir of a remove.
type removePlan struct {
	entry   dirEntry
	dropped []string
}

// Remove detaches the mounts of added dirs, in the order given. All paths
// pass the checks, or nothing changes.
func (k *dirKind) Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	paths, err := parseDirPaths(args, control.OpRemove)
	if err != nil {
		k.logf("fail remove dir reason=bad-request")
		return nil, err
	}
	fail := func(reason string, err error) (json.RawMessage, error) {
		k.logf("fail remove dir %s reason=%s", logPaths(paths), reason)
		return nil, err
	}
	if reason, err := k.ready(ctx); err != nil {
		return fail(reason, err)
	}

	// The checks run on a copy, path by path, as if the earlier paths were
	// removed already.
	sim := append([]dirEntry(nil), k.entries...)
	dropped := map[string]bool{}
	var plans []removePlan
	for _, p := range paths {
		i := findSame(sim, p)
		if i < 0 {
			if dropped[p] || plannedPath(plans, p) {
				continue
			}
			return fail("not-found", control.UsageError("%s is not an added dir of this session", k.show(p)))
		}
		e := sim[i]
		if e.role == DirProject {
			return fail("project", control.FailedError("the project dir cannot be removed"))
		}
		if !e.mount {
			o, _ := innermost(e.path, mountedPaths(sim, -1))
			return fail("no-mount", control.FailedError("%s has no mount of its own, it is inside %s. It stays visible through that dir", k.show(e.path), k.show(o)))
		}
		if _, inside := relate(sim[0].path, e.path); e.start && inside {
			return fail("contains-project", control.FailedError("%s contains the project dir and replaced its mount at start. Removing it would take the project dir away", k.show(e.path)))
		}
		for _, o := range sim[i+1:] {
			if !o.mount {
				continue
			}
			if same, inside := relate(e.path, o.path); same || inside {
				return fail("hidden", control.FailedError("%s lies under %s. Remove %s first", k.show(e.path), k.show(o.path), k.show(o.path)))
			}
		}
		if e.mountID == 0 {
			return fail("no-mount-id", control.FailedError("the session could not read the mount id of %s at start. Start a new session without it", k.show(e.path)))
		}
		plan := removePlan{entry: e}
		sim = append(sim[:i:i], sim[i+1:]...)
		if e.start {
			// Dirs from --add-dir that were visible only through this dir
			// lose their line.
			others := mountedPaths(sim, -1)
			var keep []dirEntry
			for _, f := range sim {
				if f.start && f.role == DirAdded && !f.mount {
					if _, in := relate(f.path, e.path); in {
						if _, still := innermost(f.path, others); !still {
							plan.dropped = append(plan.dropped, f.path)
							dropped[f.path] = true
							continue
						}
					}
				}
				keep = append(keep, f)
			}
			sim = keep
		}
		plans = append(plans, plan)
	}
	if len(plans) == 0 {
		return json.Marshal(DirRemoveResult{})
	}

	req := dirmount.Request{Op: dirmount.OpDetach, Pid: k.pid, MntNS: k.mntNS}
	for _, pl := range plans {
		req.Items = append(req.Items, dirmount.Item{Path: pl.entry.path, MountID: pl.entry.mountID})
	}
	hr, err := k.runner.Run(context.WithoutCancel(ctx), req)
	if err != nil {
		return fail(helperFail(err, "Run remove dir again, a dir already detached is reported as gone"))
	}
	if hr.Err != "" {
		if hr.MissingCall != "" {
			return fail("missing-call", missingCallError(hr.MissingCall))
		}
		return fail("helper", control.FailedError("the dir mount helper failed: %s", oneLine(hr.Err)))
	}

	var res DirRemoveResult
	for i, pl := range plans {
		var it dirmount.ItemResult
		if i < len(hr.Items) {
			it = hr.Items[i]
		}
		if it.Path != pl.entry.path || (it.State != dirmount.StateRemoved && it.State != dirmount.StateGone) {
			why := "the dir mount helper gave no answer for it"
			if it.Path == pl.entry.path && it.Err != "" {
				why = oneLine(it.Err)
			}
			return fail("detach", control.FailedError("remove dir %s failed: %s. It and the dirs after it stay mounted", k.show(pl.entry.path), why))
		}
		k.entries = removeEntries(k.entries, append([]string{pl.entry.path}, pl.dropped...))
		item := DirRemoveItem{Path: k.show(pl.entry.path), Gone: it.State == dirmount.StateGone}
		for _, d := range pl.dropped {
			item.Dropped = append(item.Dropped, k.show(d))
		}
		if item.Gone {
			k.logf("remove dir %s mount=%d gone", logPath(pl.entry.path), pl.entry.mountID)
		} else {
			k.logf("remove dir %s mount=%d", logPath(pl.entry.path), pl.entry.mountID)
		}
		res.Dirs = append(res.Dirs, item)
	}
	return json.Marshal(res)
}

// findSame returns the index of the entry with a line that is the same dir
// as p, or -1.
func findSame(entries []dirEntry, p string) int {
	for i, e := range entries {
		if e.line && e.path == p {
			return i
		}
	}
	for i, e := range entries {
		if same, _ := relate(p, e.path); e.line && same {
			return i
		}
	}
	return -1
}

// plannedPath reports whether p is a dir the remove already takes.
func plannedPath(plans []removePlan, p string) bool {
	for _, pl := range plans {
		if same, _ := relate(p, pl.entry.path); same {
			return true
		}
	}
	return false
}

// mountedPaths returns the project dir and the dirs with a mount of their
// own, without the entry at skip.
func mountedPaths(entries []dirEntry, skip int) []string {
	var out []string
	for i, e := range entries {
		if i != skip && (e.mount || e.role == DirProject) {
			out = append(out, e.path)
		}
	}
	return out
}

// removeEntries returns entries without the given paths.
func removeEntries(entries []dirEntry, paths []string) []dirEntry {
	var out []dirEntry
	for _, e := range entries {
		gone := false
		for _, p := range paths {
			if e.path == p {
				gone = true
			}
		}
		if !gone {
			out = append(out, e)
		}
	}
	return out
}

func (k *dirKind) List() (json.RawMessage, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	items := []DirItem{}
	for _, e := range k.entries {
		if e.line {
			items = append(items, DirItem{Path: k.show(e.path), Mode: dirMode, Role: e.role, Abs: e.path})
		}
	}
	return json.Marshal(items)
}

// Count is the number of added dirs. The project dir does not count.
func (k *dirKind) Count() (int, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, e := range k.entries {
		if e.line && e.role == DirAdded {
			n++
		}
	}
	return n, n > 0
}

// Package dirmount is the dir mount helper. It attaches host dirs to the
// mount namespace of a running container and detaches them again, see
// docs/spec/container.md "Dirs in a running session".
//
// The session builds a Request and hands it to a Runner. The runner starts
// the helper, which reads the request as JSON on stdin and writes a Result
// as JSON on stdout. On Linux the helper is the stillsuit binary itself in
// helper mode, switched on by EnvHelper. On macOS the session copies a Linux
// build of it into the podman machine and runs it there, see machine.go.
//
// The helper has three operations:
//
//   - record: reads the mount namespace of the container and the mount id
//     of each start dir, after the container started
//   - attach: clones host dirs and attaches them at the same path in the
//     container, all or nothing. A read-only dir is made read-only before
//     the attach. A dir that contains the project dir gets a clone of the
//     project mount on top
//   - detach: detaches mounts by their recorded mount id, in order
package dirmount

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
)

// EnvHelper switches the stillsuit binary into helper mode when it is "1".
const EnvHelper = "STILLSUIT_DIR_HELPER"

// maxTimeoutMS caps TimeoutMS at one hour. A larger value could overflow
// time.Duration or push the deadline out by years.
const maxTimeoutMS = int64(time.Hour / time.Millisecond)

// DefaultTimeout is the time a helper run has.
const DefaultTimeout = 10 * time.Second

// maxMessage caps a request and a result. Both hold only paths and ids.
const maxMessage = 1 << 20

// Op is a helper operation.
type Op string

const (
	OpRecord Op = "record"
	OpAttach Op = "attach"
	OpDetach Op = "detach"
)

// Item is one dir of a request. The path is the resolved absolute host
// path, which is also the path in the container. MountID is set only for
// detach. It is the unique mount id from a record or an attach.
type Item struct {
	Path    string `json:"path"`
	MountID uint64 `json:"mount_id,omitempty"`
	// ReadOnly is set only for attach. The helper makes the clone
	// read-only, recursively, before it attaches it.
	ReadOnly bool `json:"read_only,omitempty"`
	// Project is set only for attach, when the dir contains the project
	// dir. The helper clones the current project mount, attaches the dir
	// and then attaches the project clone on top.
	Project *Project `json:"project,omitempty"`
}

// Project is the project dir inside an attached dir. Path is strictly
// inside the path of the item. MountID is the mount id the session keeps
// for the project dir.
type Project struct {
	Path    string `json:"path"`
	MountID uint64 `json:"mount_id"`
}

// Request is one helper run.
type Request struct {
	Op Op `json:"op"`
	// Pid is the pid of the container init, .State.Pid of podman inspect.
	Pid int `json:"pid"`
	// MntNS is the mount namespace id from the record. attach and detach
	// need it. The helper compares it with the namespace it entered.
	MntNS uint64 `json:"mnt_ns,omitempty"`
	// Items are the dirs, in order. record reads the mount id of each.
	// attach mounts each. detach removes each.
	Items []Item `json:"items"`
	// TimeoutMS is the time of the run in milliseconds, as the runner
	// counts it. The helper exits when it is up. Zero means
	// DefaultTimeout.
	TimeoutMS int64 `json:"timeout_ms,omitempty"`
}

// State is the outcome of one item.
type State string

const (
	// StateRecorded: record read the mount id.
	StateRecorded State = "recorded"
	// StateMounted: attach mounted the dir and it stays mounted. With Err
	// set, the undo detach after a later failure failed.
	StateMounted State = "mounted"
	// StateUndone: attach mounted the dir, a later item failed and the
	// mount was detached again.
	StateUndone State = "undone"
	// StateRemoved: detach detached the mount.
	StateRemoved State = "removed"
	// StateGone: the kernel no longer knows the mount id. The dir counts
	// as removed.
	StateGone State = "gone"
	// StateFailed: the item failed, Err says why. Nothing changed for it.
	StateFailed State = "failed"
	// StateSkipped: an earlier item failed, so this one did not run.
	StateSkipped State = "skipped"
)

// ItemResult is the outcome of one item, in the order of the request.
type ItemResult struct {
	Path    string `json:"path"`
	State   State  `json:"state"`
	MountID uint64 `json:"mount_id,omitempty"`
	// ProjectMountID is the mount id of the project clone, for an attach
	// with Project. The session keeps it as the mount id of the project
	// dir while the dir is attached.
	ProjectMountID uint64 `json:"project_mount_id,omitempty"`
	Err            string `json:"error,omitempty"`
}

// Result is the answer of one helper run.
type Result struct {
	// MntNS is the mount namespace id the helper entered.
	MntNS uint64       `json:"mnt_ns,omitempty"`
	Items []ItemResult `json:"items"`
	// Err is set when the run failed as a whole. Then no item changed
	// anything.
	Err string `json:"error,omitempty"`
	// MissingCall names the call the kernel lacks, with Err set.
	MissingCall string `json:"missing_call,omitempty"`
}

// Failed reports whether the run or any item failed.
func (r Result) Failed() bool {
	if r.Err != "" {
		return true
	}
	for _, it := range r.Items {
		if it.State == StateFailed || it.Err != "" {
			return true
		}
	}
	return false
}

// Validate checks a request before it is sent and again in the helper.
func (r Request) Validate() error {
	switch r.Op {
	case OpRecord, OpAttach, OpDetach:
	default:
		return fmt.Errorf("unknown op %q", r.Op)
	}
	if r.Pid <= 0 {
		return fmt.Errorf("bad pid %d", r.Pid)
	}
	if r.TimeoutMS < 0 || r.TimeoutMS > maxTimeoutMS {
		return fmt.Errorf("bad timeout %d ms", r.TimeoutMS)
	}
	if r.Op != OpRecord {
		if r.MntNS == 0 {
			return errors.New("no mount namespace id")
		}
		if len(r.Items) == 0 {
			return errors.New("no dirs")
		}
	}
	for _, it := range r.Items {
		if err := checkPath(it.Path); err != nil {
			return err
		}
		if r.Op == OpDetach && it.MountID == 0 {
			return fmt.Errorf("no mount id for %s", it.Path)
		}
		if r.Op != OpDetach && it.MountID != 0 {
			return fmt.Errorf("mount id for %s in %s", it.Path, r.Op)
		}
		if r.Op != OpAttach && (it.ReadOnly || it.Project != nil) {
			return fmt.Errorf("mode or project for %s in %s", it.Path, r.Op)
		}
		if p := it.Project; p != nil {
			if !it.ReadOnly {
				return fmt.Errorf("project for %s, which is not read-only", it.Path)
			}
			if err := checkPath(p.Path); err != nil {
				return err
			}
			if !strings.HasPrefix(p.Path, it.Path+"/") {
				return fmt.Errorf("project %s is not inside %s", p.Path, it.Path)
			}
			if p.MountID == 0 {
				return fmt.Errorf("no mount id for project %s", p.Path)
			}
		}
	}
	return nil
}

// checkPath accepts only clean absolute paths. The walk splits the path
// into names and must never see "." or "..".
func checkPath(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" || strings.ContainsRune(p, 0) {
		return fmt.Errorf("path %q is not a clean absolute path", p)
	}
	return nil
}

// Runner starts the helper and returns its result. An error means the
// helper gave no result, for example ErrTimeout. A failure inside the
// helper is in the Result.
type Runner interface {
	Run(ctx context.Context, req Request) (Result, error)
}

// ErrTimeout is returned by a runner whose helper ran out of time. The
// helper may have changed mounts before it was killed.
var ErrTimeout = errors.New("the dir mount helper ran out of time")

// HelperMain runs one request in helper mode. It reads the request from
// in, writes the result to out and returns the exit code: 0 when nothing
// failed, 1 otherwise.
//
// The helper has its own deadline, the timeout of the request. When it is
// up, the helper exits with code 1 at once. This backs up the runner,
// which kills the helper at the same time.
func HelperMain(in io.Reader, out io.Writer) int {
	return helperMain(in, out, DefaultTimeout, func() {
		fmt.Fprintln(os.Stderr, "dir mount helper: ran out of time")
		os.Exit(1)
	})
}

// helperMain arms the deadline before it reads the request. Then it moves
// the deadline to the timeout of the request, counted from the start.
func helperMain(in io.Reader, out io.Writer, timeout time.Duration, expire func()) int {
	start := time.Now()
	deadline := time.AfterFunc(timeout, expire)
	defer deadline.Stop()
	res := handle(in, func(req Request) {
		if req.TimeoutMS > 0 {
			deadline.Reset(time.Duration(req.TimeoutMS)*time.Millisecond - time.Since(start))
		}
	})
	if err := json.NewEncoder(out).Encode(res); err != nil {
		return 1
	}
	if res.Failed() {
		return 1
	}
	return 0
}

func handle(in io.Reader, decoded func(Request)) Result {
	req, err := decodeRequest(in)
	if err != nil {
		return Result{Err: "bad request: " + err.Error()}
	}
	decoded(req)
	return serve(req)
}

func decodeRequest(in io.Reader) (Request, error) {
	var req Request
	data, err := io.ReadAll(io.LimitReader(in, maxMessage+1))
	if err != nil {
		return req, err
	}
	if len(data) > maxMessage {
		return req, errors.New("too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	return req, req.Validate()
}

// decodeResult parses the helper output. Each item of the request must
// have its result, in order.
func decodeResult(req Request, data []byte) (Result, error) {
	var res Result
	if err := json.Unmarshal(data, &res); err != nil {
		return res, fmt.Errorf("bad output of the dir mount helper: %w", err)
	}
	if res.Err != "" {
		return res, nil
	}
	if len(res.Items) != len(req.Items) {
		return res, fmt.Errorf("the dir mount helper answered %d dirs, want %d", len(res.Items), len(req.Items))
	}
	for i, it := range res.Items {
		if it.Path != req.Items[i].Path {
			return res, fmt.Errorf("the dir mount helper answered %s, want %s", it.Path, req.Items[i].Path)
		}
	}
	return res, nil
}

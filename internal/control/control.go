// Package control is the control channel of a session. The session serves
// a unix socket, control.sock in its session dir. A stillsuit command on
// the host connects to it to change the running session.
//
// The file system is the boundary. The session dir is mode 0700 and never
// mounted into the container, the socket is mode 0600. The server also
// checks the uid of each peer. See docs/spec/control.md.
//
// The package holds both sides:
//
//   - Server: the listener of the session, one request at a time
//   - Client: the transport of a command, with the owner and mode checks
//   - Record: session.json, written once at start
//   - Registry: the kinds a session can change, such as github or ssh
//
// One connection carries one request and one response, each one line of
// JSON.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"

	"stillsuit/internal/session"
)

// File names in the session dir.
const (
	// SocketName is the control socket.
	SocketName = "control.sock"
	// StoppingName is the empty file that marks a session as ending.
	StoppingName = session.StoppingName
	// RecordName is the session record.
	RecordName = "session.json"
)

// Kind names. Each one is registered by the package that owns the kind.
const (
	KindAWS    = "aws"
	KindTFC    = "tfc"
	KindGitHub = "github"
	KindGitLab = "gitlab"
	KindSSH    = "ssh"
	KindDir    = "dir"
	KindEgress = "egress"
)

// Ops of a request.
const (
	// OpAdd and OpRemove change a kind. Args is the payload of the kind.
	OpAdd    = "add"
	OpRemove = "remove"
	// OpList returns ListResult. Kind is optional.
	OpList = "list"
	// OpCounts returns CountsResult. It is the request of ps.
	OpCounts = "counts"
	// OpExec returns ExecResult. Args is ExecArgs.
	OpExec = "exec"
)

// Request is what a command sends. Version is checked before anything else.
type Request struct {
	Version string          `json:"version"`
	Op      string          `json:"op"`
	Kind    string          `json:"kind,omitempty"`
	Args    json.RawMessage `json:"args,omitempty"`
}

// Response is what the session answers. Error is nil on success.
type Response struct {
	Version string          `json:"version"`
	Error   *Error          `json:"error,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
}

// ListResult is the result of OpList, one entry per kind in registry order.
type ListResult struct {
	Kinds []KindList `json:"kinds"`
}

// KindList is the list payload of one kind.
type KindList struct {
	Kind  string          `json:"kind"`
	Items json.RawMessage `json:"items"`
}

// CountsResult is the result of OpCounts. A nil count is shown as "-".
type CountsResult struct {
	Counts map[string]*int `json:"counts"`
}

// ExecArgs is the payload of OpExec. Command is the first word of the
// command, or "bash". The arguments are never sent.
type ExecArgs struct {
	Command string `json:"command"`
}

// ExecResult is the result of OpExec.
type ExecResult struct {
	Container string `json:"container"`
}

// Error codes in a response.
const (
	// CodeUsage is a bad value, a value the session does not have, an
	// unknown kind or op. The command exits 2.
	CodeUsage = "usage"
	// CodeFailed is a failed change or a value the session refuses. The
	// command exits 1.
	CodeFailed = "failed"
	// CodeVersion means the command and the session differ in version.
	CodeVersion = "version"
	// CodeEnding means the session is stopping. The request was not
	// applied, or it was undone.
	CodeEnding = "ending"
)

// Error is an error the session answers with. A Kind returns one to pick
// the code. Any other error becomes CodeFailed with its text.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Warnings are the warning lines of a failed change. The command
	// prints each before the error.
	Warnings []string `json:"warnings,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// UsageError returns an *Error with CodeUsage.
func UsageError(format string, args ...any) error {
	return &Error{Code: CodeUsage, Message: fmt.Sprintf(format, args...)}
}

// FailedError returns an *Error with CodeFailed.
func FailedError(format string, args ...any) error {
	return &Error{Code: CodeFailed, Message: fmt.Sprintf(format, args...)}
}

// Kind is the session side of one kind.
//
// The server calls one method at a time, never two at once. Add and Remove
// apply a change as a whole or not at all. ctx is cancelled when the
// session stops. The change must then be finished or undone before the
// method returns. A method that returns ctx.Err() tells the server that it
// undid the change. Each kind writes its own log lines, also the fail
// lines, and never logs a secret.
type Kind interface {
	// Add applies an add. args is the payload of the kind. The result goes
	// back to the command as it is.
	Add(ctx context.Context, args json.RawMessage) (json.RawMessage, error)
	// Remove applies a remove, like Add.
	Remove(ctx context.Context, args json.RawMessage) (json.RawMessage, error)
	// List returns what the session has of this kind.
	List() (json.RawMessage, error)
	// Count returns the number of items for ps. ok false shows "-".
	Count() (n int, ok bool)
}

// Registry holds the kinds of a session in the order they were added.
// Register every kind before Start. The server only reads it.
type Registry struct {
	names []string
	kinds map[string]Kind
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{kinds: map[string]Kind{}}
}

// Register adds a kind. A name that is empty or already there is an error.
func (r *Registry) Register(name string, k Kind) error {
	if name == "" || k == nil {
		return errors.New("control: register: empty name or nil kind")
	}
	if _, ok := r.kinds[name]; ok {
		return fmt.Errorf("control: kind %s registered twice", name)
	}
	r.names = append(r.names, name)
	r.kinds[name] = k
	return nil
}

// Names returns the kind names in registry order.
func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.names...)
}

// List returns the list of every kind in registry order.
func (r *Registry) List() ([]KindList, error) {
	out := []KindList{}
	for _, n := range r.Names() {
		items, err := r.kinds[n].List()
		if err != nil {
			return nil, err
		}
		out = append(out, KindList{Kind: n, Items: items})
	}
	return out, nil
}

// Get returns the kind of that name.
func (r *Registry) Get(name string) (Kind, bool) {
	if r == nil {
		return nil, false
	}
	k, ok := r.kinds[name]
	return k, ok
}

// MaxSocketPath is the longest socket path the host allows, in bytes. The
// kernel limit counts a final NUL byte, so it is one less than the size
// of sun_path.
func MaxSocketPath() int {
	if runtime.GOOS == "linux" {
		return 107
	}
	// macOS and the BSDs.
	return 103
}

// SocketPath returns the socket path of a session dir.
func SocketPath(dir string) string {
	return filepath.Join(dir, SocketName)
}

// SocketPathFits reports whether the socket path of a session dir fits
// the limit of the host. A session whose path does not fit has no control
// channel.
func SocketPathFits(dir string) bool {
	return len(SocketPath(dir)) <= MaxSocketPath()
}

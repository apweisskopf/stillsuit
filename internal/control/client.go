package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"stillsuit/internal/session"
)

// States of a session that a command cannot use. Each one makes the
// command exit 1.
var (
	ErrStarting     = errors.New("the session is starting")
	ErrEnding       = errors.New("the session is ending")
	ErrNotRunning   = errors.New("the session is not running")
	ErrNoControl    = errors.New("the session has no control channel")
	ErrOtherVersion = errors.New("the session runs another stillsuit version")
	ErrNoAnswer     = errors.New("the session is busy or does not answer")
)

// ErrResultUnknown means ctx ended after the request was sent. The session
// applies or undoes the request as a whole, so list shows the result. The
// error wraps the error of ctx.
var ErrResultUnknown = errors.New("the request was sent, its result is unknown")

// DefaultTimeout is how long a command waits for an answer, the wait for
// its turn included.
const DefaultTimeout = 30 * time.Second

// maxResponse is the largest answer line in bytes.
const maxResponse = 16 << 20

// Client is the command side of the control channel.
type Client struct {
	// Version is the stillsuit version of the command.
	Version string
	// Timeout is the longest wait for an answer, from the connect on.
	// Zero means DefaultTimeout.
	Timeout time.Duration

	// uid replaces the own uid in tests. Nil means os.Getuid.
	uid func() int
}

func (c *Client) ownUID() int {
	if c.uid != nil {
		return c.uid()
	}
	return os.Getuid()
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

// Do sends one request to the session in dir and returns the result.
//
// Before it connects, it checks the owner and the mode of the session dir
// and the socket. A wrong one is a *PermError. The states of a session
// that cannot answer are ErrStarting, ErrEnding, ErrNotRunning,
// ErrNoControl, ErrOtherVersion and ErrNoAnswer. An error of the session
// is an *Error. When ctx ends, Do returns at once. Before the send it
// returns the error of ctx and nothing changed. After the send it returns
// ErrResultUnknown, which wraps the error of ctx.
func (c *Client) Do(ctx context.Context, dir string, req Request) (json.RawMessage, error) {
	req.Version = c.Version
	uid := c.ownUID()
	if err := checkDir(dir, uid); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotRunning
		}
		return nil, err
	}
	if !SocketPathFits(dir) {
		if !session.Running(dir) {
			return nil, ErrNotRunning
		}
		return nil, ErrNoControl
	}
	path := SocketPath(dir)
	if err := checkSocket(path, uid); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, notListening(dir)
		}
		return nil, err
	}

	// One deadline for the whole exchange, so the wait for the turn counts.
	deadline := time.Now().Add(c.timeout())
	d := net.Dialer{Deadline: deadline}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, dialError(ctx, dir, err)
	}
	defer conn.Close()
	conn.SetDeadline(deadline)
	// Ctrl-C ends the wait at once.
	stop := context.AfterFunc(ctx, func() { conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	b, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	// A write that fails sent no full line, so the session ignores it.
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, connError(ctx, dir, err)
	}
	line, err := bufio.NewReader(io.LimitReader(conn, maxResponse)).ReadBytes('\n')
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%w: %w", ErrResultUnknown, ctx.Err())
		}
		return nil, connError(ctx, dir, err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("bad answer from the session: %v", err)
	}
	if e := resp.Error; e != nil {
		switch e.Code {
		case CodeVersion:
			return nil, fmt.Errorf("%w (%s)", ErrOtherVersion, resp.Version)
		case CodeEnding:
			return nil, ErrEnding
		}
		return nil, e
	}
	return resp.Result, nil
}

// dialError tells why the connect failed. A full backlog is a busy
// session, not one that is starting. On macOS a full backlog may refuse
// the connect with ECONNREFUSED instead. That case reports "starting".
func dialError(ctx context.Context, dir string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if isTimeout(err) || errors.Is(err, syscall.EAGAIN) {
		return ErrNoAnswer
	}
	return notListening(dir)
}

// notListening tells why nothing answers on the socket: the session died,
// it is ending, or it is still starting.
//
// The stop step deletes stopping right before it releases the lock. So
// stopping seen before a lock probe that finds the lock held means ending.
// It is checked again after the probe, for a stop that started in between.
// A probe between the delete and the release still reports "starting".
// That window is about two syscalls and is accepted.
func notListening(dir string) error {
	before := stopping(dir)
	if !session.Running(dir) {
		return ErrNotRunning
	}
	if before || stopping(dir) {
		return ErrEnding
	}
	return ErrStarting
}

// connError tells why a connection broke after the connect.
func connError(ctx context.Context, dir string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if isTimeout(err) {
		return ErrNoAnswer
	}
	if stopping(dir) {
		return ErrEnding
	}
	if !session.Running(dir) {
		return ErrNotRunning
	}
	return fmt.Errorf("the session closed the connection: %v", err)
}

func stopping(dir string) bool {
	_, err := os.Lstat(filepath.Join(dir, StoppingName))
	return err == nil
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// Add sends an add of a kind. args is the payload of the kind.
func (c *Client) Add(ctx context.Context, dir, kind string, args any) (json.RawMessage, error) {
	return c.change(ctx, dir, OpAdd, kind, args)
}

// Remove sends a remove of a kind. args is the payload of the kind.
func (c *Client) Remove(ctx context.Context, dir, kind string, args any) (json.RawMessage, error) {
	return c.change(ctx, dir, OpRemove, kind, args)
}

func (c *Client) change(ctx context.Context, dir, op, kind string, args any) (json.RawMessage, error) {
	b, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	return c.Do(ctx, dir, Request{Op: op, Kind: kind, Args: b})
}

// List returns what the session has, of one kind or, with an empty kind,
// of every kind.
func (c *Client) List(ctx context.Context, dir, kind string) ([]KindList, error) {
	b, err := c.Do(ctx, dir, Request{Op: OpList, Kind: kind})
	if err != nil {
		return nil, err
	}
	var r ListResult
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("bad answer from the session: %v", err)
	}
	return r.Kinds, nil
}

// Counts returns the counts for ps. The version comes from session.json
// first. A session of another version gets no request.
func (c *Client) Counts(ctx context.Context, dir string) (map[string]*int, error) {
	r, err := c.CountsAll(ctx, dir)
	return r.Counts, err
}

// CountsAll is Counts with the default grants, see Defaulter.
func (c *Client) CountsAll(ctx context.Context, dir string) (CountsResult, error) {
	// The record is read only from a dir that passed the checks.
	if err := checkDir(dir, c.ownUID()); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return CountsResult{}, ErrNotRunning
		}
		return CountsResult{}, err
	}
	rec, err := ReadRecord(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return CountsResult{}, ErrNotRunning
		}
		return CountsResult{}, err
	}
	if rec.Version != c.Version {
		return CountsResult{}, fmt.Errorf("%w (%s)", ErrOtherVersion, rec.Version)
	}
	b, err := c.Do(ctx, dir, Request{Op: OpCounts})
	if err != nil {
		return CountsResult{}, err
	}
	var r CountsResult
	if err := json.Unmarshal(b, &r); err != nil {
		return CountsResult{}, fmt.Errorf("bad answer from the session: %v", err)
	}
	return r, nil
}

// Exec asks for the container name. command is the first word of the
// command, or "bash". Never send the arguments.
func (c *Client) Exec(ctx context.Context, dir, command string) (string, error) {
	b, err := c.change(ctx, dir, OpExec, "", ExecArgs{Command: command})
	if err != nil {
		return "", err
	}
	var r ExecResult
	if err := json.Unmarshal(b, &r); err != nil {
		return "", fmt.Errorf("bad answer from the session: %v", err)
	}
	return r.Container, nil
}

// ExitCode is the exit code of a command for an error of Do: 0 for nil, 2
// for an *Error with CodeUsage, 1 for everything else. A cancelled ctx is
// the caller's case.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var e *Error
	if errors.As(err, &e) && e.Code == CodeUsage {
		return 2
	}
	return 1
}

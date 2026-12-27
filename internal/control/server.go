package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrPathTooLong means the socket path is longer than the host allows. The
// session then runs without a control channel.
var ErrPathTooLong = errors.New("the socket path is too long for a unix socket")

// Limits of the server.
const (
	// maxRequest is the largest request line in bytes.
	maxRequest = 1 << 20
	// defaultReadTimeout is how long a peer has to send its request after
	// it connected.
	defaultReadTimeout = 10 * time.Second
	// defaultWriteTimeout is how long the answer may take to send.
	defaultWriteTimeout = 5 * time.Second
)

// Config is the input to Start.
type Config struct {
	// Dir is the session dir. It must be mode 0700 and belong to this user.
	Dir string
	// Version is the stillsuit version. A request of another version is
	// refused.
	Version string
	// Kinds are the kinds the session can change. Nil means none.
	Kinds *Registry
	// Exec answers an exec request with the container name. It returns
	// an error when the container does not run. Nil refuses every exec.
	// ctx is cancelled by Close. An error that wraps it answers "ending".
	Exec func(ctx context.Context, command string) (string, error)
	// Log is the session log.
	Log io.Writer
	// AfterChange runs after every add and remove request, whatever the
	// result, while the request holds the turn. Nil means nothing.
	AfterChange func()

	// peerUID and uid replace the kernel peer check and the own uid in
	// tests. A test cannot connect as another user.
	peerUID func(*net.UnixConn) (int, error)
	uid     int
	// readTimeout and writeTimeout replace the defaults in tests. Zero
	// means the default.
	readTimeout, writeTimeout time.Duration
	// afterTurn runs in tests right after a request took its turn.
	afterTurn func()
}

// Server is the control channel of one session.
type Server struct {
	cfg Config
	ln  *net.UnixListener
	// turn is held by the request that runs. It makes the session answer
	// one request at a time.
	turn chan struct{}
	// stopping is closed when Close starts.
	stopping chan struct{}
	// applyCtx is passed to the kinds and cancelled by Close.
	applyCtx context.Context
	cancel   context.CancelFunc

	mu    sync.Mutex
	conns map[net.Conn]bool
	wg    sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

// Start creates control.sock in the session dir, mode 0600, and serves it.
// It returns ErrPathTooLong, wrapped, when the path does not fit.
func Start(cfg Config) (*Server, error) {
	path := SocketPath(cfg.Dir)
	if !SocketPathFits(cfg.Dir) {
		return nil, fmt.Errorf("%w (%d bytes, the limit is %d)", ErrPathTooLong, len(path), MaxSocketPath())
	}
	if cfg.Log == nil {
		cfg.Log = io.Discard
	}
	if cfg.readTimeout == 0 {
		cfg.readTimeout = defaultReadTimeout
	}
	if cfg.writeTimeout == 0 {
		cfg.writeTimeout = defaultWriteTimeout
	}
	if cfg.peerUID == nil {
		cfg.peerUID = peerUID
		cfg.uid = os.Getuid()
	}
	// The dir is the boundary. Never serve from a dir that others can reach.
	if err := checkDir(cfg.Dir, os.Getuid()); err != nil {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	// The socket gets its mode from the umask. The dir is 0700, so no
	// other user can reach it before the chmod.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{
		cfg:      cfg,
		ln:       ln,
		turn:     make(chan struct{}, 1),
		stopping: make(chan struct{}),
		applyCtx: ctx,
		cancel:   cancel,
		conns:    map[net.Conn]bool{},
	}
	s.wg.Add(1)
	go s.serve()
	return s, nil
}

// MarkStopping creates the empty file stopping in the session dir. It is
// the first part of the stop step and runs also without a server.
func MarkStopping(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, StoppingName), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// Close stops the server: it marks the session as stopping, lets a running
// change finish or undo, then closes the listener and every connection.
// The socket file is gone when Close returns. Requests that wait for their
// turn get "ending" and change nothing.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.closeErr = MarkStopping(s.cfg.Dir)
		close(s.stopping)
		s.cancel()
		// Wait for the running request, including its answer.
		s.turn <- struct{}{}
		// Closing the listener removes the socket file.
		if err := s.ln.Close(); err != nil && s.closeErr == nil {
			s.closeErr = err
		}
		s.mu.Lock()
		for c := range s.conns {
			c.Close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	})
	return s.closeErr
}

func (s *Server) logf(format string, args ...any) {
	fmt.Fprintf(s.cfg.Log, "control: "+format+"\n", args...)
}

func (s *Server) serve() {
	defer s.wg.Done()
	for {
		c, err := s.ln.AcceptUnix()
		if err != nil {
			select {
			case <-s.stopping:
				return
			default:
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.logf("accept: %v", err)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		s.mu.Lock()
		select {
		case <-s.stopping:
			// Close may already have closed the tracked connections, so
			// this one would not be closed. The client sees the closed
			// connection and the stopping file.
			s.mu.Unlock()
			c.Close()
			continue
		default:
		}
		s.conns[c] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				c.Close()
			}()
			s.handle(c)
		}()
	}
}

// handle serves one connection: one request, one answer.
func (s *Server) handle(c *net.UnixConn) {
	uid, err := s.cfg.peerUID(c)
	if err != nil {
		s.logf("deny peer uid=unknown")
		return
	}
	if uid != s.cfg.uid {
		s.logf("deny peer uid=%d", uid)
		return
	}

	c.SetReadDeadline(time.Now().Add(s.cfg.readTimeout))
	line, err := readLine(c)
	if err != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		// The version may still be readable when the rest is not.
		var v struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(line, &v) == nil && v.Version != s.cfg.Version {
			s.logf("fail reason=version")
			s.answer(c, errResponse(s.cfg.Version, CodeVersion, versionMessage(s.cfg.Version)))
			return
		}
		s.answer(c, errResponse(s.cfg.Version, CodeUsage, "bad request"))
		return
	}
	if req.Version != s.cfg.Version {
		s.logf("fail %sreason=version", opWords(req))
		s.answer(c, errResponse(s.cfg.Version, CodeVersion, versionMessage(s.cfg.Version)))
		return
	}

	// Wait for the turn. A request that arrived in full is applied as a
	// whole, whatever the client does now, so the connection plays no
	// part from here on.
	select {
	case <-s.stopping:
		s.answer(c, endingResponse(s.cfg.Version))
		return
	case s.turn <- struct{}{}:
	}
	defer func() { <-s.turn }()
	if s.cfg.afterTurn != nil {
		s.cfg.afterTurn()
	}
	// Close may have started while this request waited. Both cases of the
	// first select can be ready, and select picks one at random.
	select {
	case <-s.stopping:
		s.answer(c, endingResponse(s.cfg.Version))
		return
	default:
	}
	resp := s.apply(req)
	s.answer(c, resp)
}

// apply runs one request. The caller holds the turn.
func (s *Server) apply(req Request) Response {
	result, err := s.dispatch(req)
	if (req.Op == OpAdd || req.Op == OpRemove) && s.cfg.AfterChange != nil {
		s.cfg.AfterChange()
	}
	if err != nil {
		if s.applyCtx.Err() != nil && errors.Is(err, s.applyCtx.Err()) {
			return endingResponse(s.cfg.Version)
		}
		var e *Error
		if !errors.As(err, &e) {
			e = &Error{Code: CodeFailed, Message: err.Error()}
		}
		return Response{Version: s.cfg.Version, Error: e}
	}
	return Response{Version: s.cfg.Version, Result: result}
}

func (s *Server) dispatch(req Request) (json.RawMessage, error) {
	switch req.Op {
	case OpAdd, OpRemove:
		k, ok := s.cfg.Kinds.Get(req.Kind)
		if !ok {
			return nil, UsageError("unknown kind %q", req.Kind)
		}
		if req.Op == OpAdd {
			return k.Add(s.applyCtx, req.Args)
		}
		return k.Remove(s.applyCtx, req.Args)
	case OpList:
		if req.Kind == "" {
			lists, err := s.cfg.Kinds.List()
			if err != nil {
				return nil, err
			}
			return json.Marshal(ListResult{Kinds: lists})
		}
		k, ok := s.cfg.Kinds.Get(req.Kind)
		if !ok {
			return nil, UsageError("unknown kind %q", req.Kind)
		}
		items, err := k.List()
		if err != nil {
			return nil, err
		}
		return json.Marshal(ListResult{Kinds: []KindList{{Kind: req.Kind, Items: items}}})
	case OpCounts:
		res := CountsResult{Counts: map[string]*int{}}
		for _, n := range s.cfg.Kinds.Names() {
			k, _ := s.cfg.Kinds.Get(n)
			if c, ok := k.Count(); ok {
				res.Counts[n] = &c
			} else {
				res.Counts[n] = nil
			}
		}
		return json.Marshal(res)
	case OpExec:
		var a ExecArgs
		if err := json.Unmarshal(req.Args, &a); err != nil || a.Command == "" {
			return nil, UsageError("exec: no command")
		}
		if s.cfg.Exec == nil {
			s.logf("fail exec %s reason=no-container", logWord(a.Command))
			return nil, FailedError("the container does not run")
		}
		name, err := s.cfg.Exec(s.applyCtx, a.Command)
		if err != nil {
			s.logf("fail exec %s reason=no-container", logWord(a.Command))
			if s.applyCtx.Err() != nil && errors.Is(err, s.applyCtx.Err()) {
				return nil, err
			}
			return nil, FailedError("%v", err)
		}
		s.logf("exec %s", logWord(a.Command))
		return json.Marshal(ExecResult{Container: name})
	}
	return nil, UsageError("unknown request %q", req.Op)
}

// answer sends one response line. A client that is gone is ignored.
func (s *Server) answer(c net.Conn, r Response) {
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	c.SetWriteDeadline(time.Now().Add(s.cfg.writeTimeout))
	c.Write(append(b, '\n'))
}

// readLine reads one line of at most maxRequest bytes.
func readLine(r io.Reader) ([]byte, error) {
	br := bufio.NewReaderSize(io.LimitReader(r, maxRequest+1), 4096)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	return line, nil
}

func errResponse(version, code, msg string) Response {
	return Response{Version: version, Error: &Error{Code: code, Message: msg}}
}

func endingResponse(version string) Response {
	return errResponse(version, CodeEnding, ErrEnding.Error())
}

func versionMessage(v string) string {
	return "the session runs stillsuit version " + v
}

// opWords returns the op and the kind of a request for a log line, each
// followed by a space. It never returns the args.
func opWords(r Request) string {
	out := ""
	for _, w := range []string{r.Op, r.Kind} {
		if w != "" {
			out += logWord(w) + " "
		}
	}
	return out
}

// logWord returns w as it is when it is a plain word, quoted otherwise. A
// request cannot add a line or a field to the log.
func logWord(w string) string {
	if w == "" || strings.ContainsFunc(w, func(r rune) bool {
		return r <= ' ' || r == '"' || r == '\\' || r == '=' || r >= 0x7f
	}) {
		return strconv.Quote(w)
	}
	return w
}

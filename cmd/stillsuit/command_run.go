package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"stillsuit/internal/control"
	"stillsuit/internal/currentrepo"
	"stillsuit/internal/mcplogin"
	"stillsuit/internal/misevol"
	"stillsuit/internal/picker"
	"stillsuit/internal/session"
)

// cmdEnv is everything a command takes from the process, so tests can
// replace it.
type cmdEnv struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// Home is the home dir. The sessions are found under it.
	Home string
	// Cwd is the current dir, which a relative dir path is relative to.
	// Empty means the dir of the process.
	Cwd string
	// Client talks to the sessions. ps copies it with a shorter timeout.
	Client *control.Client
	// Interactive is true when stdin and stderr are terminals. TTY is true
	// when stdin and stdout are, which decides the -t of exec.
	Interactive, TTY bool
	// EUID is the effective uid. A command refuses to run as root.
	EUID     int
	UID, GID int
	Getenv   func(string) string
	// PSTimeout is how long ps waits for each session. Zero means 2 s.
	PSTimeout time.Duration
	// GitLabTimeout is how long a GitLab change waits. Zero means 3 min.
	GitLabTimeout time.Duration
	// Mise is the store of the mise volumes for prune. Nil means the real
	// one under Home.
	Mise *misevol.Store
	// Picker shows a menu and returns the index of the chosen item. Tests
	// replace it with a scripted one.
	Picker func(ctx context.Context, cfg picker.Config) (int, error)
	// Login runs the login of an MCP server. Nil means mcplogin.Run.
	Login func(ctx context.Context, o mcplogin.Options) error

	p *prompter
}

// errInterrupted is Ctrl-C, a cancel, SIGTERM or SIGHUP in a menu. The picker
// has cleared itself, so nothing is printed.
var errInterrupted = &cmdError{code: 130}

// menu shows a menu through the picker and maps its errors to the exit codes
// of the app. The caller has checked that there are several items and a
// terminal.
func (e *cmdEnv) menu(ctx context.Context, cfg picker.Config) (int, error) {
	if e.Picker == nil {
		return 0, failf("no picker")
	}
	n, err := e.Picker(ctx, cfg)
	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, picker.ErrAborted):
		return 0, errAborted
	case errors.Is(err, picker.ErrInterrupted):
		return 0, errInterrupted
	}
	return 0, err
}

func (e *cmdEnv) prompter() *prompter {
	if e.p == nil {
		e.p = newPrompter(e.Stdin, e.Stderr)
	}
	return e.p
}

// runCommand runs a command line that starts with a command word and
// returns the exit code. ctx is cancelled by Ctrl-C.
func runCommand(ctx context.Context, e *cmdEnv, argv []string) int {
	c, err := parseCommand(argv)
	if err == nil && c.Help {
		fmt.Fprint(e.Stdout, commandUsage[c.Name])
		return 0
	}
	if err == nil {
		err = e.run(ctx, c)
	}
	return e.report(argv[0], err)
}

func (e *cmdEnv) run(ctx context.Context, c Command) error {
	if e.EUID == 0 {
		return failf("stillsuit must not run as root")
	}
	switch c.Name {
	case "ps":
		return e.runPS(ctx)
	case "prune":
		return e.runPrune(ctx)
	case "login":
		return e.runLogin(ctx, c)
	case "init":
		return e.runInit(ctx)
	}
	if _, ok := kindCmds[c.Kind]; c.Kind != "" && c.Name != "list" && !ok {
		return usagef("%s is not available yet", c.Kind)
	}
	info, err := e.chooseSession(ctx, c.Session)
	if err != nil {
		return err
	}
	switch c.Name {
	case "list":
		return e.runList(ctx, info, c)
	case "add":
		return e.runAdd(ctx, info, c)
	case "remove":
		return e.runRemove(ctx, info, c)
	default:
		return e.runExec(ctx, info, c)
	}
}

// report prints an error and returns the exit code. name is the command.
func (e *cmdEnv) report(name string, err error) int {
	var ce *cmdError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ce):
		if ce.msg != "" {
			fmt.Fprintln(e.Stderr, "stillsuit:", ce.msg)
		}
		if ce.usage != "" {
			fmt.Fprint(e.Stderr, "\n"+ce.usage)
		}
		return ce.code
	case errors.Is(err, control.ErrResultUnknown):
		// Only a change leaves a result to look up.
		if name == "add" || name == "remove" {
			fmt.Fprintln(e.Stderr, "stillsuit: interrupted after the request was sent, its result is unknown. Run stillsuit list to see it.")
		} else {
			fmt.Fprintln(e.Stderr)
		}
		return 130
	case errors.Is(err, context.Canceled):
		// The terminal echoed ^C without a newline. This includes the cancel
		// that picker.Run returns when SIGINT came before it opened. Then the
		// terminal is still in line mode and needs the line end.
		fmt.Fprintln(e.Stderr)
		return 130
	}
	fmt.Fprintln(e.Stderr, "stillsuit:", err)
	return control.ExitCode(err)
}

// pick takes one of items. None is an error with exit code 1. One is
// taken and named on stderr. Several need a terminal, the caller has
// checked that.
func (e *cmdEnv) pick(ctx context.Context, noun, title string, items []string) (int, error) {
	switch len(items) {
	case 0:
		return 0, failf("there is no %s to choose", noun)
	case 1:
		fmt.Fprintf(e.Stderr, "Using %s %s\n", noun, items[0])
		return 0, nil
	}
	if !e.Interactive {
		return 0, usagef("several %ss, name one", noun)
	}
	return e.menu(ctx, picker.Config{Title: title, Items: items})
}

// chooseSession picks the session to act on, see "Choosing a session" in
// docs/spec/control.md.
func (e *cmdEnv) chooseSession(ctx context.Context, id string) (control.Info, error) {
	infos, err := control.Sessions(e.Home)
	if err != nil {
		return control.Info{}, err
	}
	var running []control.Info
	for _, i := range infos {
		if i.Running {
			running = append(running, i)
		}
	}
	if id != "" {
		return e.sessionByID(id, infos, running)
	}
	switch len(running) {
	case 0:
		return control.Info{}, failf("no running session")
	case 1:
		return e.useSession(running[0]), nil
	}
	rows := e.sessionRows(ctx, running)
	if ctx.Err() != nil {
		return control.Info{}, ctx.Err()
	}
	// Sessions can stop while the counts are asked.
	switch len(rows) {
	case 0:
		return control.Info{}, failf("no running session")
	case 1:
		return e.useSession(rows[0].Info), nil
	}
	header, lines := e.psLines(rows)
	if !e.Interactive {
		return control.Info{}, usagef("several sessions run, use -s ID to choose one:\n  %s\n  %s", header, strings.Join(lines, "\n  "))
	}
	n, err := e.menu(ctx, picker.Config{
		Title:  "Several sessions run. Choose one.",
		Header: []string{header},
		Items:  lines,
		Collapsed: func(i int) string {
			return e.sessionLine(rows[i].Info)
		},
	})
	if err != nil {
		return control.Info{}, err
	}
	return rows[n].Info, nil
}

// useSession names the session that is taken without a menu.
func (e *cmdEnv) useSession(i control.Info) control.Info {
	fmt.Fprintln(e.Stderr, e.sessionLine(i))
	return i
}

// sessionLine is the line that names the session that is taken. The picker
// writes it as is, so control characters of the project path are replaced.
func (e *cmdEnv) sessionLine(i control.Info) string {
	return picker.Sanitize(fmt.Sprintf("Using session %s  %s", i.Record.ID, e.tilde(i.Record.Project)))
}

// sessionByID finds the session for -s. An exact id wins over a prefix.
func (e *cmdEnv) sessionByID(id string, infos, running []control.Info) (control.Info, error) {
	for _, i := range infos {
		if i.Record.ID == id {
			if !i.Running {
				return control.Info{}, failf("session %s is not running", id)
			}
			return i, nil
		}
	}
	// A dir without a record: just created, or from a stillsuit without a
	// control channel.
	if id != "." && id != ".." && !strings.ContainsRune(id, filepath.Separator) {
		dir := filepath.Join(session.SessionsDir(e.Home), id)
		if st, err := os.Lstat(dir); err == nil && st.IsDir() {
			if !session.Running(dir) {
				return control.Info{}, failf("session %s is not running", id)
			}
			// Without a record the session is starting, or it is an older
			// one with no control channel.
			return control.Info{}, failf("session %s is starting or has no control channel", id)
		}
	}
	var match []control.Info
	for _, i := range running {
		if strings.HasPrefix(i.Record.ID, id) {
			match = append(match, i)
		}
	}
	switch len(match) {
	case 0:
		return control.Info{}, usagef("no running session has the id %s", id)
	case 1:
		return match[0], nil
	}
	var b strings.Builder
	for _, i := range match {
		fmt.Fprintf(&b, "\n  %s  %s", i.Record.ID, e.tilde(i.Record.Project))
	}
	return control.Info{}, usagef("%s fits several sessions:%s", id, b.String())
}

// tilde writes the home dir as ~.
func (e *cmdEnv) tilde(p string) string { return currentrepo.Tilde(p, e.Home) }

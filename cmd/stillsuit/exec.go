package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"

	"stillsuit/internal/control"
)

// execArgs are the arguments of podman for the shell or command. The user
// and the dir are the ones claude runs with. -t only when stdin and stdout
// are terminals, like for the session start. With root the process runs as
// root and privileged, see docs/spec/control.md#exec.
func (e *cmdEnv) execArgs(container, workdir string, command []string, root bool) []string {
	args := []string{"exec", "-i"}
	if e.TTY {
		args = append(args, "-t")
	}
	if root {
		args = append(args, "--user", "0", "--privileged")
	} else {
		args = append(args, "--user", strconv.Itoa(e.UID)+":"+strconv.Itoa(e.GID))
	}
	args = append(args, "--workdir", workdir)
	if term := e.Getenv("TERM"); term != "" {
		args = append(args, "--env", "TERM="+term)
	}
	// Claude Code needs the terminal name for extended keys, see
	// docs/spec/container.md.
	if tp := e.Getenv("TERM_PROGRAM"); tp != "" {
		args = append(args, "--env", "TERM_PROGRAM="+tp)
	}
	args = append(args, container)
	if len(command) == 0 {
		return append(args, "bash")
	}
	return append(args, command...)
}

// runExec asks the session for the container name, then runs podman exec
// on the terminal. The session sees only the first word.
func (e *cmdEnv) runExec(ctx context.Context, info control.Info, c Command) error {
	word := "bash"
	if len(c.Exec) > 0 {
		word = c.Exec[0]
	}
	name, err := e.Client.Exec(ctx, info.Dir, word)
	if err != nil {
		return err
	}
	cmd := exec.Command("podman", e.execArgs(name, info.Record.Project, c.Exec, c.Root)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = e.Stdin, e.Stdout, e.Stderr

	// Ctrl-C belongs to the program in the container. With a TTY podman
	// has the terminal in raw mode and the byte reaches it. Without one
	// podman gets the SIGINT from the terminal itself. Catching it here
	// keeps stillsuit alive until podman is done. SIGTERM and SIGHUP are
	// passed on.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := cmd.Start(); err != nil {
		return failf("podman: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-sigs:
			if s != syscall.SIGINT {
				cmd.Process.Signal(s)
			}
		case err := <-done:
			return podmanExit(err)
		}
	}
}

// podmanExit turns the end of podman exec into an error that carries the
// exit code. 125, 126 and 127 come from podman.
func podmanExit(err error) error {
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return failf("podman: %v", err)
	}
	code := ee.ExitCode()
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		code = 128 + int(ws.Signal())
	}
	return &cmdError{code: code}
}

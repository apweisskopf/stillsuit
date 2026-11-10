//go:build unix

package dirmount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// limitedBuffer keeps the first max bytes and drops the rest.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// runHelper runs cmd with req as JSON on stdin and parses the result from
// its stdout. cmd runs in its own process group. On timeout the whole
// group is killed, so a helper that its parent started dies too.
func runHelper(ctx context.Context, cmd *exec.Cmd, req Request, timeout time.Duration) (Result, error) {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	// The helper exits on its own after the same time.
	req.TimeoutMS = timeout.Milliseconds()
	if err := req.Validate(); err != nil {
		return Result{}, fmt.Errorf("bad dir mount helper request: %w", err)
	}
	in, err := json.Marshal(req)
	if err != nil {
		return Result{}, err
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdout := &limitedBuffer{max: maxMessage}
	stderr := &limitedBuffer{max: 64 << 10}
	cmd.Stdin = bytes.NewReader(in)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("start the dir mount helper: %w", err)
	}
	pgid := cmd.Process.Pid
	done := make(chan struct{})
	go func() {
		select {
		case <-tctx.Done():
			syscall.Kill(-pgid, syscall.SIGKILL)
		case <-done:
		}
	}()
	runErr := cmd.Wait()
	close(done)
	if tctx.Err() != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, ErrTimeout
	}
	res, err := decodeResult(req, stdout.Bytes())
	if err != nil {
		if runErr != nil {
			return Result{}, fmt.Errorf("dir mount helper: %w: %s", runErr, strings.TrimSpace(stderr.String()))
		}
		return Result{}, err
	}
	if runErr != nil && !res.Failed() {
		var ee *exec.ExitError
		if !errors.As(runErr, &ee) {
			return Result{}, fmt.Errorf("dir mount helper: %w", runErr)
		}
		return Result{}, fmt.Errorf("dir mount helper exited with %v but reports no failure: %s", runErr, strings.TrimSpace(stderr.String()))
	}
	return res, nil
}

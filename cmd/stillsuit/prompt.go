package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// errAborted is empty input or end of input at a line prompt, or Esc in a
// menu.
var errAborted = &cmdError{code: 1, msg: "aborted, nothing changed"}

// prompter reads answers line by line and writes questions to w. Menus go
// through the picker, see cmdEnv.menu.
type prompter struct {
	r *bufio.Reader
	w io.Writer
}

func newPrompter(in io.Reader, w io.Writer) *prompter {
	return &prompter{r: bufio.NewReader(in), w: w}
}

// readLine returns the next line without the line end. Empty input or end
// of input is errAborted. A cancelled ctx (Ctrl-C) returns its error. The
// read goroutine of a cancelled call stays behind, the caller exits.
func (p *prompter) readLine(ctx context.Context) (string, error) {
	s, err := p.readAnswer(ctx)
	if err == nil && s == "" {
		return "", errAborted
	}
	return s, err
}

// readAnswer is readLine for a question with a default: an empty line is
// an answer. The end of input is still errAborted.
func (p *prompter) readAnswer(ctx context.Context) (string, error) {
	type result struct {
		s   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		s, err := p.r.ReadString('\n')
		ch <- result{s, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-ch:
		s := strings.TrimSpace(r.s)
		if s == "" && r.err != nil {
			return "", errAborted
		}
		return s, nil
	}
}

// ask prints prompt and returns the answer.
func (p *prompter) ask(ctx context.Context, prompt string) (string, error) {
	fmt.Fprint(p.w, prompt)
	return p.readLine(ctx)
}

// askBlank is ask for a question with a default.
func (p *prompter) askBlank(ctx context.Context, prompt string) (string, error) {
	fmt.Fprint(p.w, prompt)
	return p.readAnswer(ctx)
}

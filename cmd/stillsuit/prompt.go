package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// errAborted is empty input or end of input at a prompt.
var errAborted = &cmdError{code: 1, msg: "aborted, nothing changed"}

// prompter reads answers line by line and writes menus and questions to w.
// It is the only place that reads stdin. A library with arrow keys can
// replace it later, behind choose and ask.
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
		if s == "" {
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

// choose prints title and the items as a numbered menu and returns the
// index of the chosen item. A bad entry asks again.
func (p *prompter) choose(ctx context.Context, title string, items []string) (int, error) {
	if title != "" {
		fmt.Fprintln(p.w, title)
	}
	for i, it := range items {
		fmt.Fprintf(p.w, "%*d  %s\n", menuWidth(len(items)), i+1, it)
	}
	for {
		s, err := p.ask(ctx, fmt.Sprintf("Choose 1-%d: ", len(items)))
		if err != nil {
			return 0, err
		}
		n, err := strconv.Atoi(s)
		if err == nil && n >= 1 && n <= len(items) {
			return n - 1, nil
		}
		fmt.Fprintf(p.w, "%q is not a choice.\n", s)
	}
}

// menuWidth is the width of the numbers in a menu of n items.
func menuWidth(n int) int { return len(strconv.Itoa(n)) }

// menuIndent is the indent of a header line over the items of a menu.
func menuIndent(n int) string { return strings.Repeat(" ", menuWidth(n)+2) }

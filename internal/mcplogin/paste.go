package mcplogin

import (
	"bufio"
	"io"
	"net/url"
	"strings"
	"sync"
)

// pastePrompt asks for the URL the browser ended on.
const pastePrompt = "If the browser runs on another machine, paste the URL of the page it ended on: "

// pasteResult is a pasted answer, or ErrAborted.
type pasteResult struct {
	resp authResponse
	err  error
}

// paster reads pasted URLs from the terminal, with echo. The code in it is
// useless without the PKCE verifier.
type paster struct {
	in    io.Reader
	out   *lockedWriter
	state string

	mu       sync.Mutex
	finished bool
	// open is true while the prompt waits for a line.
	open bool
}

// run asks until a line holds the right state with a code or an error, or
// the input ends. It sends one result. After done it prints nothing more.
// A read that is still blocked stays behind, the command exits soon.
func (p *paster) run(out chan<- pasteResult) {
	r := bufio.NewReader(p.in)
	msg := ""
	for {
		if !p.prompt(msg) {
			return
		}
		line, err := r.ReadString('\n')
		p.mu.Lock()
		p.open = false
		finished := p.finished
		p.mu.Unlock()
		if finished {
			return
		}
		line = strings.TrimSpace(line)
		if line == "" && err != nil {
			out <- pasteResult{err: ErrAborted}
			return
		}
		resp, ok, why := checkPasted(line, p.state)
		if ok {
			out <- pasteResult{resp: resp}
			return
		}
		if err != nil {
			out <- pasteResult{err: ErrAborted}
			return
		}
		msg = why
	}
}

// prompt prints msg, if any, and the prompt. It returns false after done.
func (p *paster) prompt(msg string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return false
	}
	if msg != "" {
		p.out.printf("%s\n", msg)
	}
	p.out.printf("%s", pastePrompt)
	p.open = true
	return true
}

// done stops the prompt. A prompt that waits for a line gets a line end,
// so the next output starts on a new line. done on nil does nothing.
func (p *paster) done() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open {
		p.out.printf("\n")
	}
	p.finished = true
	p.open = false
}

// checkPasted reads a pasted line. why says what is wrong with it.
func checkPasted(line, state string) (authResponse, bool, string) {
	u, err := url.Parse(line)
	if err != nil {
		return authResponse{}, false, "That is not a URL."
	}
	q := u.Query()
	if !q.Has("state") || (!q.Has("code") && !q.Has("error")) {
		return authResponse{}, false, "That URL has no state and code or error in its query. Copy the whole address of the page the browser ended on."
	}
	resp, ok := checkResponse(q, state)
	if !ok {
		return authResponse{}, false, "That URL is not the answer to this login, its state does not match."
	}
	return resp, true, ""
}

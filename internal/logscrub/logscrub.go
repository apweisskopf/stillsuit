// Package logscrub holds the session log writer, which scrubs every known
// secret from the log. It imports nothing from stillsuit.
package logscrub

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"sync"
)

// Writer is the session log writer. It replaces every known secret
// with "[redacted]". It holds text back up to the next newline and writes
// only complete lines, so a secret split across two writes is still
// scrubbed. A secret never holds a newline. Flush writes a trailing
// partial line. Secrets are added as they appear, for example the
// GitHub token and the GitLab tokens. It is safe for concurrent use.
type Writer struct {
	mu      sync.Mutex
	w       io.Writer
	secrets []string
	// partial is the text after the last newline, not yet written.
	partial []byte
}

// NewWriter returns a Writer that writes to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

// Add adds a secret. An empty one is ignored.
func (s *Writer) Add(secret string) {
	if secret == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.secrets {
		if x == secret {
			return
		}
	}
	s.secrets = append(s.secrets, secret)
	// Longest first, so a secret that is part of another one cannot leave
	// the rest of the longer one in the text.
	slices.SortStableFunc(s.secrets, func(a, b string) int { return len(b) - len(a) })
}

// Write writes the complete lines of the held text and b, scrubbed. The
// rest is held until its newline or Flush.
func (s *Writer) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.partial = append(s.partial, b...)
	i := bytes.LastIndexByte(s.partial, '\n')
	if i < 0 {
		return len(b), nil
	}
	lines := string(s.partial[:i+1])
	s.partial = append(s.partial[:0], s.partial[i+1:]...)
	if _, err := io.WriteString(s.w, s.scrubLocked(lines)); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Flush writes a held partial line, scrubbed, without adding a newline.
// Call it before the log is closed, else that line is lost.
func (s *Writer) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.partial) == 0 {
		return nil
	}
	text := s.scrubLocked(string(s.partial))
	s.partial = s.partial[:0]
	_, err := io.WriteString(s.w, text)
	return err
}

// Scrub returns text with every known secret replaced.
func (s *Writer) Scrub(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scrubLocked(text)
}

func (s *Writer) scrubLocked(text string) string {
	for _, x := range s.secrets {
		text = strings.ReplaceAll(text, x, "[redacted]")
	}
	return text
}

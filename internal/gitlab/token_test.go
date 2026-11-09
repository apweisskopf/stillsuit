package gitlab

import "context"

// Token is the session token of the start. Close revokes it.
type Token struct {
	l *Live
}

// Value returns the session token. It is empty when the mint failed.
func (t *Token) Value() string { return t.l.Value() }

// Name returns the token name, stillsuit-<session id>.
func (t *Token) Name() string {
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	return t.l.cur.Name
}

// Close revokes the token, see Live.Close.
func (t *Token) Close(ctx context.Context) error { return t.l.Close(ctx) }

// Start is Open for a caller that needs only the token of the start. It
// returns a nil Token and no error when no project matched. Nothing is
// minted then. A non-nil Token, also one returned with an error, has a
// token record, and the caller must call its Close in the stop step.
func Start(ctx context.Context, cfg Config) (*Token, error) {
	l, err := Open(ctx, cfg)
	if l == nil || l.cur == nil {
		return nil, err
	}
	return &Token{l: l}, err
}

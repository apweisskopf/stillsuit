// Package claudetoken manages the dedicated Claude Code token.
//
// The token lives in <configDir>/claude-token as a small JSON file:
//
//	{"token": "sk-ant-oat...", "created": "2026-01-02T15:04:05Z"}
//
// The file is created with mode 0600. The creation date is needed because
// the token lives for one year and has no refresh.
package claudetoken

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/term"

	"stillsuit/internal/session"
)

const (
	fileName = "claude-token"
	envVar   = "CLAUDE_CODE_OAUTH_TOKEN"
	// tokenPrefix is a loose shape check, not a guarantee.
	tokenPrefix = "sk-ant-oat"
	// minTokenLen rejects a truncated paste.
	minTokenLen = 20
	lifetime    = 365 * 24 * time.Hour
	warnWindow  = 30 * 24 * time.Hour
	planTimeout = 5 * time.Second
)

type stored struct {
	Token   string    `json:"token"`
	Created time.Time `json:"created"`
}

// Options holds the parts of Get that tests replace. Zero values mean the
// real thing.
type Options struct {
	// Stdin is where the pasted token is read from. Default os.Stdin.
	Stdin io.Reader
	// Stdout shows prompts. Default os.Stdout.
	Stdout io.Writer
	// Stderr gets the expiry warning. Default os.Stderr.
	Stderr io.Writer
	// Now is the clock. Default time.Now.
	Now func() time.Time
	// RunSetup runs `claude setup-token` attached to the terminal.
	RunSetup func(ctx context.Context) error
	// ReadSecret reads one line without echo. Default uses
	// term.ReadPassword when Stdin is a terminal, otherwise it reads the
	// line as is.
	ReadSecret func() (string, error)
}

// Get returns a contribution that sets CLAUDE_CODE_OAUTH_TOKEN. configDir
// holds the claude-token file. If there is no token yet, it runs
// `claude setup-token` and asks the developer to paste the token.
func Get(ctx context.Context, configDir string) (session.Contribution, error) {
	return GetWithOptions(ctx, configDir, Options{})
}

// GetWithOptions is Get with replaceable I/O, clock and commands.
func GetWithOptions(ctx context.Context, configDir string, o Options) (session.Contribution, error) {
	if o.Stdin == nil {
		o.Stdin = os.Stdin
	}
	if o.Stdout == nil {
		o.Stdout = os.Stdout
	}
	if o.Stderr == nil {
		o.Stderr = os.Stderr
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.RunSetup == nil {
		o.RunSetup = runSetupToken
	}
	if o.ReadSecret == nil {
		o.ReadSecret = func() (string, error) { return readSecret(o.Stdin) }
	}

	path := filepath.Join(configDir, fileName)
	s, err := read(path, o.Stderr)
	if errors.Is(err, os.ErrNotExist) {
		s, err = create(ctx, path, o)
	}
	if err != nil {
		return session.Contribution{}, err
	}
	warnExpiry(o.Stderr, s.Created, o.Now())
	return session.Contribution{Env: map[string]string{envVar: s.Token}}, nil
}

func read(path string, warn io.Writer) (stored, error) {
	var s stored
	fixModes(path, warn)
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("claudetoken: %s is not valid JSON", path)
	}
	if s.Token == "" || s.Created.IsZero() {
		return s, fmt.Errorf("claudetoken: %s is incomplete, delete it to create a new token", path)
	}
	return s, nil
}

// fixModes tightens the token file to 0600 and its dir to 0700 if they are
// looser, and warns. Errors are ignored, the read that follows reports them.
func fixModes(path string, warn io.Writer) {
	for _, f := range []struct {
		path string
		mode os.FileMode
	}{{path, 0o600}, {filepath.Dir(path), 0o700}} {
		fi, err := os.Stat(f.path)
		if err != nil || fi.Mode().Perm()&^f.mode == 0 {
			continue
		}
		if os.Chmod(f.path, f.mode) == nil {
			fmt.Fprintf(warn, "warning: %s had mode %04o, changed to %04o\n", f.path, fi.Mode().Perm(), f.mode)
		}
	}
}

func create(ctx context.Context, path string, o Options) (stored, error) {
	fmt.Fprintln(o.Stdout, "No Claude Code token yet. Running `claude setup-token`.")
	fmt.Fprintln(o.Stdout, "Approve in the browser, then copy the token it prints.")
	if err := o.RunSetup(ctx); err != nil {
		return stored{}, fmt.Errorf("claudetoken: claude setup-token failed: %w", err)
	}
	fmt.Fprint(o.Stdout, "Paste the token (input is hidden): ")
	line, err := o.ReadSecret()
	fmt.Fprintln(o.Stdout)
	if err != nil {
		return stored{}, fmt.Errorf("claudetoken: reading token: %w", err)
	}
	tok, err := validate(line)
	if err != nil {
		return stored{}, err
	}
	// The creation date is the paste time. For an older token the expiry
	// warning comes late.
	s := stored{Token: tok, Created: o.Now().UTC()}
	if err := write(path, s); err != nil {
		return stored{}, err
	}
	return s, nil
}

func validate(line string) (string, error) {
	tok := strings.TrimSpace(line)
	if !strings.HasPrefix(tok, tokenPrefix) || len(tok) < minTokenLen || !printableASCII(tok) {
		return "", fmt.Errorf("claudetoken: input does not look like a Claude Code token (expected prefix %s, printable ASCII, at least %d characters)", tokenPrefix, minTokenLen)
	}
	return tok, nil
}

// printableASCII reports whether s has only visible ASCII, no spaces.
func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] > '~' {
			return false
		}
	}
	return true
}

// write creates the file with mode 0600 from the start. It writes a temp
// file next to the target and renames it, so a crash leaves no half file.
func write(path string, s stored) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("claudetoken: %w", err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), fileName+"-*.tmp")
	if err != nil {
		return fmt.Errorf("claudetoken: %w", err)
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("claudetoken: writing token file: %w", errors.Join(werr, serr, cerr))
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("claudetoken: %w", err)
	}
	return nil
}

func warnExpiry(w io.Writer, created, now time.Time) {
	left := created.Add(lifetime).Sub(now)
	switch {
	case left <= 0:
		fmt.Fprintln(w, "warning: the Claude Code token has expired. Delete the claude-token file to create a new one, then revoke the old token in the claude.ai settings.")
	case left < warnWindow:
		fmt.Fprintf(w, "warning: the Claude Code token expires in %d days. Delete the claude-token file to create a new one, then revoke the old token in the claude.ai settings.\n", int(left.Hours()/24))
	}
}

// runSetupToken runs the real command with the terminal attached, so the
// developer sees the browser link. Its output is not captured because it
// may be a TUI.
func runSetupToken(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "claude", "setup-token")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// Plan returns the plan of the saved Claude Code login on the host, such as
// "pro". The output of the command holds the email and the organization, so
// it never goes into an error or a log. It runs in home, not in the project
// dir, because the agent can write the project settings there.
func Plan(ctx context.Context, home string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, planTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "auth", "status")
	cmd.Dir = home
	// With the token set, the answer would not be about the saved login.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(e string) bool { return strings.HasPrefix(e, envVar+"=") })
	// A child process that keeps stdout open must not extend the timeout.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		// A timeout would only show as "signal: killed".
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("claude auth status: %w", err)
	}
	var status struct {
		SubscriptionType string `json:"subscriptionType"`
	}
	if json.Unmarshal(out, &status) != nil || status.SubscriptionType == "" {
		return "", errors.New("claude auth status: no subscriptionType in the output")
	}
	return status.SubscriptionType, nil
}

// readSecret reads one line. If in is a terminal, term.ReadPassword turns
// echo off and restores it. It fails if echo cannot be turned off.
func readSecret(in io.Reader) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		b, err := term.ReadPassword(int(f.Fd()))
		return string(b), err
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	return line, nil
}

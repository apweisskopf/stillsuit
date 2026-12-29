package ghproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// ghCmd is the gh binary. Tests replace it.
var ghCmd = "gh"

// ReadToken reads the current github.com token from gh.
type ReadToken func(ctx context.Context) (string, error)

// TokenFromGH reads the github.com token with `gh auth token`. The token is
// never part of an error. The returned ReadToken reads it again later, for
// the account that is active now, so a `gh auth switch` does not change it.
//
// The account is not pinned when gh is older than 2.40, which has no --user
// flag, or when gh takes the token from an env variable, which --user would
// skip.
func TokenFromGH(ctx context.Context) (string, ReadToken, error) {
	if user := ghUser(ctx); user != "" {
		read := func(ctx context.Context) (string, error) { return ghToken(ctx, "--user", user) }
		if tok, err := read(ctx); err == nil {
			return tok, read, nil
		}
	}
	read := func(ctx context.Context) (string, error) { return ghToken(ctx) }
	tok, err := read(ctx)
	if err != nil {
		return "", nil, err
	}
	return tok, read, nil
}

// ghUser returns the active github.com account of gh, or "" when it is not
// known or not used.
func ghUser(ctx context.Context) string {
	if os.Getenv("GH_TOKEN") != "" || os.Getenv("GITHUB_TOKEN") != "" {
		return ""
	}
	out, err := exec.CommandContext(ctx, ghCmd, "config", "get", "--host", "github.com", "user").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func ghToken(ctx context.Context, extra ...string) (string, error) {
	args := append([]string{"auth", "token", "--hostname", "github.com"}, extra...)
	cmd := exec.CommandContext(ctx, ghCmd, args...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if t := strings.TrimSpace(out.String()); t != "" {
			msg = strings.ReplaceAll(msg, t, "[redacted]")
		}
		msg = clean(strings.TrimSpace(msg))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("ghproxy: gh auth token failed, run gh auth login: %s", msg)
	}
	tok := strings.TrimSpace(out.String())
	if !validToken(tok) {
		return "", errors.New("ghproxy: gh auth token returned no usable token")
	}
	return tok, nil
}

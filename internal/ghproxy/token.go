package ghproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ghCmd is the gh binary. Tests replace it.
var ghCmd = "gh"

// TokenFromGH reads the github.com token with `gh auth token`. The token is
// never part of an error.
func TokenFromGH(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, ghCmd, "auth", "token", "--hostname", "github.com")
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

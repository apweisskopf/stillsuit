package gitlab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"stillsuit/internal/config"
)

// glabCmd is the glab binary. Tests replace it.
var glabCmd = "glab"

// glabTimeout limits one glab call. A keyring that asks for an unlock
// prompt can take longer, then the call fails. Tests replace it.
var glabTimeout = 10 * time.Second

// glabTokenEnv are the env vars glab reads a token from. They are removed
// from the glab call, so the token comes from the glab login.
var glabTokenEnv = []string{"GITLAB_TOKEN", "GITLAB_ACCESS_TOKEN", "OAUTH_TOKEN"}

// HostToken reads the token for the host of g with `glab config get token
// --host`. glab keys its hosts by host name, so the context root is not
// part of the lookup. It runs in home, not in the project dir, because
// glab falls back to a repo-local config that the agent can write. The
// token is never part of an error.
func HostToken(ctx context.Context, g config.GitLab, home string) (string, error) {
	host := g.Host
	if _, err := exec.LookPath(glabCmd); errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return "", errors.New("gitlab: glab not found, the gitlab section needs it")
	}
	if fi, err := os.Stat(home); err != nil {
		return "", fmt.Errorf("gitlab: cannot run glab in the home dir: %w", err)
	} else if !fi.IsDir() {
		return "", fmt.Errorf("gitlab: cannot run glab in the home dir: %s is not a dir", home)
	}
	ctx, cancel := context.WithTimeout(ctx, glabTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, glabCmd, "config", "get", "token", "--host", host)
	cmd.Dir = home
	cmd.Env = glabEnv(os.Environ())
	// A keyring helper that glab starts may keep the pipes open.
	cmd.WaitDelay = time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("gitlab: glab config get token timed out after %s, a locked keyring can cause this", glabTimeout)
		}
		msg := stderr.String()
		if t := strings.TrimSpace(out.String()); t != "" {
			msg = strings.ReplaceAll(msg, t, "[redacted]")
		}
		msg = clean(strings.TrimSpace(msg))
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("gitlab: glab config get token failed: %s", msg)
	}
	tok := strings.TrimSpace(out.String())
	if tok == "" {
		// glab login splits host/root into the host and its subfolder.
		return "", fmt.Errorf("gitlab: glab has no token for %s, run glab auth login --hostname %s", host, g.Loaded())
	}
	if !validToken(tok) {
		return "", fmt.Errorf("gitlab: glab returned a token for %s with a space or a character outside printable ASCII", host)
	}
	return tok, nil
}

// glabEnv returns env without the token vars of glab.
func glabEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(glabTokenEnv, k) {
			out = append(out, kv)
		}
	}
	return out
}

// clean keeps text on one printable ASCII line of at most 200 bytes.
func clean(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			b.WriteByte('?')
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

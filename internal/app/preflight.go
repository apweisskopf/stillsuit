package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"stillsuit/internal/container"
	"stillsuit/internal/session"
)

// claudeTokenFile is the token file name inside the config dir, see
// claudetoken.
const claudeTokenFile = "claude-token"

// env is what preflight and the container sweep need from the host.
type env struct {
	lookPath func(name string) (string, error)
	// run runs a command with a timeout and returns its combined output.
	run  func(ctx context.Context, name string, args ...string) (string, error)
	stat func(path string) (os.FileInfo, error)
}

func hostEnv() env {
	return env{
		lookPath: exec.LookPath,
		run: func(ctx context.Context, name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			return string(out), err
		},
		stat: os.Stat,
	}
}

func realPreflight(ctx context.Context, o Options) error {
	return preflight(ctx, hostEnv(), o)
}

// preflight checks the host before any side effect or slow step. It
// returns one line per problem.
func preflight(ctx context.Context, e env, o Options) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if o.ProxyCAFile != "" {
		if _, err := e.stat(o.ProxyCAFile); err != nil {
			add("proxy_ca_file %s: %v", o.ProxyCAFile, err)
		}
	}
	if _, err := e.lookPath("podman"); err != nil {
		add("podman not found in PATH, install podman")
	} else if out, err := e.run(ctx, "podman", "info"); err != nil {
		add("podman is not usable, is the podman machine or service running? %s", lastLine(out, err))
	}
	if _, err := e.lookPath("gh"); err != nil {
		add("gh not found in PATH, install the GitHub CLI")
	} else if out, err := e.run(ctx, "gh", "auth", "status", "--hostname", "github.com"); err != nil {
		add("gh is not logged in to github.com, run gh auth login: %s", lastLine(out, err))
	}
	if len(o.AWSProfiles) > 0 {
		if _, err := e.lookPath("aws"); err != nil {
			add("aws not found in PATH but AWS profiles are set, install the AWS CLI")
		}
	}
	if _, err := e.stat(filepath.Join(o.ConfigDir, claudeTokenFile)); err != nil {
		if _, err := e.lookPath("claude"); err != nil {
			add("claude not found in PATH, it is needed once to create the token")
		}
	}
	return errors.Join(errs...)
}

// lastLine returns the last non-empty line of out, or err if there is none.
func lastLine(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
		return l
	}
	return err.Error()
}

// sweepContainers removes containers left by crashed runs and returns their
// names. A container is a leftover if the session dir named by its label
// has no live lock.
func sweepContainers(home string) ([]string, error) {
	e := hostEnv()
	ctx := context.Background()
	out, err := e.run(ctx, "podman", "ps", "-a", "--filter", "label="+container.LabelSession,
		"--format", `{{.Names}} {{index .Labels "`+container.LabelSession+`"}}`)
	if err != nil {
		return nil, fmt.Errorf("podman ps: %v: %s", err, strings.TrimSpace(out))
	}
	return removeOrphans(home, parsePs(out), removeContainer)
}

// labelled is a container with a session label.
type labelled struct{ name, session string }

// parsePs reads the output of the podman ps format above.
func parsePs(out string) []labelled {
	var l []labelled
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			l = append(l, labelled{f[0], f[1]})
		}
	}
	return l
}

// removeOrphans removes the containers whose session is dead. It continues
// after an error and returns the errors joined.
func removeOrphans(home string, cs []labelled, remove func(name string) error) ([]string, error) {
	var removed []string
	var errs []error
	for _, c := range cs {
		if !session.Orphaned(home, c.session) {
			continue
		}
		if err := remove(c.name); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, c.name)
	}
	return removed, errors.Join(errs...)
}

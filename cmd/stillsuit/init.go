package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"stillsuit/internal/config"
	"stillsuit/internal/picker"
)

// initFile is the shape of the config file that init writes.
type initFile struct {
	Egress []string            `json:"egress"`
	GitHub []config.GitHubRule `json:"github,omitempty"`
	GitLab *initGitLab         `json:"gitlab,omitempty"`
}

type initGitLab struct {
	Host  string              `json:"host"`
	Rules []config.GitLabRule `json:"rules,omitempty"`
}

// The answers of the menus. The first one is the default, the cursor of
// the picker starts there.
var (
	initAccess  = []string{config.PermRead, config.PermWrite, "none"}
	initNetwork = []string{"listed hosts only", "everything, also your local network"}
)

// initEgress are the hosts of Claude Code and of the GitHub downloads of
// mise.
var initEgress = []string{"api.anthropic.com:443", "github.com:443", "api.github.com:443", "release-assets.githubusercontent.com:443"}

// runInit creates the default config file from a few questions, see
// docs/spec/cli.md. It never changes an existing file.
func (e *cmdEnv) runInit(ctx context.Context) error {
	path := config.Path(filepath.Join(e.Home, ".config", "stillsuit"))
	exists := failf("%s already exists, edit it by hand", path)
	// Lstat, so a symlink counts too, also a dangling one.
	if _, err := os.Lstat(path); err == nil {
		return exists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return failf("%v", err)
	}
	if !e.Interactive {
		return usagef("init asks questions, run it in a terminal")
	}

	cfg, err := e.askConfig(ctx)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	fmt.Fprintf(e.Stderr, "\n%s:\n%s\n", path, b)
	answer, err := e.prompter().askBlank(ctx, "Write this file? [Y/n] ")
	if err != nil {
		return err
	}
	if a := strings.ToLower(answer); a != "" && a != "y" && a != "yes" {
		return errAborted
	}
	if err := createFile(path, b); errors.Is(err, fs.ErrExist) {
		return exists
	} else if err != nil {
		return failf("%v", err)
	}

	fmt.Fprintf(e.Stderr, "Wrote %s\n\nNext steps:\n", path)
	if cfg.GitLab != nil {
		fmt.Fprintf(e.Stderr, "- Run glab auth login --hostname %s\n", cfg.GitLab.Host)
	}
	fmt.Fprintln(e.Stderr, "- Run stillsuit to start a session")
	if cfg.Egress[0] != "*" {
		fmt.Fprintln(e.Stderr, "- Other hosts, such as package registries, are blocked. Allow one in a running session with stillsuit add egress HOST:PORT, or add it to egress in the config file to keep it")
	}
	fmt.Fprintln(e.Stderr, "- For AWS, TFC, SSH and MCP see the README")
	return nil
}

// askConfig asks the questions and returns the file to write.
func (e *cmdEnv) askConfig(ctx context.Context) (initFile, error) {
	cfg := initFile{Egress: slices.Clone(initEgress)}
	choose := func(title string, items []string) (string, error) {
		i, err := e.menu(ctx, picker.Config{Title: title, Items: items})
		if err != nil {
			return "", err
		}
		return items[i], nil
	}
	fmt.Fprintln(e.Stderr, "A rule for the current repo applies to the repo of whatever dir you start stillsuit in.")

	perm, err := choose("GitHub access to the current repo (origin)?", initAccess)
	if err != nil {
		return cfg, err
	}
	if perm != "none" {
		cfg.GitHub = []config.GitHubRule{{Match: config.PlaceholderOrigin, Permissions: perm}}
	}

	host, err := e.prompter().askBlank(ctx, "Self-hosted GitLab host (empty for none): ")
	if err != nil {
		return cfg, err
	}
	if host != "" {
		gl, err := config.ParseGitLabHost(host)
		if err != nil {
			return cfg, usagef("%v", err)
		}
		cfg.GitLab = &initGitLab{Host: gl.Loaded()}
		perm, err := choose("GitLab access to the current repo (origin)?", initAccess)
		if err != nil {
			return cfg, err
		}
		// Without a rule the section stays, so add gitlab works in a
		// session.
		if perm != "none" {
			cfg.GitLab.Rules = []config.GitLabRule{{Match: config.PlaceholderOrigin, Permissions: perm}}
		}
		// The host has no port, GitLab is reached on 443.
		if entry := gl.Host + ":443"; !slices.Contains(cfg.Egress, entry) {
			cfg.Egress = append(cfg.Egress, entry)
		}
	}

	network, err := choose("Network access?", initNetwork)
	if err != nil {
		return cfg, err
	}
	if network != initNetwork[0] {
		cfg.Egress = []string{"*"}
	}
	return cfg, nil
}

// createFile creates path with mode 0600, and its dir with mode 0700. The
// data goes to a temp file first, which is then linked to path. So path is
// never partial, and an existing path is not replaced.
func createFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// CreateTemp uses mode 0600.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}

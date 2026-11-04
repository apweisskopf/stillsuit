// Command stillsuit runs Claude Code in a container.
package main

import (
	"context"
	"fmt"
	"os"
	"syscall"

	"stillsuit/internal/app"
	"stillsuit/internal/config"
	"stillsuit/internal/ghproxy"
)

// version is set at release build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// os.Exit skips defers, so run returns the code and all cleanup is
	// done before.
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	args, err := parseArgs(argv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stillsuit:", err)
		return 2
	}
	if args.Help {
		fmt.Fprint(os.Stdout, usage)
		fmt.Fprintf(os.Stdout, "\nVersion: %s\n", version)
		return 0
	}
	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stillsuit:", err)
		return 1
	}
	cfg, err := loadConfig(dir, args.Config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "stillsuit:", err)
		return 1
	}
	project, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stillsuit:", err)
		return 1
	}

	ctx, stop := app.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	code, err := app.Run(ctx, app.Options{
		ConfigDir:   dir,
		ProjectDir:  project,
		AddDirs:     args.AddDirs,
		AWSProfiles: resolveProfiles(cfg.AWSProfiles, args.AWSProfiles),
		SSHHosts:    resolveSSHHosts(cfg.SSHHosts, args.SSHHosts),
		ProxyCAFile: cfg.ProxyCAFile,
		GitHubRules: ghproxy.RulesFromConfig(cfg),
		GitLab:      cfg.GitLab,
		Rebuild:     args.Rebuild,
		RebuildAll:  args.RebuildAll,
		ClaudeArgs:  args.ClaudeArgs,
		Version:     version,
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		// So a second signal ends the process while the cleanup runs.
		Release: stop,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "stillsuit:", err)
		if code == 0 {
			code = 1
		}
	}
	return code
}

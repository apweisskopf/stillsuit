// Command stillsuit runs Claude Code in a container.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"stillsuit/internal/app"
	"stillsuit/internal/config"
	"stillsuit/internal/control"
	"stillsuit/internal/dirmount"
	"stillsuit/internal/ghproxy"
	"stillsuit/internal/picker"
)

// version is set at release build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	// The session runs this binary as the dir mount helper. The env var
	// switches it into helper mode before any argument parsing.
	if os.Getenv(dirmount.EnvHelper) == "1" {
		os.Exit(dirmount.HelperMain(os.Stdin, os.Stdout))
	}
	// os.Exit skips defers, so run returns the code and all cleanup is
	// done before.
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	if startsCommand(argv) {
		return runCommandMain(argv)
	}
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
		ConfigDir:    dir,
		ProjectDir:   project,
		AddDirs:      args.AddDirs,
		AWSProfiles:  resolve(cfg.AWSProfiles, args.AWSProfiles),
		SSHHosts:     resolveSSHHosts(cfg.SSHHosts, args.SSHHosts),
		TFCTeams:     resolve(cfg.TFCTeams, args.TFCTeams),
		ProxyCAFile:  cfg.ProxyCAFile,
		GitHubRules:  ghproxy.RulesFromConfig(cfg),
		GitLab:       cfg.GitLab,
		MCPServers:   cfg.MCPServers,
		Egress:       cfg.Egress,
		EgressOpen:   cfg.EgressOpen,
		AutoEgress:   cfg.AutoEgress,
		ConfigFile:   cfg.Path,
		RebuildImage: args.RebuildImage,
		RebuildMise:  args.RebuildMise,
		RebuildAll:   args.RebuildAll,
		ClaudeArgs:   args.ClaudeArgs,
		Version:      version,
		FormatList:   formatList,
		Stdin:        os.Stdin,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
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

// startsCommand reports whether argv is a command line. A reserved word
// counts only as the first argument.
func startsCommand(argv []string) bool {
	return len(argv) > 0 && isCommandWord(argv[0])
}

// runCommandMain runs a command, mostly on a running session. Only login
// reads the config. init creates it.
func runCommandMain(argv []string) int {
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stillsuit:", err)
		return 1
	}
	tty := func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
	e := &cmdEnv{
		Stdin:       os.Stdin,
		Stdout:      os.Stdout,
		Stderr:      os.Stderr,
		Home:        home,
		Client:      &control.Client{Version: version},
		Interactive: tty(os.Stdin) && tty(os.Stderr),
		TTY:         tty(os.Stdin) && tty(os.Stdout),
		EUID:        os.Geteuid(),
		UID:         os.Getuid(),
		GID:         os.Getgid(),
		Getenv:      os.Getenv,
		Picker: func(ctx context.Context, cfg picker.Config) (int, error) {
			return picker.Run(ctx, os.Stdin, os.Stderr, cfg)
		},
	}
	// Ctrl-C ends a wait or a prompt with exit code 130. login also ends
	// with 130 on SIGTERM and SIGHUP.
	sigs := []os.Signal{os.Interrupt}
	if argv[0] == "login" {
		sigs = append(sigs, syscall.SIGTERM, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), sigs...)
	defer stop()
	return runCommand(ctx, e, argv)
}

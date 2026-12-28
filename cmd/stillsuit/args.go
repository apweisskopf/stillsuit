package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"stillsuit/internal/config"
)

// Args is the parsed command line.
type Args struct {
	// AddDirs are the --add-dir values as given, in order.
	AddDirs     []string
	AWSProfiles []string
	// SSHHosts are the --ssh-host values in order, checked but with
	// duplicates.
	SSHHosts []config.SSHHost
	// TFCTeams are the --tfc-team values in order, without duplicates.
	TFCTeams []config.TFCTeam
	// Config is the --config value as given. Empty means the default path.
	Config string
	// RebuildImage and RebuildAll force an image rebuild. RebuildAll wins.
	RebuildImage bool
	RebuildAll   bool
	// RebuildMise wipes and refills the mise volume of the project dir.
	RebuildMise bool
	Help        bool
	// ClaudeArgs are the args after a bare "--", unchanged and in order.
	ClaudeArgs []string
}

// parseArgs takes the stillsuit flags out of args. Only the args after a
// bare "--" go to claude, nothing there is parsed. Any other argument
// before "--" is refused, so a claude flag such as --version is not taken
// for a stillsuit one.
func parseArgs(args []string) (Args, error) {
	var a Args
	// addDirAt is the index of the last --add-dir value, or -1.
	addDirAt := -1
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			a.ClaudeArgs = append(a.ClaudeArgs, args[i+1:]...)
			return a, nil
		case arg == "-h" || arg == "--help":
			a.Help = true
			return a, nil
		case arg == "--rebuild" || strings.HasPrefix(arg, "--rebuild="):
			return a, errors.New("--rebuild is removed, use --rebuild-image, --rebuild-all or --rebuild-mise")
		case arg == "--rebuild-image":
			a.RebuildImage = true
		case arg == "--rebuild-all":
			a.RebuildAll = true
		case arg == "--rebuild-mise":
			a.RebuildMise = true
		case strings.HasPrefix(arg, "--rebuild-image="),
			strings.HasPrefix(arg, "--rebuild-all="),
			strings.HasPrefix(arg, "--rebuild-mise="):
			return a, fmt.Errorf("%s takes no value", arg[:strings.Index(arg, "=")])
		case arg == "--add-dir":
			if i+1 >= len(args) {
				return a, errors.New("--add-dir needs a value")
			}
			i++
			if err := checkAddDir(args[i]); err != nil {
				return a, err
			}
			a.AddDirs = append(a.AddDirs, args[i])
			addDirAt = i
		case strings.HasPrefix(arg, "--add-dir="):
			v := strings.TrimPrefix(arg, "--add-dir=")
			if err := checkAddDir(v); err != nil {
				return a, err
			}
			a.AddDirs = append(a.AddDirs, v)
			addDirAt = i
		case arg == "--aws-profile":
			if i+1 >= len(args) {
				return a, errors.New("--aws-profile needs a value")
			}
			i++
			if err := checkProfile(args[i]); err != nil {
				return a, err
			}
			a.AWSProfiles = append(a.AWSProfiles, args[i])
		case arg == "--ssh-host":
			if i+1 >= len(args) {
				return a, errors.New("--ssh-host needs a value")
			}
			i++
			if err := a.addSSHHost(args[i]); err != nil {
				return a, err
			}
		case strings.HasPrefix(arg, "--ssh-host="):
			if err := a.addSSHHost(strings.TrimPrefix(arg, "--ssh-host=")); err != nil {
				return a, err
			}
		case arg == "--tfc-team":
			if i+1 >= len(args) {
				return a, errors.New("--tfc-team needs a value")
			}
			i++
			if err := a.addTFCTeam(args[i]); err != nil {
				return a, err
			}
		case strings.HasPrefix(arg, "--tfc-team="):
			if err := a.addTFCTeam(strings.TrimPrefix(arg, "--tfc-team=")); err != nil {
				return a, err
			}
		case arg == "--config":
			if i+1 >= len(args) {
				return a, errors.New("--config needs a value")
			}
			i++
			if err := a.setConfig(args[i]); err != nil {
				return a, err
			}
		case strings.HasPrefix(arg, "--config="):
			if err := a.setConfig(strings.TrimPrefix(arg, "--config=")); err != nil {
				return a, err
			}
		case strings.HasPrefix(arg, "--aws-profile="):
			v := strings.TrimPrefix(arg, "--aws-profile=")
			if err := checkProfile(v); err != nil {
				return a, err
			}
			a.AWSProfiles = append(a.AWSProfiles, v)
		default:
			msg := fmt.Sprintf("unknown argument %q. Only args after -- go to claude", arg)
			if addDirAt >= 0 && i == addDirAt+1 {
				msg = fmt.Sprintf("--add-dir takes one value, repeat the flag for more dirs. Unknown argument %q. Only args after -- go to claude", arg)
			}
			return a, errors.New(msg)
		}
	}
	return a, nil
}

// checkProfile refuses an empty value and a value that looks like a flag.
func checkProfile(v string) error {
	if v == "" || strings.HasPrefix(v, "-") {
		return fmt.Errorf("--aws-profile needs a profile name, got %q", v)
	}
	return nil
}

// addSSHHost refuses an empty value, a value that looks like a flag and
// one that breaks the SSH host rules.
func (a *Args) addSSHHost(v string) error {
	if v == "" || strings.HasPrefix(v, "-") {
		return fmt.Errorf("--ssh-host needs USER@HOST or USER@HOST:PORT, got %q", v)
	}
	h, err := config.ParseSSHHost(v)
	if err != nil {
		return fmt.Errorf("--ssh-host %q: %w", v, err)
	}
	a.SSHHosts = append(a.SSHHosts, h)
	return nil
}

// addTFCTeam refuses a value that breaks the team name rule. A duplicate
// counts once.
func (a *Args) addTFCTeam(v string) error {
	t, err := config.ParseTFCTeam(v)
	if err != nil {
		return fmt.Errorf("--tfc-team %q: %w", v, err)
	}
	if !slices.Contains(a.TFCTeams, t) {
		a.TFCTeams = append(a.TFCTeams, t)
	}
	return nil
}

// checkAddDir refuses an empty value and a value that looks like a flag.
func checkAddDir(v string) error {
	if v == "" {
		return errors.New("--add-dir needs a dir path")
	}
	if strings.HasPrefix(v, "-") {
		return fmt.Errorf("--add-dir needs a dir path, got %q. Write ./%s for a dir whose name starts with -", v, v)
	}
	return nil
}

// setConfig refuses an empty value and a second --config.
func (a *Args) setConfig(v string) error {
	if v == "" {
		return errors.New("--config needs a file path")
	}
	if a.Config != "" {
		return errors.New("--config given twice")
	}
	a.Config = v
	return nil
}

// loadConfig reads the file given with --config, or the default file in dir
// when flag is empty. Only the default file may be missing.
func loadConfig(dir, flag string) (config.Config, error) {
	if flag == "" {
		return config.Load(config.Path(dir), false)
	}
	path, err := config.ExpandPath(flag)
	if err != nil {
		return config.Config{}, err
	}
	return config.Load(path, true)
}

// resolve returns the values from the flags if there are any, else the
// ones from the config. A duplicate flag counts once.
func resolve[T comparable](cfg, flags []T) []T {
	if len(flags) == 0 {
		return cfg
	}
	var out []T
	seen := map[T]bool{}
	for _, v := range flags {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// resolveSSHHosts returns the SSH hosts from the flags if there are any,
// else the ones from the config. A duplicate flag counts once.
func resolveSSHHosts(cfg, flags []config.SSHHost) []config.SSHHost {
	if len(flags) == 0 {
		return cfg
	}
	return config.DedupSSHHosts(flags)
}

const usage = `Usage: stillsuit [stillsuit flags] [-- claude args...]
       stillsuit COMMAND ...

Runs Claude Code in a container for the current directory.

Commands change or reach a running session. COMMAND is the first argument.
Run stillsuit COMMAND -h for the usage of one.
  ps      List the running sessions.
  list    Show what a session has: AWS, GitHub, GitLab, SSH and dirs.
  add     Give a session more of a kind (aws, github or ssh).
  remove  Take something away from a session.
  exec    Run a shell or a command in the container of a session.
  prune   Remove the mise volumes that are no longer needed.
  login   Log in to a remote MCP server of the config file.
  init    Create the config file by answering a few questions.

Stillsuit flags:
  --add-dir PATH      Mount this dir too and give it to claude. Read-only by
                      default, PATH:rw mounts it read-write. Takes one path.
                      Repeat for more.
  --aws-profile NAME  Give the session credentials for this AWS profile.
                      Repeat for more. Replaces aws_profiles from the config.
  --ssh-host USER@HOST
                      Allow SSH logins as USER on HOST through the host
                      ssh-agent. USER@HOST:PORT works too. Repeat for more.
                      Replaces ssh_hosts from the config.
  --tfc-team ORG/TEAM
                      Give the session a token for this TFC team.
                      Repeat for more. Replaces tfc_teams from the config.
  --config PATH       Read the config from this file instead of
                      ~/.config/stillsuit/config.json. The file must exist.
  --rebuild-image     Rebuild the image to get the newest gh, glab, Claude
                      Code and mise. Other layers come from the cache.
  --rebuild-all       Rebuild every layer of the image, also the Debian
                      packages and the AWS CLI.
  --rebuild-mise      Wipe and refill the mise tools of this project dir.
  -h, --help          Show this text.

Stillsuit flags go before "--". Everything after "--" goes to claude
unchanged, for example: stillsuit --rebuild-image -- -p "fix it"
Any other argument before "--" is refused.
`

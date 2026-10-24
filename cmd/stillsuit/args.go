package main

import (
	"errors"
	"fmt"
	"strings"
)

// Args is the parsed command line.
type Args struct {
	AWSProfiles []string
	Rebuild     bool
	Help        bool
	// ClaudeArgs go to claude unchanged and in order.
	ClaudeArgs []string
}

// parseArgs takes the stillsuit flags out of args. Everything else is kept
// for claude. After a bare "--", nothing is parsed. Mixed order is allowed,
// so a claude flag value that looks like a stillsuit flag needs "--" in
// front of it.
func parseArgs(args []string) (Args, error) {
	var a Args
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			a.ClaudeArgs = append(a.ClaudeArgs, args[i:]...)
			return a, nil
		case arg == "-h" || arg == "--help":
			a.Help = true
			return a, nil
		case arg == "--bare":
			// --bare ignores CLAUDE_CODE_OAUTH_TOKEN, so claude would
			// start without a login.
			return a, errors.New("--bare is not supported, it ignores the Claude token")
		case arg == "--rebuild":
			a.Rebuild = true
		case arg == "--aws-profile":
			if i+1 >= len(args) {
				return a, errors.New("--aws-profile needs a value")
			}
			i++
			if err := checkProfile(args[i]); err != nil {
				return a, err
			}
			a.AWSProfiles = append(a.AWSProfiles, args[i])
		case strings.HasPrefix(arg, "--aws-profile="):
			v := strings.TrimPrefix(arg, "--aws-profile=")
			if err := checkProfile(v); err != nil {
				return a, err
			}
			a.AWSProfiles = append(a.AWSProfiles, v)
		default:
			a.ClaudeArgs = append(a.ClaudeArgs, arg)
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

// resolveProfiles returns the profiles from the flags if there are any,
// else the ones from the config.
func resolveProfiles(cfg, flags []string) []string {
	if len(flags) > 0 {
		return flags
	}
	return cfg
}

const usage = `Usage: stillsuit [stillsuit flags] [claude args]

Runs Claude Code in a container for the current directory.

Stillsuit flags:
  --aws-profile NAME  Give the session credentials for this AWS profile.
                      Repeat for more. Replaces aws_profiles from the config.
  --rebuild           Rebuild the image.
  -h, --help          Show this text.

Everything else goes to claude unchanged. Stillsuit flags can be mixed with
claude args. Put "--" in front of a claude arg that looks like a stillsuit
flag, for example: stillsuit -p -- --rebuild

--bare is refused, it ignores the Claude token.
`

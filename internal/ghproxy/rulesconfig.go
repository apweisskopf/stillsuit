package ghproxy

import (
	"stillsuit/internal/config"
	"stillsuit/internal/ghproxy/rules"
)

// RulesFromConfig turns the github section of the config into the access
// rules for Config.Rules. The order of the list is kept, because the
// first matching rule wins. A missing section stays missing, so the
// proxy denies all GitHub access but clone and fetch of public repos.
func RulesFromConfig(c config.Config) rules.Config {
	out := rules.Config{HasSection: c.HasGitHub}
	for _, r := range c.GitHub {
		// config has checked the name. An unknown name grants nothing.
		out.Rules = append(out.Rules, rules.Rule{Match: r.Match, Permission: rules.Permission(r.Permissions)})
	}
	return out
}

package app

import (
	"context"
	"fmt"
	"strings"

	"stillsuit/internal/config"
	"stillsuit/internal/currentrepo"
	"stillsuit/internal/ghproxy/rules"
	"stillsuit/internal/gitlab"
)

// repoResult is what the pin check found about the current dir. The remotes
// are read once. The default grants come from them, so the agent cannot
// change a remote between the check and the grant.
type repoResult struct {
	// remotes are the remotes git reported. Empty when git did not run,
	// failed, or the dir is no repo.
	remotes []currentrepo.Remote
	// gitErr is why git gave nothing. The start goes on without a default
	// grant.
	gitErr error
	// sshCheckErr is why the container view of the remote URLs failed. The
	// SSH remote check is then skipped. Grants and pins do not change.
	sshCheckErr error
	// write adds the entry of a first start to the pins file and returns
	// the lines to print. Nil when there is nothing to write.
	write func() ([]string, error)
}

// realRepoCheck reads the remotes of the project dir and compares them with
// the pins file, see currentrepo.Pins.Check. The only side effect is the
// fix of a loose mode of the pins file. A changed remote is an error.
func realRepoCheck(ctx context.Context, o Options) (repoResult, error) {
	p := currentrepo.Pins{Dir: o.ConfigDir, Home: o.Home, Warn: o.Stderr}
	st, err := p.Check(ctx, o.ProjectDir, repoConfig(o))
	if err != nil {
		return repoResult{}, err
	}
	r := repoResult{remotes: st.Repo.Remotes, gitErr: st.GitErr, sshCheckErr: st.Repo.ContainerErr}
	if st.FirstStart() {
		r.write = st.Write
	}
	return r, nil
}

// repoConfig is the part of the config that the current repo needs. The
// GitLab levels count only with a gitlab section.
func repoConfig(o Options) config.Config {
	return config.Config{CurrentRepo: o.CurrentRepo, GitLab: o.GitLab}
}

// defaultGrants holds the default grants of the current repo, ready for the
// GitHub proxy and the GitLab mint, and the lines for the user.
type defaultGrants struct {
	github []rules.DefaultGrant
	gitlab []gitlab.DefaultGrant
	// lines are the GitHub default lines and the GitLab hint, for stderr and
	// the log, without prefix. The GitLab default lines come from the mint.
	lines []string
	// ignored are log lines, one per remote URL that points at no forge.
	ignored []string
	// sets are the placeholder sets per forge, see currentrepo.Sets.
	sets map[currentrepo.Forge]map[string][]string
	// setLines are log lines, one per placeholder and forge with its set.
	// GitLab lines only with a gitlab section.
	setLines []string
	// warnings are for stderr and the log, without prefix, one per SSH
	// remote URL that git in the session cannot use.
	warnings []string
}

// buildDefaults turns the remotes into default grants. Levels of "no" are
// dropped. A GitHub repo that a config rule matches gets a grant for the
// proxy, but no line, the rule decides. Remote names and URLs are escaped.
func buildDefaults(remotes []currentrepo.Remote, sshCheckErr error, o Options) defaultGrants {
	var d defaultGrants
	grants, ignored := currentrepo.Grants(remotes, repoConfig(o))
	d.sets = currentrepo.Sets(grants)
	d.setLines = setLines(d.sets, o.GitLab != nil)
	// The placeholder rules take part in the matching.
	ghRules := o.GitHubRules
	ghRules.Sets = d.sets[currentrepo.GitHub]
	for _, ig := range ignored {
		d.ignored = append(d.ignored, fmt.Sprintf("ignored remote %s %s: %s",
			currentrepo.EscapeName(ig.Remote), currentrepo.EscapeURL(currentrepo.StripURL(ig.URL)), ig.Reason))
	}
	for _, g := range grants {
		if g.Level == config.LevelNo {
			continue
		}
		name := currentrepo.EscapeName(g.Remote)
		switch g.Repo.Forge {
		case currentrepo.GitHub:
			d.github = append(d.github, rules.DefaultGrant{Repo: g.Repo.Path, Permission: rules.Permission(g.Level), Remote: name})
			if !ruleMatches(ghRules, g.Repo.Path) {
				d.lines = append(d.lines, fmt.Sprintf("default github %s for %s (remote %s)", g.Level, g.Repo.Path, name))
			}
		case currentrepo.GitLab:
			d.gitlab = append(d.gitlab, gitlab.DefaultGrant{Path: g.Repo.Path, Level: g.Level, Remote: name})
		}
	}
	d.lines = append(d.lines, gitlabHints(remotes, o)...)
	if sshCheckErr != nil {
		d.warnings = append(d.warnings, fmt.Sprintf("current repo: %v, SSH remote check skipped", sshCheckErr))
	}
	for _, w := range currentrepo.SSHWarnings(remotes, repoConfig(o), o.SSHHosts) {
		d.warnings = append(d.warnings, fmt.Sprintf("remote %s uses the SSH URL %s, which git in the session cannot use. Switch the remote to HTTPS with `git remote set-url`.",
			currentrepo.EscapeName(w.Remote), currentrepo.EscapeURL(currentrepo.StripURL(w.URL))))
	}
	return d
}

// gitlabHints returns one hint line per remote host when the config has no
// gitlab section. GitLab support is off then, so such a host gets nothing.
// Nothing is granted. No hint when both GitLab levels are "no".
func gitlabHints(remotes []currentrepo.Remote, o Options) []string {
	if !currentrepo.HintLevel(repoConfig(o)) {
		return nil
	}
	var lines []string
	for _, h := range currentrepo.HintHosts(remotes) {
		lines = append(lines, fmt.Sprintf("GitLab support is off, so remote host %s gets no access. Set gitlab.host in the config to turn it on.", currentrepo.EscapeURL(h)))
	}
	return lines
}

// ruleMatches reports whether a rule of the config matches repo.
func ruleMatches(c rules.Config, repo string) bool {
	if !c.HasSection {
		return false
	}
	_, _, ok := c.Find(repo)
	return ok
}

// setLines returns one line per placeholder and forge with its set, for
// the log. The GitLab lines need a gitlab section.
func setLines(sets map[currentrepo.Forge]map[string][]string, withGitLab bool) []string {
	forges := []currentrepo.Forge{currentrepo.GitHub}
	if withGitLab {
		forges = append(forges, currentrepo.GitLab)
	}
	var lines []string
	for _, f := range forges {
		for _, p := range config.Placeholders {
			set := "none"
			if len(sets[f][p]) > 0 {
				set = strings.Join(sets[f][p], ", ")
			}
			lines = append(lines, fmt.Sprintf("current repo: %s %s = %s", f, p, set))
		}
	}
	return lines
}

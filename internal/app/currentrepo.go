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
// are read once. The placeholder sets come from them, so the agent cannot
// change a remote between the check and the sets.
type repoResult struct {
	// remotes are the remotes git reported. Empty when git did not run,
	// failed, or the dir is no repo.
	remotes []currentrepo.Remote
	// gitErr is why git gave nothing. The start goes on with empty
	// placeholder sets.
	gitErr error
	// sshCheckErr is why the container view of the remote URLs failed. The
	// SSH remote check is then skipped. Sets and pins do not change.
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

// repoConfig is the part of the config that the current repo needs.
func repoConfig(o Options) config.Config {
	return config.Config{GitLab: o.GitLab}
}

// repoInfo holds what the start knows about the repos of the current dir,
// ready for the GitHub proxy and the GitLab mint, and the lines for the
// user.
type repoInfo struct {
	// gitlab are the GitLab projects for the start lines of the mint.
	gitlab []gitlab.Repo
	// lines are the GitHub start lines and the GitLab hint, for stderr and
	// the log, without prefix. The GitLab start lines come from the mint.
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

// buildRepoInfo turns the remotes into the placeholder sets and the start
// lines. Each GitHub repo gets one line with the rule that decides, also
// when it gets no access. Remote names and URLs are escaped.
func buildRepoInfo(remotes []currentrepo.Remote, sshCheckErr error, o Options) repoInfo {
	var d repoInfo
	repos, ignored := currentrepo.Repos(remotes, o.GitLab)
	d.sets = currentrepo.Sets(repos)
	d.setLines = setLines(d.sets, o.GitLab != nil)
	// The placeholder rules take part in the matching.
	ghRules := o.GitHubRules
	ghRules.Sets = d.sets[currentrepo.GitHub]
	for _, ig := range ignored {
		d.ignored = append(d.ignored, fmt.Sprintf("ignored remote %s %s: %s",
			currentrepo.EscapeName(ig.Remote), currentrepo.EscapeURL(currentrepo.StripURL(ig.URL)), ig.Reason))
	}
	for _, r := range repos {
		name := currentrepo.EscapeName(r.Remote)
		switch r.Repo.Forge {
		case currentrepo.GitHub:
			d.lines = append(d.lines, githubLine(ghRules, r.Repo.Path, name))
		case currentrepo.GitLab:
			d.gitlab = append(d.gitlab, gitlab.Repo{Path: r.Repo.Path, Remote: name})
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

// githubLine is the start line of one GitHub repo: the level and the
// first config rule that matches, or why the repo gets no access. remote
// is escaped.
func githubLine(c rules.Config, repo, remote string) string {
	head := "github no access for " + repo + " (remote " + remote + "), "
	if !c.HasSection {
		return head + "no github section"
	}
	n, r, ok := c.Find(repo)
	if !ok {
		return head + "no github rule matches"
	}
	return fmt.Sprintf("github %s for %s (remote %s), rule %d (%s)", string(r.Permission), repo, remote, n, rules.ToPrintable(r.Match))
}

// gitlabHints returns one hint line per remote host when the config has no
// gitlab section. GitLab support is off then, so such a host gets nothing.
func gitlabHints(remotes []currentrepo.Remote, o Options) []string {
	if o.GitLab != nil {
		return nil
	}
	var lines []string
	for _, h := range currentrepo.HintHosts(remotes) {
		lines = append(lines, fmt.Sprintf("GitLab support is off, so remote host %s gets no access. Set gitlab.host in the config to turn it on.", currentrepo.EscapeURL(h)))
	}
	return lines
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

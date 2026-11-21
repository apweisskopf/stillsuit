package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// mintedIDs returns the project ids of the read and write scopes of the
// one mint request.
func mintedIDs(t *testing.T, f *fakeGitLab) (read, write []int64) {
	t.Helper()
	mints := f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")
	if root := f.root; root != "" {
		mints = f.requestsTo(http.MethodPost, "/"+root+"/api/v4/user/personal_access_tokens")
	}
	if len(mints) != 1 {
		t.Fatalf("%d mints", len(mints))
	}
	var body mintRequest
	if err := json.Unmarshal(mints[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	for _, s := range body.GranularScopes {
		if s.Access != "selected_memberships" {
			continue
		}
		if slices.Contains(s.Permissions, "push_code") {
			write = s.ProjectIDs
		} else {
			read = s.ProjectIDs
		}
	}
	return read, write
}

func noMint(t *testing.T, f *fakeGitLab) {
	t.Helper()
	if n := len(f.requestsTo(http.MethodPost, "/api/v4/user/personal_access_tokens")); n != 0 {
		t.Errorf("%d mints", n)
	}
}

// TestStartRepoLines checks the start line of each project of the current
// repo: the level and the rule that decides, or why it gets no access.
func TestStartRepoLines(t *testing.T) {
	repos := []Repo{{Path: "Team/App", Remote: "origin"}, {Path: "team/gone", Remote: "up"}, {Path: "zz/x", Remote: `"a b"`}}
	sets := map[string][]string{"@origin": {"team/app"}, "@remotes": {"team/app", "team/gone", "zz/x"}}
	for _, tc := range []struct {
		name  string
		root  string
		rules []ruleArg
		want  string
	}{
		{"placeholder and plain rule", "", []ruleArg{{"@origin", "write"}, {"team/*", "read"}},
			"stillsuit: gitlab write for Team/App (remote origin), rule 1 (@origin)\n" +
				"stillsuit: gitlab no access for team/gone (remote up), not in project list\n" +
				"stillsuit: gitlab no access for zz/x (remote \"a b\"), no gitlab rule matches\n"},
		// The paths never hold the context root, nor does the project list.
		{"context root", "git", []ruleArg{{"team/app", "read"}, {"@remotes", "write"}},
			"stillsuit: gitlab read for Team/App (remote origin), rule 1 (team/app)\n" +
				"stillsuit: gitlab no access for team/gone (remote up), not in project list\n" +
				"stillsuit: gitlab no access for zz/x (remote \"a b\"), not in project list\n" +
				"stillsuit: warning: gitlab: rule 2 (@remotes) matches no project\n"},
		// No list without a rule that can match. Every project gets the
		// line all the same.
		{"no rules", "", nil,
			"stillsuit: gitlab no access for Team/App (remote origin), no gitlab rule matches\n" +
				"stillsuit: gitlab no access for team/gone (remote up), no gitlab rule matches\n" +
				"stillsuit: gitlab no access for zz/x (remote \"a b\"), no gitlab rule matches\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGitLab(t)
			f.root = tc.root
			f.addNamed(project{4, "team/app"}, project{5, "team/lib"})
			var stderr bytes.Buffer
			var log syncBuffer
			cfg := f.testConfig(t, &log)
			for _, r := range tc.rules {
				cfg.GitLab.Rules = append(cfg.GitLab.Rules, rule(r[0], r[1]))
			}
			cfg.Sets, cfg.Repos, cfg.Stderr = sets, repos, &stderr
			if _, err := Start(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			if stderr.String() != tc.want {
				t.Errorf("stderr %q", stderr.String())
			}
			for _, line := range strings.Split(strings.TrimSuffix(tc.want, "\n"), "\n") {
				line = strings.TrimPrefix(strings.TrimPrefix(line, "stillsuit: "), "warning: ")
				if !strings.Contains(log.String(), line+"\n") {
					t.Errorf("log has no %q:\n%s", line, log.String())
				}
			}
		})
	}
}

// The remote arrives escaped and cut. It is never cut again, so the
// closing quote and the marker stay.
func TestRepoLineLongRemoteNotCut(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "g/p"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil, rule("g/p", "read"))
	cfg.Stderr = &stderr
	remote := `"` + strings.Repeat(`\x80`, 64) + `"...`
	if len(remote) <= 200 {
		t.Fatalf("remote too short: %d", len(remote))
	}
	cfg.Repos = []Repo{{Path: "g/p", Remote: remote}}
	if _, err := Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	want := "stillsuit: gitlab read for g/p (remote " + remote + "), rule 1 (g/p)\n"
	if stderr.String() != want {
		t.Errorf("stderr %q", stderr.String())
	}
}

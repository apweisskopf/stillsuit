package gitlab

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"stillsuit/internal/control"
)

// TestStartPlaceholders checks the mint step 2 with placeholder rules:
// the first match decides, a placeholder whose projects are not in the
// list gets the usual warning, and an unresolved one gets none.
func TestStartPlaceholders(t *testing.T) {
	for _, tc := range []struct {
		name        string
		root        string
		rules       []ruleArg
		sets        map[string][]string
		read, write []int64
		stderr      string
	}{
		{"first match", "", []ruleArg{{"@origin", "write"}, {"@remotes", "read"}},
			map[string][]string{"@origin": {"Team/App"}, "@remotes": {"team/app", "other/x", "gone/y"}},
			[]int64{6}, []int64{4}, ""},
		// The sets never hold the context root, nor does the project list.
		{"context root", "git", []ruleArg{{"@origin", "write"}},
			map[string][]string{"@origin": {"team/app"}},
			nil, []int64{4}, ""},
		{"wildcard first", "", []ruleArg{{"team/*", "read"}, {"@origin", "write"}},
			map[string][]string{"@origin": {"team/app"}},
			[]int64{4, 5}, nil, "stillsuit: warning: gitlab: rule 2 (@origin) matches no project\n"},
		{"not in list", "", []ruleArg{{"@origin", "write"}, {"team/*", "read"}},
			map[string][]string{"@origin": {"gone/y"}},
			[]int64{4, 5}, nil, "stillsuit: warning: gitlab: rule 1 (@origin) matches no project\n"},
		// Matches nothing, keeps its number, no warning.
		{"unresolved", "", []ruleArg{{"@origin", "write"}, {"team/*", "read"}, {"nobody/*", "read"}},
			map[string][]string{"@origin": nil},
			[]int64{4, 5}, nil, "stillsuit: warning: gitlab: rule 3 (nobody/*) matches no project\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeGitLab(t)
			f.root = tc.root
			f.addNamed(project{4, "team/app"}, project{5, "team/lib"}, project{6, "other/x"})
			var stderr bytes.Buffer
			cfg := f.testConfig(t, nil)
			for _, r := range tc.rules {
				cfg.GitLab.Rules = append(cfg.GitLab.Rules, rule(r[0], r[1]))
			}
			cfg.Sets = tc.sets
			cfg.Stderr = &stderr
			if _, err := Start(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			read, write := mintedIDs(t, f)
			if !slices.Equal(read, tc.read) || !slices.Equal(write, tc.write) {
				t.Errorf("read %v write %v", read, write)
			}
			if stderr.String() != tc.stderr {
				t.Errorf("stderr %q", stderr.String())
			}
		})
	}
}

// TestStartUnresolvedOnly checks a start outside a GitLab repo with only
// placeholder rules: no project list, no mint, no warning.
func TestStartUnresolvedOnly(t *testing.T) {
	f := newFakeGitLab(t)
	f.addNamed(project{4, "team/app"})
	var stderr bytes.Buffer
	cfg := f.testConfig(t, nil, rule("@remotes", "read"))
	cfg.Stderr = &stderr
	tok, err := Start(context.Background(), cfg)
	if tok != nil || err != nil {
		t.Fatalf("got %v %v", tok, err)
	}
	noMint(t, f)
	if n := len(f.requestsTo(http.MethodGet, listPath)); n != 0 {
		t.Errorf("%d project lists", n)
	}
	if stderr.String() != "" {
		t.Errorf("stderr %q", stderr.String())
	}
}

// TestChangePlaceholders checks add and remove of placeholder rules. They
// resolve against the sets of the start.
func TestChangePlaceholders(t *testing.T) {
	sets := map[string][]string{"@origin": {"team/app"}, "@remotes": {"team/app", "other/x"}}
	lt := startLiveSets(t, sets, ruleArg{"@origin", "read"})
	if got := lt.lastMintIDs(); !slices.EqualFunc(got, [][]int64{{4}}, slices.Equal) {
		t.Fatalf("start mint %v", got)
	}

	// Added at the end, @remotes takes only what @origin leaves.
	res, err := lt.add("@remotes", "write", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Number != 2 || res.Read != 1 || res.Write != 1 {
		t.Errorf("add %+v", res)
	}

	// A remove can widen access: team/app now gets write.
	rr, err := lt.remove("@origin")
	if err != nil {
		t.Fatal(err)
	}
	if rr.Write != 2 || rr.Read != 0 {
		t.Errorf("remove %+v", rr)
	}
	if got := lt.rules(); len(got) != 1 || got[0].Match != "@remotes" {
		t.Errorf("rules %+v", got)
	}

	// An unresolved placeholder matches no project, like any new rule.
	lt2 := startLiveSets(t, map[string][]string{"@origin": nil}, ruleArg{"team/app", "read"})
	_, err = lt2.add("@origin", "write", false)
	lt2.failCode(err, "control: fail add gitlab @origin reason=no-project")

	// A bad placeholder is a usage error, for add and for remove.
	for _, call := range []func() error{
		func() error { _, err := lt.add("@Origin", "read", false); return err },
		func() error { _, err := lt.remove("@upstream"); return err },
	} {
		var ce *control.Error
		if err := call(); !errors.As(err, &ce) || ce.Code != control.CodeUsage || !strings.Contains(ce.Message, "unknown placeholder") {
			t.Errorf("got %v", err)
		}
	}
}

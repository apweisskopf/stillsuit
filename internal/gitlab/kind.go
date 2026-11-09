package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"stillsuit/internal/config"
	"stillsuit/internal/control"
)

// Sources of a rule in the session list.
const (
	// SourceConfig is a rule from the gitlab section of the config.
	SourceConfig = "config"
	// SourceAdded is a rule added with stillsuit add gitlab.
	SourceAdded = "added"
)

// AddArgs is the payload of add gitlab.
type AddArgs struct {
	Match       string `json:"match"`
	Permissions string `json:"permissions"`
	// Last puts the rule at the end of the list instead of the front.
	Last bool `json:"last,omitempty"`
}

// AddResult is the answer to add gitlab.
type AddResult struct {
	// Number is the number of the new rule, counted from 1.
	Number int `json:"number"`
	// Rule is the new rule.
	Rule ListRule `json:"rule"`
	// Replaced are the rules with the same match that the add removed.
	Replaced []ListRule `json:"replaced,omitempty"`
	// Read and Write are the numbers of projects per permission set of
	// the new token.
	Read  int `json:"read"`
	Write int `json:"write"`
	// Warnings are the warnings of the change, for example a failed
	// revoke of the old token with its name and id. The command prints
	// them to stderr.
	Warnings []string `json:"warnings,omitempty"`
}

// RemoveArgs is the payload of remove gitlab.
type RemoveArgs struct {
	Matches []string `json:"matches"`
}

// RemoveResult is the answer to remove gitlab.
type RemoveResult struct {
	// Removed are the rules that the remove took, in list order.
	Removed []ListRule `json:"removed"`
	// Read and Write are the numbers of projects per permission set of
	// the new token. Both are 0 when no project is left.
	Read  int `json:"read"`
	Write int `json:"write"`
	// NoProject is true when no project is left, so nothing was minted and
	// the session has no GitLab token.
	NoProject bool `json:"no_project,omitempty"`
	// Warnings are the warnings of the change, see AddResult.
	Warnings []string `json:"warnings,omitempty"`
}

// ListItems is the list of gitlab. Rules are in order, so rule n is
// Rules[n-1].
type ListItems struct {
	// Section is false when the session has no gitlab section.
	Section bool       `json:"section"`
	Rules   []ListRule `json:"rules"`
	// Defaults are the default grants whose project is in the project
	// list. They have no number.
	Defaults []ListDefault `json:"defaults,omitempty"`
}

// ListRule is one rule of the gitlab section.
type ListRule struct {
	Match       string `json:"match"`
	Permissions string `json:"permissions"`
	// Source is SourceConfig or SourceAdded.
	Source string `json:"source"`
}

// ListDefault is one default grant that applies to a project of the
// project list.
type ListDefault struct {
	// Path is the project path, already escaped.
	Path        string `json:"path"`
	Permissions string `json:"permissions"`
	// Remote is the remote name, already escaped.
	Remote string `json:"remote"`
}

// NewKind returns the gitlab kind of a session without a Live: one with
// no gitlab section. It lists only. A change fails with exit code 1 and a
// fail line in log. gl is nil without a gitlab section. defaults are the
// ones that Config.OnDefaults got. A session with a section uses its Live
// as the kind, see Open.
func NewKind(gl *config.GitLab, defaults []ListDefault, log io.Writer) control.Kind {
	if log == nil {
		log = io.Discard
	}
	k := &gitlabKind{defaults: slices.Clone(defaults), log: log}
	if gl != nil {
		k.section = true
		for _, r := range gl.Rules {
			k.rules = append(k.rules, ListRule{Match: r.Match, Permissions: r.Permissions, Source: SourceConfig})
		}
	}
	return k
}

type gitlabKind struct {
	section  bool
	rules    []ListRule
	defaults []ListDefault
	log      io.Writer
}

func (k *gitlabKind) Add(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, k.cannot("add")
}

func (k *gitlabKind) Remove(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, k.cannot("remove")
}

// NoSection is the failure text when the session has no gitlab section.
// The host commands use it too.
const NoSection = "the session has no gitlab section. Add one to the config and start a new session"

func (k *gitlabKind) cannot(op string) error {
	if !k.section {
		fmt.Fprintf(k.log, "control: fail %s gitlab reason=no-gitlab-section\n", op)
		return control.FailedError(NoSection)
	}
	fmt.Fprintf(k.log, "control: fail %s gitlab reason=no-gitlab\n", op)
	return control.FailedError("gitlab cannot be changed in this session")
}

func (k *gitlabKind) List() (json.RawMessage, error) {
	out := ListItems{Section: k.section, Rules: slices.Clone(k.rules), Defaults: k.defaults}
	if out.Rules == nil {
		out.Rules = []ListRule{}
	}
	return json.Marshal(out)
}

// Count is the number of rules. ok is false without a gitlab section.
func (k *gitlabKind) Count() (int, bool) { return len(k.rules), k.section }

// DefaultCount is the number of default lines for ps.
func (k *gitlabKind) DefaultCount() int { return len(k.defaults) }

// listDefaults returns the default grants for the list: a level of read or
// write, and a project that is in the project list. The first default of a
// project wins. A rule does not hide the line, as with github. The path
// and the remote are escaped as in the start line.
func listDefaults(ds []DefaultGrant, projects []project) []ListDefault {
	var out []ListDefault
	for _, d := range firstDefaults(ds) {
		if projectIndex(projects, d.Path) < 0 {
			continue
		}
		out = append(out, ListDefault{Path: clean(d.Path), Permissions: d.Level, Remote: d.Remote})
	}
	return out
}

// Package rules decides whether a GitHub request is allowed. It has
// no I/O, so it is easy to test.
//
// Decide applies the request tables of the GitHub proxy and the access
// rules from the config. Some requests need a second call:
//   - a GraphQL mutation needs the repo behind a node id
//   - a GraphQL query with node ids (node, nodes, isRequired) needs the
//     repos behind them
//   - a git push needs its ref commands
//
// Decide says so in Decision.Pending. The caller gets the missing piece,
// puts it into the Request and calls Decide again.
//
// Everything not listed is denied.
package rules

import (
	"strconv"
	"strings"
)

const (
	hostGit     = "github.com"
	hostAPI     = "api.github.com"
	hostUploads = "uploads.github.com"

	// maxGraphQLBody caps the body we are willing to parse.
	maxGraphQLBody = 1 << 20

	// MaxGraphQLBody is the largest GraphQL body Decide accepts.
	MaxGraphQLBody = maxGraphQLBody

	// denyPrefix starts every denial text.
	denyPrefix = "stillsuit: denied by GitHub proxy: "
)

// Permission is the name of a permission set.
type Permission string

const (
	// PermRead allows clone and fetch, REST reads and GraphQL queries.
	PermRead Permission = "read"
	// PermWrite allows everything in PermRead plus the write rules.
	PermWrite Permission = "write"
)

// grants reports whether p covers need. An unknown name grants nothing.
func (p Permission) grants(need Permission) bool {
	switch p {
	case PermWrite:
		return need == PermRead || need == PermWrite
	case PermRead:
		return need == PermRead
	}
	return false
}

// Rule is one entry of the github section of the config.
type Rule struct {
	// Match is "owner/repo". A "*" stands for any run of characters,
	// also none, inside one name. A match that starts with "@" is a
	// placeholder, see Config.Sets.
	Match      string
	Permission Permission
}

// DefaultGrant is the level of one repo behind a remote of the current
// dir. It applies only when no rule matches the repo.
type DefaultGrant struct {
	// Repo is "owner/repo". It is compared without case.
	Repo string
	// Permission is PermRead or PermWrite. Any other value, for example
	// "no", grants nothing, and the repo counts as one with no default.
	Permission Permission
	// Remote is the remote name for deny texts, already escaped.
	Remote string
}

// Config is the github section of the config plus the default grants.
type Config struct {
	// HasSection is false when the config has no github section.
	HasSection bool
	// Rules are checked in order, the first match wins.
	Rules []Rule
	// Defaults are checked after the rules. They hold one entry per
	// repo. Should a repo appear twice, the first entry decides.
	Defaults []DefaultGrant
	// Sets holds the repos of each placeholder, keyed by the placeholder,
	// for example "@origin". They are fixed at start.
	Sets map[string][]string
}

// Request is what the proxy knows about one request.
type Request struct {
	Method string
	// Host is the CONNECT host.
	Host string
	// Path is the escaped URL path, Query the raw query string.
	Path  string
	Query string
	// Body is the request body, needed for GraphQL. May be nil.
	Body []byte
	// HasBody is true when the request has a body or may have one: a
	// Content-Length other than 0, or any Transfer-Encoding.
	HasBody bool
	// ContentType holds every Content-Type header value, needed for
	// GraphQL. A missing header is nil.
	ContentType []string
	// ContentEncoding holds every Content-Encoding header value.
	ContentEncoding []string
	// Node is the result of the lookup that a GraphQL mutation needs.
	// Set it only after Decide returned NeedLookup.
	Node *Node
	// Nodes is the result of the lookup that a GraphQL query with node
	// ids needs, one entry per id of Lookup.IDs. Set it only after
	// Decide returned NeedLookup.
	Nodes []*Node
	// Push holds the ref commands of a git push. Set it only after
	// Decide returned NeedPush.
	Push *Push
}

// Pending says what Decide still needs before it can allow a request.
type Pending int

const (
	// Done means the decision is final.
	Done Pending = iota
	// NeedLookup means a GraphQL mutation needs the repo behind
	// Decision.Lookup. Look it up, set Request.Node and call Decide again.
	NeedLookup
	// NeedPush means a git push needs its ref commands. Read them with
	// ReadPush, set Request.Push and call Decide again.
	NeedPush
)

// Decision is the result of Decide. Allow is false while something is
// pending, so a caller that only looks at Allow denies.
type Decision struct {
	Allow bool
	// Rule names the matched rule, or the rule that denied.
	Rule string
	// Reason is the 403 body on deny. It is empty on allow.
	Reason string
	// Project is true when a GraphQL query is denied because it selects
	// projectItems or projectCards. The proxy then sends Reason as a JSON
	// message that gh ignores, see ruleProject.
	Project bool
	// Repo is "owner/repo" when the request is tied to a repo.
	Repo string
	// Cfg is the number of the matching config rule, counted from 1.
	// It is 0 when no rule matched or none was looked at.
	Cfg int
	// Default is true when the default grant decided. Cfg is then 0.
	Default bool
	// Cfgs holds the config rule number of each root of an allowed
	// GraphQL query tied to repos, in document order. 0 stands for the
	// default grant. Cfg and Default are those of the first.
	Cfgs []int
	// Need is the missing permission when that caused the deny.
	Need Permission
	// Pending is Done for a final decision.
	Pending Pending
	// Lookup is set when Pending is NeedLookup.
	Lookup *Lookup
}

// target is a request that passed the request checks and matched a
// table row. The access rules decide the rest.
type target struct {
	rule string
	need Permission
	// repo is "owner/repo", or empty for a repo-less read.
	repo string
	// what is the request in denial texts, like "GET /user".
	what string
	// roots is set for a GraphQL query: each root field with its repo,
	// empty for a repo-less root, or its node ids.
	roots []rootRef
	// mut is set for a GraphQL mutation.
	mut *mutation
	// node is the node id the repo came from, for a node root of a query
	// or a mutation. A deny for a repo with no rule names the node, not
	// the repo, so the 403 does not tell the client the repo of any node
	// id. The repo goes to the log in the lookup line.
	node string
	// push is set for POST git-receive-pack.
	push bool
}

// Decide applies the rules in the order of the spec:
//  1. request checks (host, path, headers)
//  2. never allowed
//  3. the table lookup
//  4. the node lookup of a GraphQL mutation or query
//  5. the config rule, then the default grant
//  6. the permission
//  7. the body checks of a push
func Decide(req Request, cfg Config) Decision {
	host, ok := githubHost(req.Host)
	if !ok {
		return denyText("host", "host "+sanitize(req.Host)+" is not a GitHub host")
	}
	var t target
	var d *Decision
	switch host {
	case hostGit:
		t, d = classifyGit(req)
	case hostAPI:
		t, d = classifyAPI(req)
	default:
		t, d = classifyUploads(req)
	}
	if d != nil {
		return *d
	}
	return decideTarget(req, cfg, t)
}

// decideTarget runs steps 4 to 7 for a request that a table lists.
func decideTarget(req Request, cfg Config, t target) Decision {
	// 4. node lookup
	if t.mut != nil {
		if !cfg.anyGrants(PermWrite) && !cfg.anyDefaultGrants(PermWrite) {
			d := denyText(t.rule, t.what+" needs permission write, no rule grants write")
			d.Need = PermWrite
			return d
		}
		if req.Node == nil {
			return Decision{Rule: t.rule, Pending: NeedLookup, Lookup: t.mut.lookup()}
		}
		repo, why := t.mut.resolve(req.Node)
		if why != "" {
			return denyRepoUnknown(t.what, why)
		}
		t.repo, t.node = repo, t.mut.id
	}

	// 4 for a GraphQL query with node ids, then 5 and 6 for each root
	if len(t.roots) > 0 {
		if ids := t.nodeIDs(); len(ids) > 0 {
			// Same text as a repo-less read with nothing to match.
			if (!cfg.HasSection || len(cfg.Rules) == 0) && !cfg.anyDefaultGrants(PermRead) {
				if !cfg.HasSection {
					return denyText(t.rule, t.what+", no github section in the config")
				}
				return denyText(t.rule, t.what+", no github rule matches")
			}
			if req.Nodes == nil {
				return Decision{Rule: t.rule, Pending: NeedLookup, Lookup: &Lookup{IDs: ids,
					Types: []NodeType{NodeIssue, NodePullRequest}}}
			}
		}
		return decideRoots(req, cfg, t)
	}

	// 5. config rule, then the default grant
	if t.repo == "" {
		// Only reads can be repo-less.
		if t.need != PermRead {
			return denyNoRule(t.rule, t.what, "")
		}
		if (cfg.HasSection && len(cfg.Rules) > 0) || cfg.anyDefaultGrants(PermRead) {
			return Decision{Allow: true, Rule: t.rule}
		}
		if !cfg.HasSection {
			return denyText(t.rule, t.what+", no github section in the config")
		}
		return denyText(t.rule, t.what+", no github rule matches")
	}
	// grant is the permission that decides, by is its name in deny texts.
	var grant Permission
	var by string
	n, rule, ok := 0, Rule{}, false
	if cfg.HasSection {
		n, rule, ok = cfg.Find(t.repo)
	}
	def, hasDef := DefaultGrant{}, false
	if ok {
		grant = rule.Permission
		by = "rule " + strconv.Itoa(n) + " (" + sanitize(rule.Match) + ")"
	} else if def, hasDef = cfg.findDefault(t.repo); hasDef {
		grant = def.Permission
		by = "the default for remote " + ToPrintable(def.Remote)
	} else {
		text := t.what + ", no github rule matches " + t.repo
		if t.node != "" {
			text = t.what + ", no github rule matches the repo of node " + ToPrintable(t.node)
		}
		if !cfg.HasSection {
			text = t.what + ", no github section in the config"
		}
		d := denyText(t.rule, text)
		d.Repo = t.repo
		return d
	}
	mark := func(d Decision) Decision {
		d.Repo, d.Cfg, d.Default = t.repo, n, hasDef
		return d
	}

	// 6. permission
	if !grant.grants(t.need) {
		d := denyText(t.rule, t.what+" needs permission "+string(t.need)+", "+by+
			" grants "+sanitize(string(grant)))
		d.Need = t.need
		return mark(d)
	}

	// 7. push body
	if t.push {
		if req.Push == nil {
			return mark(Decision{Rule: t.rule, Pending: NeedPush})
		}
		if d := checkPush(req.Push, t); d != nil {
			return mark(*d)
		}
	}
	return mark(Decision{Allow: true, Rule: t.rule})
}

// githubHost lowercases the host and strips an optional ":443". It
// matches exactly, so subdomains, a trailing dot and other ports do not
// match.
func githubHost(h string) (string, bool) {
	h = strings.ToLower(h)
	h = strings.TrimSuffix(h, ":443")
	switch h {
	case hostGit, hostAPI, hostUploads:
		return h, true
	}
	return "", false
}

// what is the request as shown in denial texts: method and path, no query.
func what(req Request) string {
	return sanitize(req.Method) + " " + sanitize(req.Path)
}

func withReason(s, why string) string {
	if why != "" {
		s += ": " + why
	}
	return s
}

// denyText builds a deny decision with the common prefix.
func denyText(rule, text string) Decision {
	return Decision{Rule: rule, Reason: denyPrefix + text}
}

// denyNoRule is for a request that no table lists.
func denyNoRule(rule, what, why string) Decision {
	return denyText(rule, withReason("no rule allows "+what, why))
}

// denyNever is for a request in the never allowed list.
func denyNever(what, why string) Decision {
	return denyText("never", withReason(what+" is never allowed", why))
}

// denyRepoUnknown is for a request that cannot be tied to a repo.
func denyRepoUnknown(what, why string) Decision {
	return denyText("repo-unknown", withReason(what+", could not tie the request to a repo", why))
}

// sanitize keeps log and 403 text on one printable ASCII line.
func sanitize(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
	return ToPrintable(s)
}

// ToPrintable replaces every byte outside printable ASCII with "?". It
// does not cut, so an escaped remote name stays whole.
func ToPrintable(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			b.WriteByte('?')
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

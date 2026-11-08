package rules

import (
	"encoding/json"
	"strconv"

	"github.com/vektah/gqlparser/v2/ast"
)

// Limits of a GraphQL document after fragments are expanded.
const (
	maxGraphQLDepth  = 25
	maxGraphQLFields = 10000
)

// queryRoot is the place of the root fields of a query. Root fields
// have their own rules, see gqlCheck.root.
var queryRoot = &place{typ: "Query"}

// expansion is what a selection set expands to.
type expansion struct {
	// fields counts the fields after fragments are expanded.
	fields int
	// depth is how deep fields nest. The fields of the set itself are 1.
	depth int
	// roots are the repos of the root fields, "" for a repo-less root.
	// Only set at the root of a query.
	roots []string
}

// add merges o into e. It returns why not when the fields get too many.
func (e *expansion) add(o expansion) string {
	e.fields += o.fields
	if e.fields > maxGraphQLFields {
		return "more than " + strconv.Itoa(maxGraphQLFields) + " fields"
	}
	e.depth = max(e.depth, o.depth)
	e.roots = append(e.roots, o.roots...)
	return ""
}

// gqlCheck checks the selections of one document against a table.
type gqlCheck struct {
	tbl   table
	frags map[string]*ast.FragmentDefinition
	// vars are the request variables. nil when there are none or they
	// are not an object.
	vars map[string]json.RawMessage
	// memo holds what a fragment expands to at a place, keyed by
	// fragment name and path. So a fragment spread many times is
	// walked once per place.
	memo map[[2]string]expansion
}

// checkQuery checks every query of doc against the root fields and the
// field allowlist in tbl. It returns the repo of each root field in
// document order, "" for a repo-less root, or why the document is
// denied.
func checkQuery(doc *ast.QueryDocument, rawVars json.RawMessage, tbl table) ([]string, string) {
	c, why := newGQLCheck(doc, rawVars, tbl)
	if why != "" {
		return nil, why
	}
	var all expansion
	for _, op := range doc.Operations {
		if len(op.Directives) > 0 {
			return nil, "directives are not allowed on an operation"
		}
		for _, v := range op.VariableDefinitions {
			if len(v.Directives) > 0 {
				return nil, "directives are not allowed on a variable definition"
			}
		}
		e, why := c.walk(op.SelectionSet, queryRoot, "", queryRoot.typ)
		if why == "" {
			why = all.add(e)
		}
		if why != "" {
			return nil, why
		}
	}
	if all.depth > maxGraphQLDepth {
		return nil, "fields nest deeper than " + strconv.Itoa(maxGraphQLDepth)
	}
	return all.roots, ""
}

// checkPayload checks the selection of a mutation root field against
// tbl. Its first place is the payload type of the mutation.
func checkPayload(doc *ast.QueryDocument, f *ast.Field, tbl table) string {
	c, why := newGQLCheck(doc, nil, tbl)
	if why != "" {
		return why
	}
	e, why := c.below(f, payloadType(f.Name), "Mutation")
	if why != "" {
		return why
	}
	if e.depth > maxGraphQLDepth {
		return "fields nest deeper than " + strconv.Itoa(maxGraphQLDepth)
	}
	return ""
}

// newGQLCheck applies the fragment rules to the whole document: no
// duplicate, undefined, cyclic or unused fragments.
func newGQLCheck(doc *ast.QueryDocument, rawVars json.RawMessage, tbl table) (*gqlCheck, string) {
	c := &gqlCheck{tbl: tbl, frags: map[string]*ast.FragmentDefinition{}, memo: map[[2]string]expansion{}}
	// A bad variables value only matters when an argument needs it.
	_ = json.Unmarshal(rawVars, &c.vars)

	uses := map[string][]string{}
	for _, f := range doc.Fragments {
		if c.frags[f.Name] != nil {
			return nil, "fragment " + sanitize(f.Name) + " is defined twice"
		}
		if len(f.Directives) > 0 {
			return nil, "directives are not allowed on a fragment definition"
		}
		c.frags[f.Name] = f
		uses[f.Name] = spreads(f.SelectionSet, nil)
	}
	var fromOps []string
	for _, op := range doc.Operations {
		fromOps = spreads(op.SelectionSet, fromOps)
	}
	for _, names := range append([][]string{fromOps}, mapValues(uses)...) {
		for _, n := range names {
			if c.frags[n] == nil {
				return nil, "fragment " + sanitize(n) + " is not defined"
			}
		}
	}

	// Depth first search: a fragment seen again while it is on the path
	// spreads itself.
	const (
		onPath = 1
		done   = 2
	)
	state := map[string]int{}
	var visit func(n string) string
	visit = func(n string) string {
		switch state[n] {
		case onPath:
			return "fragment " + sanitize(n) + " spreads itself"
		case done:
			return ""
		}
		state[n] = onPath
		for _, m := range uses[n] {
			if why := visit(m); why != "" {
				return why
			}
		}
		state[n] = done
		return ""
	}
	for _, f := range doc.Fragments {
		if why := visit(f.Name); why != "" {
			return nil, why
		}
	}

	// A fragment is used when an operation reaches it.
	used := map[string]bool{}
	var mark func(n string)
	mark = func(n string) {
		if used[n] {
			return
		}
		used[n] = true
		for _, m := range uses[n] {
			mark(m)
		}
	}
	for _, n := range fromOps {
		mark(n)
	}
	for _, f := range doc.Fragments {
		if !used[f.Name] {
			return nil, "fragment " + sanitize(f.Name) + " is never used"
		}
	}
	return c, ""
}

// spreads appends the names of all fragment spreads in set, at any
// depth, to out.
func spreads(set ast.SelectionSet, out []string) []string {
	for _, sel := range set {
		switch s := sel.(type) {
		case *ast.Field:
			out = spreads(s.SelectionSet, out)
		case *ast.InlineFragment:
			out = spreads(s.SelectionSet, out)
		case *ast.FragmentSpread:
			out = append(out, s.Name)
		}
	}
	return out
}

func mapValues(m map[string][]string) [][]string {
	out := make([][]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// walk checks a selection set at a place. path is the path of the place
// and typ the type in scope, which a fragment can narrow.
func (c *gqlCheck) walk(set ast.SelectionSet, at *place, path, typ string) (expansion, string) {
	var e expansion
	for _, sel := range set {
		var sub expansion
		var why string
		switch s := sel.(type) {
		case *ast.Field:
			why = checkDirectives(s.Directives)
			if why == "" && at == queryRoot {
				sub, why = c.root(s)
			} else if why == "" {
				sub, why = c.field(s, at, path, typ)
			}
		case *ast.InlineFragment:
			why = checkDirectives(s.Directives)
			cond := s.TypeCondition
			if why == "" && cond != "" {
				why = at.allows(cond, path)
			}
			if cond == "" {
				cond = typ
			}
			if why == "" {
				sub, why = c.walk(s.SelectionSet, at, path, cond)
			}
		case *ast.FragmentSpread:
			why = checkDirectives(s.Directives)
			if why == "" {
				sub, why = c.spread(s.Name, at, path)
			}
		default:
			why = "unknown selection"
		}
		if why == "" {
			why = e.add(sub)
		}
		if why != "" {
			return expansion{}, why
		}
	}
	return e, ""
}

// spread checks a fragment again at every place it is used.
func (c *gqlCheck) spread(name string, at *place, path string) (expansion, string) {
	def := c.frags[name]
	if def == nil {
		return expansion{}, "fragment " + sanitize(name) + " is not defined"
	}
	if why := at.allows(def.TypeCondition, path); why != "" {
		return expansion{}, why
	}
	key := [2]string{name, path}
	if e, ok := c.memo[key]; ok {
		return e, ""
	}
	e, why := c.walk(def.SelectionSet, at, path, def.TypeCondition)
	if why != "" {
		return expansion{}, why
	}
	c.memo[key] = e
	return e, ""
}

// allows reports why a fragment on cond may not be used at this place.
func (p *place) allows(cond, path string) string {
	if cond == p.typ || p.conds[cond] {
		return ""
	}
	if path == "" {
		path = "the root"
	}
	return "fragment on " + sanitize(cond) + " is not allowed at " + sanitize(path)
}

// checkDirectives allows only @include and @skip. They can only leave
// fields out.
func checkDirectives(ds ast.DirectiveList) string {
	for _, d := range ds {
		if d.Name != "include" && d.Name != "skip" {
			return "directive @" + sanitize(d.Name) + " is not allowed"
		}
	}
	return ""
}

// root checks a root field of a query and returns its repo.
func (c *gqlCheck) root(f *ast.Field) (expansion, string) {
	var repo, why string
	switch f.Name {
	case "repository":
		repo, why = c.repoArgs(f)
	case "viewer":
		if len(f.Arguments) > 0 {
			why = "viewer takes no arguments"
		}
	case "__type":
		why = typeArgs(f)
	case "__typename":
		if len(f.Arguments) > 0 || len(f.SelectionSet) > 0 {
			return expansion{}, "__typename takes no arguments and no selection"
		}
		return expansion{fields: 1, depth: 1, roots: []string{""}}, ""
	default:
		// node, nodes and search need a node lookup or a search check.
		// They are not allowed yet.
		return expansion{}, "root field " + sanitize(f.Name) + " is not allowed"
	}
	if why != "" {
		return expansion{}, why
	}
	e, why := c.below(f, f.Name, queryRoot.typ)
	if why != "" {
		return expansion{}, why
	}
	e.roots = []string{repo}
	return e, ""
}

// repoArgs reads owner and name of a repository root field. Each is a
// string literal or a variable that holds a string.
func (c *gqlCheck) repoArgs(f *ast.Field) (string, string) {
	var owner, name string
	var gotOwner, gotName bool
	for _, a := range f.Arguments {
		v, ok := c.stringArg(a.Value)
		switch {
		case a.Name == "owner" && !gotOwner:
			owner, gotOwner = v, ok
		case a.Name == "name" && !gotName:
			name, gotName = v, ok
		default:
			return "", "repository takes owner and name only, each once"
		}
		if !ok {
			return "", "repository " + a.Name + " must be a string literal or a string variable"
		}
	}
	if !gotOwner || !gotName {
		return "", "repository needs owner and name"
	}
	if !validOwner(owner) || !validRepo(name) {
		return "", "bad owner or repo name"
	}
	return owner + "/" + name, ""
}

// stringArg returns the string a literal or a variable holds.
func (c *gqlCheck) stringArg(v *ast.Value) (string, bool) {
	if v == nil {
		return "", false
	}
	switch v.Kind {
	case ast.StringValue:
		return v.Raw, true
	case ast.Variable:
		// A pointer, so null is not taken for an empty string.
		var s *string
		raw, ok := c.vars[v.Raw]
		if !ok || json.Unmarshal(raw, &s) != nil || s == nil {
			return "", false
		}
		return *s, true
	}
	return "", false
}

// typeArgs checks the arguments of the __type root: name only, as a
// string literal.
func typeArgs(f *ast.Field) string {
	if len(f.Arguments) != 1 || f.Arguments[0].Name != "name" ||
		f.Arguments[0].Value == nil || f.Arguments[0].Value.Kind != ast.StringValue {
		return "__type takes only name, as a string literal"
	}
	return ""
}

// field checks a field below the root against the table. The field
// takes only the arguments its place lists for it.
func (c *gqlCheck) field(f *ast.Field, at *place, path, typ string) (expansion, string) {
	if f.Name == "__typename" {
		if len(f.Arguments) > 0 || len(f.SelectionSet) > 0 {
			return expansion{}, "__typename takes no arguments and no selection"
		}
		return expansion{fields: 1, depth: 1}, ""
	}
	if !at.fields[f.Name] {
		return expansion{}, "field " + sanitize(typ) + "." + sanitize(f.Name) + " is not allowed"
	}
	for _, a := range f.Arguments {
		if !at.args[f.Name][a.Name] {
			return expansion{}, "argument " + sanitize(a.Name) + " of " + sanitize(typ) + "." + sanitize(f.Name) + " is not allowed"
		}
	}
	return c.below(f, path+"."+f.Name, typ)
}

// below counts an allowed field and walks its selection at the place
// with the path next. typ is the type the field is on, for the denial.
func (c *gqlCheck) below(f *ast.Field, next, typ string) (expansion, string) {
	e := expansion{fields: 1, depth: 1}
	if len(f.SelectionSet) == 0 {
		return e, ""
	}
	at := c.tbl[next]
	if at == nil {
		return expansion{}, "fields under " + sanitize(typ) + "." + sanitize(f.Name) + " are not allowed"
	}
	sub, why := c.walk(f.SelectionSet, at, next, at.typ)
	if why != "" {
		return expansion{}, why
	}
	e.depth += sub.depth
	if why := e.add(expansion{fields: sub.fields}); why != "" {
		return expansion{}, why
	}
	return e, ""
}

// decideRoots runs steps 5 and 6 for each root of a GraphQL query. The
// first root that fails decides. An allowed query carries one config
// rule number per root tied to a repo, 0 for the default grant.
func decideRoots(req Request, cfg Config, t target) Decision {
	allow := Decision{Allow: true, Rule: t.rule}
	for _, repo := range t.roots {
		rt := t
		rt.roots, rt.repo = nil, repo
		d := decideTarget(req, cfg, rt)
		if !d.Allow {
			return d
		}
		if repo == "" {
			continue
		}
		if allow.Repo == "" {
			allow.Repo, allow.Cfg, allow.Default = d.Repo, d.Cfg, d.Default
		}
		allow.Cfgs = append(allow.Cfgs, d.Cfg)
	}
	return allow
}

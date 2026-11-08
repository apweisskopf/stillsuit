package rules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

// gqlFields are the JSON keys we accept in a GraphQL request body.
var gqlFields = map[string]bool{"query": true, "operationName": true, "variables": true}

// NodeType is the GraphQL type of a node that a mutation or query names.
type NodeType string

const (
	NodeRepository   NodeType = "Repository"
	NodePullRequest  NodeType = "PullRequest"
	NodeIssue        NodeType = "Issue"
	NodeIssueComment NodeType = "IssueComment"
)

// Cacheable reports whether a lookup result for this type may be kept
// for the session. Issues and issue comments can move to another repo
// by transfer, so they are looked up on every request.
func (t NodeType) Cacheable() bool {
	return t == NodeRepository || t == NodePullRequest
}

// Lookup is what the proxy must resolve before a mutation or a query with
// node ids can be decided.
type Lookup struct {
	// ID is the node id from variables.input. Empty for a query.
	ID string
	// Types are the node types the mutation or query accepts.
	Types []NodeType
	// Mutation is the name of the root field, for the log. Empty for a
	// query.
	Mutation string
	// IDs are the node ids of a query, in document order, each once.
	// Empty for a mutation. Look them all up and set Request.Nodes.
	IDs []string
}

// Node is the result of a lookup.
type Node struct {
	ID   string
	Type NodeType
	// Repo is "owner/repo". Leave it empty when the lookup failed.
	Repo string
}

// mutationSpec is one row of the allowed mutation list.
type mutationSpec struct {
	idField string
	types   []NodeType
}

// mutations are the GraphQL mutations that write may allow. Anything
// else is denied.
var mutations = map[string]mutationSpec{
	"createPullRequest":             {"repositoryId", []NodeType{NodeRepository}},
	"updatePullRequest":             {"pullRequestId", []NodeType{NodePullRequest}},
	"closePullRequest":              {"pullRequestId", []NodeType{NodePullRequest}},
	"reopenPullRequest":             {"pullRequestId", []NodeType{NodePullRequest}},
	"convertPullRequestToDraft":     {"pullRequestId", []NodeType{NodePullRequest}},
	"markPullRequestReadyForReview": {"pullRequestId", []NodeType{NodePullRequest}},
	"createIssue":                   {"repositoryId", []NodeType{NodeRepository}},
	"updateIssue":                   {"id", []NodeType{NodeIssue}},
	"closeIssue":                    {"issueId", []NodeType{NodeIssue}},
	"reopenIssue":                   {"issueId", []NodeType{NodeIssue}},
	"addComment":                    {"subjectId", []NodeType{NodeIssue, NodePullRequest}},
	"updateIssueComment":            {"id", []NodeType{NodeIssueComment}},
}

// mutation is an allowed mutation that passed the shape checks.
type mutation struct {
	name  string
	id    string
	types []NodeType
}

func (m *mutation) lookup() *Lookup {
	return &Lookup{ID: m.id, Types: append([]NodeType(nil), m.types...), Mutation: m.name}
}

// resolve checks a lookup result against the mutation. It returns the
// repo, or why the request cannot be tied to one.
func (m *mutation) resolve(n *Node) (string, string) {
	if n.ID != m.id {
		return "", "lookup is for another node"
	}
	ok := false
	for _, t := range m.types {
		if n.Type == t {
			ok = true
		}
	}
	if !ok {
		return "", "node is not of the expected type"
	}
	if !validRepoName(n.Repo) {
		return "", "lookup failed"
	}
	return n.Repo, ""
}

// classifyGraphQL runs steps 1 and 3 for POST /graphql. Every failure
// is a "no rule allows" deny with rule graphql.
func classifyGraphQL(req Request) (target, *Decision) {
	w := what(req)
	fail := func(why string) (target, *Decision) {
		d := denyNoRule("graphql", w, why)
		return target{}, &d
	}

	// Some servers merge URL params with the body, so refuse any query string.
	if req.Query != "" {
		return fail("URL query parameters are not allowed on /graphql")
	}
	// A form or multipart body could carry a second query that the server
	// reads instead of the JSON one. Accept only JSON.
	if why := checkContentType(req.ContentType); why != "" {
		return fail(why)
	}
	if len(req.ContentEncoding) > 0 {
		return fail("GraphQL bodies must not use Content-Encoding")
	}
	if len(req.Body) == 0 || len(req.Body) > maxGraphQLBody {
		return fail("empty or too large GraphQL body")
	}
	fields, err := strictObject(req.Body)
	if err == nil {
		err = noDuplicateKeys(req.Body)
	}
	if err != nil {
		return fail("body is not a single JSON object: " + sanitize(err.Error()))
	}
	for k := range fields {
		if !gqlFields[k] {
			return fail("unexpected field " + sanitize(k))
		}
	}
	rawQuery, ok := fields["query"]
	if !ok {
		return fail("missing query")
	}
	var query string
	if err := json.Unmarshal(rawQuery, &query); err != nil || strings.TrimSpace(query) == "" {
		return fail("query must be a non-empty string")
	}
	if on, ok := fields["operationName"]; ok {
		var name *string
		if err := json.Unmarshal(on, &name); err != nil {
			return fail("operationName must be a string or null")
		}
	}
	doc, perr := parser.ParseQuery(&ast.Source{Name: "request", Input: query})
	if perr != nil {
		return fail("GraphQL document does not parse")
	}
	if len(doc.Operations) == 0 {
		return fail("GraphQL document has no operation")
	}
	reads := true
	for _, op := range doc.Operations {
		switch op.Operation {
		case ast.Query:
		case ast.Mutation:
			reads = false
		default:
			return fail("only query and mutation operations are allowed, found " + sanitize(string(op.Operation)))
		}
	}
	if reads {
		roots, rule, why := checkQuery(doc, fields["variables"], gqlTable)
		if why != "" {
			d := denyNoRule(rule, w, why)
			d.Project = rule == ruleProject
			return target{}, &d
		}
		return target{rule: "graphql-query", need: PermRead, what: w, roots: roots}, nil
	}
	m, why := checkMutation(doc, fields["variables"])
	if why != "" {
		return fail(why)
	}
	return target{rule: "graphql-mutation", need: PermWrite, what: w + " " + sanitize(m.name), mut: m}, nil
}

// checkMutation applies the shape checks to a document with a mutation.
// It returns the mutation, or why it is denied.
func checkMutation(doc *ast.QueryDocument, rawVars json.RawMessage) (*mutation, string) {
	if len(doc.Operations) != 1 {
		return nil, "a mutation must be the only operation"
	}
	if len(doc.Fragments) > 0 {
		return nil, "fragment definitions are not allowed with a mutation"
	}
	op := doc.Operations[0]
	if len(op.Directives) > 0 {
		return nil, "directives are not allowed on a mutation"
	}
	if len(op.SelectionSet) != 1 {
		return nil, "a mutation must have exactly one root field"
	}
	f, ok := op.SelectionSet[0].(*ast.Field)
	if !ok {
		return nil, "fragments are not allowed in the root of a mutation"
	}
	spec, ok := mutations[f.Name]
	if !ok {
		return nil, "mutation " + sanitize(f.Name) + " is not allowed"
	}
	if len(f.Directives) > 0 {
		return nil, "directives are not allowed on the root field"
	}
	if len(f.Arguments) != 1 || f.Arguments[0].Name != "input" ||
		f.Arguments[0].Value == nil || f.Arguments[0].Value.Kind != ast.Variable ||
		f.Arguments[0].Value.Raw != "input" {
		return nil, "the mutation must take exactly input: $input"
	}
	for _, v := range op.VariableDefinitions {
		if v.Variable != "input" || v.DefaultValue != nil || len(v.Directives) > 0 {
			return nil, "only the variable $input is allowed, with no default"
		}
	}
	if why := checkPayload(doc, f, gqlTable); why != "" {
		return nil, why
	}
	id, why := inputID(rawVars, spec.idField)
	if why != "" {
		return nil, why
	}
	return &mutation{name: f.Name, id: id, types: spec.types}, ""
}

// inputID reads variables.input[field]. variables may hold the key input
// only, and input must be an object.
func inputID(rawVars json.RawMessage, field string) (string, string) {
	var vars map[string]json.RawMessage
	if len(rawVars) == 0 || json.Unmarshal(rawVars, &vars) != nil || vars == nil {
		return "", "variables must be an object"
	}
	if len(vars) != 1 || vars["input"] == nil {
		return "", "variables must hold the key input only"
	}
	var input map[string]json.RawMessage
	if json.Unmarshal(vars["input"], &input) != nil || input == nil {
		return "", "variables.input must be an object"
	}
	var id string
	raw, ok := input[field]
	if !ok || json.Unmarshal(raw, &id) != nil || !validNodeID(id) {
		return "", "variables.input." + field + " must be a node id"
	}
	return id, ""
}

// validNodeID accepts a non-empty printable ASCII id with no spaces.
func validNodeID(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// checkContentType accepts exactly one Content-Type header with the value
// application/json and an optional charset=utf-8. It returns why not.
func checkContentType(values []string) string {
	if len(values) != 1 {
		return "need exactly one Content-Type header"
	}
	mt, params, err := mime.ParseMediaType(values[0])
	if err != nil || mt != "application/json" {
		return "Content-Type must be application/json"
	}
	for k, v := range params {
		if k != "charset" || !strings.EqualFold(v, "utf-8") {
			return "Content-Type must be application/json"
		}
	}
	return ""
}

// strictObject decodes body as exactly one JSON object. It rejects
// duplicate keys, trailing data and non-objects. Keys match case-sensitively.
func strictObject(body []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("not an object")
	}
	out := map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := kt.(string)
		if !ok {
			return nil, fmt.Errorf("bad key")
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out[key] = v
	}
	if _, err := dec.Token(); err != nil { // closing brace
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data")
	}
	return out, nil
}

// noDuplicateKeys walks the whole JSON value and rejects a duplicate key
// in any object at any depth. Keys are compared after unescaping.
func noDuplicateKeys(body []byte) error {
	type frame struct {
		obj       bool
		expectKey bool
		keys      map[string]bool
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var stack []*frame
	valueDone := func() {
		if n := len(stack); n > 0 && stack[n-1].obj {
			stack[n-1].expectKey = true
		}
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if n := len(stack); n > 0 && stack[n-1].obj && stack[n-1].expectKey {
			top := stack[n-1]
			if d, ok := tok.(json.Delim); ok && d == '}' {
				stack = stack[:n-1]
				valueDone()
				continue
			}
			key, ok := tok.(string)
			if !ok {
				return fmt.Errorf("bad key")
			}
			if top.keys[key] {
				return fmt.Errorf("duplicate key %q", key)
			}
			top.keys[key] = true
			top.expectKey = false
			continue
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &frame{obj: true, expectKey: true, keys: map[string]bool{}})
		case json.Delim('['):
			stack = append(stack, &frame{})
		case json.Delim(']'), json.Delim('}'):
			if len(stack) == 0 {
				return fmt.Errorf("unbalanced JSON")
			}
			stack = stack[:len(stack)-1]
			valueDone()
		default:
			valueDone()
		}
	}
}

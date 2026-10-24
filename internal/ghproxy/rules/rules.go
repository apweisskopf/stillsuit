// Package rules decides whether a GitHub request is allowed. It has
// no I/O, so it is easy to test.
//
// The MVP rules are read-only:
//   - git fetch on github.com (upload-pack only)
//   - REST GET and HEAD on api.github.com
//   - GraphQL POST on api.github.com, queries only
//
// Everything else is denied.
package rules

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net"
	"net/url"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

const (
	hostGit = "github.com"
	hostAPI = "api.github.com"

	// maxGraphQLBody caps the body we are willing to parse.
	maxGraphQLBody = 1 << 20
)

// Request is what the proxy knows about one request.
type Request struct {
	Method string
	Host   string
	// Path is the URL path, Query the raw query string.
	Path  string
	Query string
	// Body is the request body, needed for GraphQL. May be nil.
	Body []byte
	// ContentType holds every Content-Type header value, needed for
	// GraphQL. A missing header is nil.
	ContentType []string
}

// Decision is the result of Check.
type Decision struct {
	Allow bool
	// Rule names the matched rule, or the missing one on deny.
	Rule string
	// Reason is shown in the 403 body and the session log.
	Reason string
}

func allow(rule, reason string) Decision {
	return Decision{Allow: true, Rule: rule, Reason: reason}
}

// deny builds a deny decision. The reason names the missing rule.
func deny(rule string, req Request, why string) Decision {
	msg := fmt.Sprintf("stillsuit: denied by GitHub proxy, no rule allows %s %s (read-only MVP)",
		sanitize(req.Method), sanitize(req.Path))
	if why != "" {
		msg += ": " + why
	}
	return Decision{Allow: false, Rule: rule, Reason: msg}
}

// sanitize keeps log and 403 text on one printable ASCII line.
func sanitize(s string) string {
	if len(s) > 200 {
		s = s[:200]
	}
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

// Check applies the rules. It denies anything it cannot match or parse.
func Check(req Request) Decision {
	host, ok := normalizeHost(req.Host)
	if !ok {
		return deny("host", req, "host "+sanitize(req.Host)+" is not github.com or api.github.com")
	}
	if host == hostGit {
		return checkGit(req)
	}
	return checkAPI(req)
}

// normalizeHost lowercases the host and strips a port. It matches exactly,
// so subdomains and a trailing dot do not match.
func normalizeHost(h string) (string, bool) {
	h = strings.ToLower(h)
	if strings.Contains(h, ":") {
		host, port, err := net.SplitHostPort(h)
		if err != nil || port == "" {
			return "", false
		}
		h = host
	}
	if h == hostGit || h == hostAPI {
		return h, true
	}
	return "", false
}

// segments splits a path that must start with "/". It rejects empty
// segments ("//"), "." and ".." segments, backslashes, spaces, control
// and non-ASCII bytes.
func segments(p string) ([]string, bool) {
	if !strings.HasPrefix(p, "/") {
		return nil, false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x21 || c > 0x7e || c == '\\' {
			return nil, false
		}
	}
	segs := strings.Split(p[1:], "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return nil, false
		}
	}
	return segs, true
}

// validName reports whether s is a plausible GitHub owner or repo name.
// Names made only of dots or starting with ".." are refused. A single
// leading dot is fine, repos like ".github" exist.
func validName(s string) bool {
	if s == "" || strings.HasPrefix(s, "..") || strings.Trim(s, ".") == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func checkGit(req Request) Decision {
	// No percent-encoding is allowed in git paths.
	segs, ok := segments(req.Path)
	if !ok || strings.Contains(req.Path, "%") {
		return deny("git", req, "unsupported path")
	}
	// Shapes: owner/repo(.git)/info/refs and owner/repo(.git)/git-upload-pack
	if len(segs) < 3 {
		return deny("git", req, "")
	}
	owner, repo := segs[0], strings.TrimSuffix(segs[1], ".git")
	// Owners cannot start with a dot.
	if !validName(owner) || strings.HasPrefix(owner, ".") || !validName(repo) {
		return deny("git", req, "")
	}
	switch {
	case len(segs) == 4 && segs[2] == "info" && segs[3] == "refs":
		if req.Method != "GET" {
			return deny("git-info-refs", req, "")
		}
		q, err := url.ParseQuery(req.Query)
		if err != nil || len(q) != 1 || len(q["service"]) != 1 {
			return deny("git-info-refs", req, "query must be exactly service=git-upload-pack")
		}
		switch q["service"][0] {
		case "git-upload-pack":
			return allow("git-upload-pack-refs", "git fetch, ref discovery")
		case "git-receive-pack":
			return deny("git-receive-pack", req, "git push is not allowed")
		}
		return deny("git-info-refs", req, "unknown git service")
	case len(segs) == 3 && segs[2] == "git-upload-pack":
		if req.Method != "POST" {
			return deny("git-upload-pack", req, "")
		}
		// git sends no query here. Refuse one, so it cannot pick a service.
		if req.Query != "" {
			return deny("git-upload-pack", req, "query parameters are not allowed")
		}
		return allow("git-upload-pack", "git fetch")
	case len(segs) == 3 && segs[2] == "git-receive-pack":
		return deny("git-receive-pack", req, "git push is not allowed")
	}
	return deny("git", req, "")
}

func checkAPI(req Request) Decision {
	segs, ok := segments(req.Path)
	if !ok {
		return deny("rest", req, "unsupported path")
	}
	// Encoded slashes, dots and backslashes could be read differently by
	// GitHub, so refuse them.
	lp := strings.ToLower(req.Path)
	for _, enc := range []string{"%2f", "%2e", "%5c", "%00"} {
		if strings.Contains(lp, enc) {
			return deny("rest", req, "encoded path characters are not allowed")
		}
	}
	// Decode once for the /graphql check, so /%67raphql does not slip by.
	dec, err := url.PathUnescape(req.Path)
	if err != nil {
		return deny("rest", req, "bad path encoding")
	}
	decFirst := strings.ToLower(strings.SplitN(strings.TrimPrefix(dec, "/"), "/", 2)[0])
	// /api/... could be routed to /graphql, so refuse it.
	if decFirst == "api" {
		return deny("rest", req, "paths under /api are not allowed")
	}
	// Any first segment starting with graphql, like /graphql.json or
	// /graphql;x, may reach the GraphQL endpoint.
	if strings.HasPrefix(strings.ToLower(segs[0]), "graphql") || strings.HasPrefix(decFirst, "graphql") {
		if req.Path == "/graphql" && req.Method == "POST" {
			return checkGraphQL(req)
		}
		return deny("graphql", req, "GraphQL needs POST /graphql")
	}
	switch req.Method {
	case "GET", "HEAD":
		return allow("rest-read", "REST read")
	}
	return deny("rest-read", req, "")
}

// gqlFields are the JSON keys we accept in a GraphQL request body.
var gqlFields = map[string]bool{"query": true, "operationName": true, "variables": true}

func checkGraphQL(req Request) Decision {
	// Some servers merge URL params with the body, so refuse any query string.
	if req.Query != "" {
		return deny("graphql-query", req, "URL query parameters are not allowed on /graphql")
	}
	// A form or multipart body could carry a second query that the server
	// reads instead of the JSON one. Accept only JSON.
	if why := checkContentType(req.ContentType); why != "" {
		return deny("graphql-query", req, why)
	}
	if len(req.Body) == 0 || len(req.Body) > maxGraphQLBody {
		return deny("graphql-query", req, "empty or too large GraphQL body")
	}
	fields, err := strictObject(req.Body)
	if err != nil {
		return deny("graphql-query", req, "body is not a single JSON object: "+sanitize(err.Error()))
	}
	for k := range fields {
		if !gqlFields[k] {
			return deny("graphql-query", req, "unexpected field "+sanitize(k))
		}
	}
	rawQuery, ok := fields["query"]
	if !ok {
		return deny("graphql-query", req, "missing query")
	}
	var query string
	if err := json.Unmarshal(rawQuery, &query); err != nil || strings.TrimSpace(query) == "" {
		return deny("graphql-query", req, "query must be a non-empty string")
	}
	if on, ok := fields["operationName"]; ok {
		var name *string
		if err := json.Unmarshal(on, &name); err != nil {
			return deny("graphql-query", req, "operationName must be a string or null")
		}
	}
	doc, perr := parser.ParseQuery(&ast.Source{Name: "request", Input: query})
	if perr != nil {
		return deny("graphql-query", req, "GraphQL document does not parse")
	}
	if len(doc.Operations) == 0 {
		return deny("graphql-query", req, "GraphQL document has no operation")
	}
	for _, op := range doc.Operations {
		if op.Operation != ast.Query {
			return deny("graphql-query", req, "only query operations are allowed, found "+sanitize(string(op.Operation)))
		}
	}
	return allow("graphql-query", "GraphQL query")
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

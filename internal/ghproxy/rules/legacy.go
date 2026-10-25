package rules

// This file holds the read-only rules that the proxy uses today. Check
// stays until the proxy moves to Decide, then this file goes away.

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

func legacyAllow(rule, reason string) Decision {
	return Decision{Allow: true, Rule: rule, Reason: reason}
}

// legacyDeny builds a deny decision. The reason names the missing rule.
func legacyDeny(rule string, req Request, why string) Decision {
	msg := fmt.Sprintf("stillsuit: denied by GitHub proxy, no rule allows %s %s (read-only MVP)",
		sanitize(req.Method), sanitize(req.Path))
	if why != "" {
		msg += ": " + why
	}
	return Decision{Allow: false, Rule: rule, Reason: msg}
}

// Check applies the read-only rules. It denies anything it cannot match
// or parse.
//
// Deprecated: use Decide, which applies the access rules of the config.
func Check(req Request) Decision {
	host, ok := legacyNormalizeHost(req.Host)
	if !ok {
		return legacyDeny("host", req, "host "+sanitize(req.Host)+" is not github.com or api.github.com")
	}
	if host == hostGit {
		return legacyCheckGit(req)
	}
	return legacyCheckAPI(req)
}

// legacyNormalizeHost lowercases the host and strips a port. It matches
// exactly, so subdomains and a trailing dot do not match.
func legacyNormalizeHost(h string) (string, bool) {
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

func legacyCheckGit(req Request) Decision {
	// No percent-encoding is allowed in git paths.
	segs, ok := segments(req.Path)
	if !ok || strings.Contains(req.Path, "%") {
		return legacyDeny("git", req, "unsupported path")
	}
	// Shapes: owner/repo(.git)/info/refs and owner/repo(.git)/git-upload-pack
	if len(segs) < 3 {
		return legacyDeny("git", req, "")
	}
	owner, repo := segs[0], strings.TrimSuffix(segs[1], ".git")
	// Owners cannot start with a dot.
	if !validName(owner) || strings.HasPrefix(owner, ".") || !validName(repo) {
		return legacyDeny("git", req, "")
	}
	switch {
	case len(segs) == 4 && segs[2] == "info" && segs[3] == "refs":
		if req.Method != "GET" {
			return legacyDeny("git-info-refs", req, "")
		}
		q, err := url.ParseQuery(req.Query)
		if err != nil || len(q) != 1 || len(q["service"]) != 1 {
			return legacyDeny("git-info-refs", req, "query must be exactly service=git-upload-pack")
		}
		switch q["service"][0] {
		case "git-upload-pack":
			return legacyAllow("git-upload-pack-refs", "git fetch, ref discovery")
		case "git-receive-pack":
			return legacyDeny("git-receive-pack", req, "git push is not allowed")
		}
		return legacyDeny("git-info-refs", req, "unknown git service")
	case len(segs) == 3 && segs[2] == "git-upload-pack":
		if req.Method != "POST" {
			return legacyDeny("git-upload-pack", req, "")
		}
		// git sends no query here. Refuse one, so it cannot pick a service.
		if req.Query != "" {
			return legacyDeny("git-upload-pack", req, "query parameters are not allowed")
		}
		return legacyAllow("git-upload-pack", "git fetch")
	case len(segs) == 3 && segs[2] == "git-receive-pack":
		return legacyDeny("git-receive-pack", req, "git push is not allowed")
	}
	return legacyDeny("git", req, "")
}

func legacyCheckAPI(req Request) Decision {
	segs, ok := segments(req.Path)
	if !ok {
		return legacyDeny("rest", req, "unsupported path")
	}
	// Encoded slashes, dots and backslashes could be read differently by
	// GitHub, so refuse them.
	lp := strings.ToLower(req.Path)
	for _, enc := range []string{"%2f", "%2e", "%5c", "%00"} {
		if strings.Contains(lp, enc) {
			return legacyDeny("rest", req, "encoded path characters are not allowed")
		}
	}
	// Decode once for the /graphql check, so /%67raphql does not slip by.
	dec, err := url.PathUnescape(req.Path)
	if err != nil {
		return legacyDeny("rest", req, "bad path encoding")
	}
	decFirst := strings.ToLower(strings.SplitN(strings.TrimPrefix(dec, "/"), "/", 2)[0])
	// /api/... could be routed to /graphql, so refuse it.
	if decFirst == "api" {
		return legacyDeny("rest", req, "paths under /api are not allowed")
	}
	// Any first segment starting with graphql, like /graphql.json or
	// /graphql;x, may reach the GraphQL endpoint.
	if strings.HasPrefix(strings.ToLower(segs[0]), "graphql") || strings.HasPrefix(decFirst, "graphql") {
		if req.Path == "/graphql" && req.Method == "POST" {
			return legacyCheckGraphQL(req)
		}
		return legacyDeny("graphql", req, "GraphQL needs POST /graphql")
	}
	switch req.Method {
	case "GET", "HEAD":
		return legacyAllow("rest-read", "REST read")
	}
	return legacyDeny("rest-read", req, "")
}

func legacyCheckGraphQL(req Request) Decision {
	// Some servers merge URL params with the body, so refuse any query string.
	if req.Query != "" {
		return legacyDeny("graphql-query", req, "URL query parameters are not allowed on /graphql")
	}
	// A form or multipart body could carry a second query that the server
	// reads instead of the JSON one. Accept only JSON.
	if why := checkContentType(req.ContentType); why != "" {
		return legacyDeny("graphql-query", req, why)
	}
	if len(req.Body) == 0 || len(req.Body) > maxGraphQLBody {
		return legacyDeny("graphql-query", req, "empty or too large GraphQL body")
	}
	fields, err := strictObject(req.Body)
	if err != nil {
		return legacyDeny("graphql-query", req, "body is not a single JSON object: "+sanitize(err.Error()))
	}
	for k := range fields {
		if !gqlFields[k] {
			return legacyDeny("graphql-query", req, "unexpected field "+sanitize(k))
		}
	}
	rawQuery, ok := fields["query"]
	if !ok {
		return legacyDeny("graphql-query", req, "missing query")
	}
	var query string
	if err := json.Unmarshal(rawQuery, &query); err != nil || strings.TrimSpace(query) == "" {
		return legacyDeny("graphql-query", req, "query must be a non-empty string")
	}
	if on, ok := fields["operationName"]; ok {
		var name *string
		if err := json.Unmarshal(on, &name); err != nil {
			return legacyDeny("graphql-query", req, "operationName must be a string or null")
		}
	}
	doc, perr := parser.ParseQuery(&ast.Source{Name: "request", Input: query})
	if perr != nil {
		return legacyDeny("graphql-query", req, "GraphQL document does not parse")
	}
	if len(doc.Operations) == 0 {
		return legacyDeny("graphql-query", req, "GraphQL document has no operation")
	}
	for _, op := range doc.Operations {
		if op.Operation != ast.Query {
			return legacyDeny("graphql-query", req, "only query operations are allowed, found "+sanitize(string(op.Operation)))
		}
	}
	return legacyAllow("graphql-query", "GraphQL query")
}

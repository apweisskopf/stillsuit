package rules

import (
	"net/url"
	"strings"
)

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

// validOwner applies the name rules to an owner. GitHub owner names
// never contain a dot, so a name like "secret." cannot stand in for the
// owner "secret".
func validOwner(s string) bool {
	return validName(s) && !strings.Contains(s, ".")
}

// validRepo applies the name rules to a repo name, after any ".git"
// suffix of a git path is gone. GitHub resolves "secret.git", "secret."
// and the like to "secret", so such a name could get the permission of
// a different rule. Wikis are not supported.
func validRepo(s string) bool {
	if !validName(s) {
		return false
	}
	l := strings.ToLower(s)
	return !strings.HasSuffix(l, ".git") && !strings.HasSuffix(l, ".wiki") && !strings.HasSuffix(l, ".")
}

// ValidOwner reports whether s is a valid GitHub owner name by the name
// rules above. internal/currentrepo uses it for remote URLs, so both
// places apply the same rules.
func ValidOwner(s string) bool { return validOwner(s) }

// ValidRepo reports whether s is a valid GitHub repo name by the name
// rules above, after any ".git" suffix is gone.
func ValidRepo(s string) bool { return validRepo(s) }

// validRepoName checks "owner/repo" as returned by a node lookup.
func validRepoName(s string) bool {
	owner, repo, ok := splitRepo(s)
	return ok && validOwner(owner) && validRepo(repo)
}

// isRead reports whether the method is a read.
func isRead(method string) bool {
	return method == "GET" || method == "HEAD"
}

// classifyGit runs steps 1 to 3 for github.com.
func classifyGit(req Request) (target, *Decision) {
	w := what(req)
	fail := func(d Decision) (target, *Decision) { return target{}, &d }

	// 1. request checks. No percent-encoding is allowed in git paths.
	segs, ok := segments(req.Path)
	if !ok || strings.Contains(req.Path, "%") {
		return fail(denyNoRule("git", w, "unsupported path"))
	}
	var repo string
	if len(segs) >= 2 {
		owner, name := segs[0], strings.TrimSuffix(segs[1], ".git")
		if !validOwner(owner) || !validRepo(name) {
			return fail(denyNoRule("git", w, "bad owner or repo name"))
		}
		repo = owner + "/" + name
	}

	// 2. never allowed
	if req.Method == "DELETE" {
		return fail(denyNever(w, ""))
	}

	// 3. table
	switch {
	case len(segs) == 4 && segs[2] == "info" && segs[3] == "refs":
		if req.Method != "GET" {
			return fail(denyNoRule("git-info-refs", w, ""))
		}
		// The query must be exactly one of these, byte for byte.
		switch req.Query {
		case "service=git-upload-pack":
			return target{rule: "git-upload-pack-refs", need: PermRead, repo: repo, what: w}, nil
		case "service=git-receive-pack":
			return target{rule: "git-receive-pack", need: PermWrite, repo: repo, what: w}, nil
		}
		return fail(denyNoRule("git-info-refs", w, "query must be exactly service=git-upload-pack or service=git-receive-pack"))
	case len(segs) == 3 && segs[2] == "git-upload-pack":
		if req.Method != "POST" {
			return fail(denyNoRule("git-upload-pack", w, ""))
		}
		// git sends no query here. Refuse one, so it cannot pick a service.
		if req.Query != "" {
			return fail(denyNoRule("git-upload-pack", w, "query parameters are not allowed"))
		}
		return target{rule: "git-upload-pack", need: PermRead, repo: repo, what: w}, nil
	case len(segs) == 3 && segs[2] == "git-receive-pack":
		if req.Method != "POST" {
			return fail(denyNoRule("git-receive-pack", w, ""))
		}
		if req.Query != "" {
			return fail(denyNoRule("git-receive-pack", w, "query parameters are not allowed"))
		}
		if len(req.ContentEncoding) > 0 {
			return fail(denyNoRule("git-receive-pack", w, "Content-Encoding is not allowed"))
		}
		return target{rule: "git-receive-pack", need: PermWrite, repo: repo, what: w, push: true}, nil
	}
	return fail(denyNoRule("git", w, ""))
}

// restPath runs the path checks that api.github.com and
// uploads.github.com share. It returns the segments, or the reason
// they are refused.
func restPath(p string) ([]string, string) {
	segs, ok := segments(p)
	if !ok {
		return nil, "unsupported path"
	}
	// Encoded slashes, dots and backslashes could be read differently by
	// GitHub, so refuse them.
	lp := strings.ToLower(p)
	for _, enc := range []string{"%2f", "%2e", "%5c", "%00"} {
		if strings.Contains(lp, enc) {
			return nil, "encoded path characters are not allowed"
		}
	}
	if _, err := url.PathUnescape(p); err != nil {
		return nil, "bad path encoding"
	}
	return segs, ""
}

// noEscapeInHead reports whether the first three segments have no "%".
// So an escape like /%72epos cannot slip past the repo check.
func noEscapeInHead(segs []string) bool {
	for i := 0; i < len(segs) && i < 3; i++ {
		if strings.Contains(segs[i], "%") {
			return false
		}
	}
	return true
}

// restRepo ties a REST path to a repo. It returns "owner/repo" for a
// path under /repos/{owner}/{repo}, "" for any other path, and false
// when the names break the name rules.
func restRepo(segs []string) (string, bool) {
	if len(segs) < 3 || !strings.EqualFold(segs[0], "repos") {
		return "", true
	}
	if !validOwner(segs[1]) || !validRepo(segs[2]) {
		return "", false
	}
	return segs[1] + "/" + segs[2], true
}

// repoLessReads are the first segments of the repo-less read list.
var repoLessReads = map[string]bool{
	"user": true, "users": true, "orgs": true, "search": true,
	"rate_limit": true, "notifications": true, "meta": true, "licenses": true,
}

// classifyAPI runs steps 1 to 3 for api.github.com.
func classifyAPI(req Request) (target, *Decision) {
	w := what(req)
	fail := func(d Decision) (target, *Decision) { return target{}, &d }

	// GET / is in the repo-less read list. gh auth status reads the
	// token scopes there.
	if req.Path == "/" {
		switch {
		case req.Method == "DELETE":
			return fail(denyNever(w, ""))
		case req.Method == "GET":
			return target{rule: "rest-read", need: PermRead, what: w}, nil
		case isRead(req.Method):
			return fail(denyRepoUnknown(w, ""))
		}
		return fail(denyNoRule("rest-write", w, ""))
	}

	// 1. request checks
	segs, why := restPath(req.Path)
	if why != "" {
		return fail(denyNoRule("rest", w, why))
	}
	// Decode once for the /graphql check, so /%67raphql does not slip by.
	dec, _ := url.PathUnescape(segs[0])
	decFirst := strings.ToLower(dec)
	// /api/... could be routed to /graphql, so refuse it.
	if decFirst == "api" {
		return fail(denyNoRule("rest", w, "paths under /api are not allowed"))
	}
	// Any first segment starting with graphql, like /graphql.json or
	// /graphql;x, may reach the GraphQL endpoint.
	if strings.HasPrefix(decFirst, "graphql") {
		if req.Path == "/graphql" && req.Method == "POST" {
			return classifyGraphQL(req)
		}
		return fail(denyNoRule("graphql", w, "GraphQL needs POST /graphql"))
	}
	if !noEscapeInHead(segs) {
		return fail(denyNoRule("rest", w, "escapes in the first three path segments are not allowed"))
	}
	repo, ok := restRepo(segs)
	if !ok {
		return fail(denyRepoUnknown(w, "bad owner or repo name"))
	}

	// 2. never allowed
	if !isRead(req.Method) {
		if neverAPI(req.Method, segs) {
			return fail(denyNever(w, ""))
		}
	}

	// 3. table
	if isRead(req.Method) {
		if repo != "" {
			return target{rule: "rest-read", need: PermRead, repo: repo, what: w}, nil
		}
		if repoLessReads[segs[0]] {
			return target{rule: "rest-read", need: PermRead, what: w}, nil
		}
		return fail(denyRepoUnknown(w, ""))
	}
	if repo != "" && isReleaseWrite(req.Method, segs[3:]) {
		// The API routes take no query string.
		if req.Query != "" {
			return fail(denyNoRule("rest-write-releases", w, "query parameters are not allowed"))
		}
		return target{rule: "rest-write-releases", need: PermWrite, repo: repo, what: w}, nil
	}
	return fail(denyNoRule("rest-write", w, ""))
}

// isReleaseWrite reports whether method and the path after
// /repos/{owner}/{repo} are in the release rows of the write table.
func isReleaseWrite(method string, rest []string) bool {
	switch {
	case method == "POST" && len(rest) == 1:
		return rest[0] == "releases"
	case method == "POST" && len(rest) == 2:
		return rest[0] == "releases" && rest[1] == "generate-notes"
	case method == "PATCH" && len(rest) == 2:
		return rest[0] == "releases" && isID(rest[1])
	case method == "PATCH" && len(rest) == 3:
		return rest[0] == "releases" && rest[1] == "assets" && isID(rest[2])
	}
	return false
}

// isID reports whether s is a numeric id.
func isID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// classifyUploads runs steps 1 to 3 for uploads.github.com.
func classifyUploads(req Request) (target, *Decision) {
	w := what(req)
	fail := func(d Decision) (target, *Decision) { return target{}, &d }

	// 1. request checks
	segs, why := restPath(req.Path)
	if why != "" {
		return fail(denyNoRule("uploads", w, why))
	}
	if !noEscapeInHead(segs) {
		return fail(denyNoRule("uploads", w, "escapes in the first three path segments are not allowed"))
	}
	repo, ok := restRepo(segs)
	if !ok {
		return fail(denyRepoUnknown(w, "bad owner or repo name"))
	}

	// 2. never allowed
	if req.Method == "DELETE" {
		return fail(denyNever(w, ""))
	}

	// 3. table: POST .../releases/{id}/assets?name=...[&label=...]
	if req.Method != "POST" || repo == "" || len(segs) != 6 ||
		segs[3] != "releases" || !isID(segs[4]) || segs[5] != "assets" {
		return fail(denyNoRule("uploads", w, ""))
	}
	if why := checkUploadQuery(req.Query); why != "" {
		return fail(denyNoRule("rest-write-release-asset-upload", w, why))
	}
	return target{rule: "rest-write-release-asset-upload", need: PermWrite, repo: repo, what: w}, nil
}

// checkUploadQuery accepts a name and an optional label, each at most
// once, and nothing else. It returns why not.
func checkUploadQuery(raw string) string {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "bad query"
	}
	for k, v := range q {
		if k != "name" && k != "label" {
			return "only the name and label query parameters are allowed"
		}
		if len(v) != 1 {
			return "duplicate query parameter " + k
		}
	}
	if len(q["name"]) != 1 || q["name"][0] == "" {
		return "the name query parameter is required"
	}
	return ""
}

// neverAPI reports whether a non-read request on api.github.com is in
// the never allowed list. The list is for the deny message. Anything
// not in the tables is denied anyway.
func neverAPI(method string, segs []string) bool {
	if method == "DELETE" {
		return true
	}
	s := make([]string, len(segs))
	for i, seg := range segs {
		dec, err := url.PathUnescape(seg)
		if err != nil {
			dec = seg
		}
		s[i] = strings.ToLower(dec)
	}
	n := len(s)
	if method == "POST" && n == 2 && s[0] == "user" && s[1] == "repos" {
		return true
	}
	if method == "POST" && n == 3 && s[0] == "orgs" && s[2] == "repos" {
		return true
	}
	if n < 3 || s[0] != "repos" {
		return false
	}
	rest := s[3:]
	if len(rest) == 0 {
		return method == "PATCH"
	}
	switch rest[0] {
	case "rulesets", "pages", "environments", "hooks", "keys", "collaborators",
		"invitations", "actions", "dependabot", "codespaces":
		return true
	case "branches":
		return len(rest) >= 3 && rest[2] == "protection"
	case "transfer", "forks", "dispatches":
		return method == "POST" && len(rest) == 1
	case "git":
		return method == "PATCH" && len(rest) >= 2 && rest[1] == "refs"
	}
	return false
}

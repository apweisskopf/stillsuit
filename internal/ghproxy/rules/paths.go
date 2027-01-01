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
			return target{rule: "git-upload-pack-refs", need: PermRead, repo: repo, what: w, fetch: true}, nil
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
		return target{rule: "git-upload-pack", need: PermRead, repo: repo, what: w, fetch: true}, nil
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

// slashRoutes are the paths under /repos/{owner}/{repo} where gh reads a
// name and sends each "/" in it as %2F.
var slashRoutes = []string{"contents/", "git/ref/", "releases/tags/", "rules/branches/"}

var slashDecoder = strings.NewReplacer("%2F", "/", "%2f", "/")

// decodeSlashes decodes %2F in the name part of a read on slashRoutes, so
// the rules check the path that GitHub resolves. Any other path stays as
// it is, and restPath refuses its %2F. So does a path with %25, which
// could hide a second encoding.
func decodeSlashes(method, p string) string {
	s := strings.SplitN(p, "/", 5)
	if !isRead(method) || len(s) < 5 || s[1] != "repos" || strings.Contains(p, "%25") {
		return p
	}
	for _, route := range slashRoutes {
		if name, ok := strings.CutPrefix(s[4], route); ok {
			return strings.TrimSuffix(p, name) + slashDecoder.Replace(name)
		}
	}
	return p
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

// repoLessRead reports whether a path is in the repo-less read list.
// The list is closed. Other account-level paths list or show repos
// outside the rules. "/" is handled before the path checks.
func repoLessRead(segs []string) bool {
	switch len(segs) {
	case 1:
		switch segs[0] {
		case "user", "rate_limit", "meta", "licenses":
			return true
		}
	case 2:
		return segs[0] == "users" || segs[0] == "licenses"
	}
	return false
}

// crossRepo reports whether a read under /repos/{owner}/{repo} is in
// the cross-repo table: it shows bodies or code of other repos. rest
// is the path after the repo. Segment names are compared ignoring case
// and after decoding, and each row covers every path below it.
func crossRepo(rest []string) bool {
	s := make([]string, len(rest))
	for i, seg := range rest {
		dec, err := url.PathUnescape(seg)
		if err != nil {
			dec = seg
		}
		s[i] = strings.ToLower(dec)
	}
	if len(s) == 0 {
		return false
	}
	switch s[0] {
	case "forks":
		return true
	case "compare":
		// The owner:branch form compares with a branch of another repo.
		// Branch names never hold a ":", but they can hold a "/", so
		// the basehead can span several segments.
		for _, seg := range s[1:] {
			if strings.Contains(seg, ":") {
				return true
			}
		}
	case "issues":
		if len(s) >= 3 {
			switch s[2] {
			case "timeline", "sub_issues", "parent", "dependencies":
				return true
			}
		}
	case "commits":
		// A ref can hold a "/", so pulls may come after more than one
		// segment.
		for _, seg := range s[min(2, len(s)):] {
			if seg == "pulls" {
				return true
			}
		}
	}
	return false
}

// searchPaths are the REST search paths, as the second segment after
// /search.
var searchPaths = map[string]bool{
	"issues": true, "code": true, "commits": true, "repositories": true,
}

// searchQueryKeys are the URL query keys a REST search may hold besides
// q. Their values are not checked.
var searchQueryKeys = map[string]bool{
	"page": true, "per_page": true, "sort": true, "order": true,
	"advanced_search": true, "search_type": true,
}

// restSearch ties a REST search to the repo its search text names. It
// returns "owner/repo", or why the search is denied.
func restSearch(segs []string, rawQuery string) (string, string) {
	if len(segs) != 2 || !searchPaths[segs[1]] {
		return "", "only issues, code, commits and repositories searches are allowed"
	}
	// ParseQuery decodes like a form: "+" is a space, then the escapes.
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", "bad query"
	}
	for k, v := range q {
		if k != "q" && !searchQueryKeys[k] {
			return "", "only the q, page, per_page, sort, order, advanced_search and search_type query parameters are allowed"
		}
		if len(v) != 1 {
			// k is one of the keys above, so it is safe to show.
			return "", "duplicate query parameter " + k
		}
	}
	if len(q["q"]) != 1 {
		return "", "search needs exactly one q query parameter"
	}
	return searchRepo(q["q"][0])
}

// readBody is the deny reason for a REST read with a body.
const readBody = "a read must not have a body"

// classifyAPI runs steps 1 to 3 for api.github.com.
func classifyAPI(req Request) (target, *Decision) {
	w := what(req)
	fail := func(d Decision) (target, *Decision) { return target{}, &d }

	// "/" is in the repo-less read list. gh auth status reads the
	// token scopes there.
	if req.Path == "/" {
		switch {
		case req.Method == "DELETE":
			return fail(denyNever(w, ""))
		case isRead(req.Method) && req.HasBody:
			return fail(denyNoRule("rest", w, readBody))
		case isRead(req.Method):
			return target{rule: "rest-read", need: PermRead, what: w}, nil
		}
		return fail(denyNoRule("rest-write", w, ""))
	}

	// 1. request checks
	segs, why := restPath(decodeSlashes(req.Method, req.Path))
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
	// GitHub might read parameters from the body of a read, such as a
	// second q of a search. The rules check only the path and the query.
	if isRead(req.Method) && req.HasBody {
		return fail(denyNoRule("rest", w, readBody))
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
			if crossRepo(segs[3:]) {
				return fail(denyNoRule("cross-repo", w, "reads other repos"))
			}
			return target{rule: "rest-read", need: PermRead, repo: repo, what: w}, nil
		}
		if segs[0] == "search" {
			repo, why := restSearch(segs, req.Query)
			if why != "" {
				return fail(denyNoRule("search", w, why))
			}
			return target{rule: "rest-read", need: PermRead, repo: repo, what: w}, nil
		}
		if repoLessRead(segs) {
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

// IsActionsDownload reports whether an allowed request on api.github.com
// is one of the Actions reads that GitHub answers with a redirect to a
// signed URL on another host: the logs of a run, of one attempt or of a
// job, and an artifact zip. path is the escaped path. It must match
// exactly.
func IsActionsDownload(method, path string) bool {
	s := strings.Split(path, "/")
	if method != "GET" || len(s) < 8 || s[0] != "" || s[1] != "repos" || s[4] != "actions" || !isID(s[6]) {
		return false
	}
	switch s[5] + "/" + strings.Join(s[7:], "/") {
	case "runs/logs", "jobs/logs", "artifacts/zip":
		return true
	}
	return len(s) == 10 && s[5] == "runs" && s[7] == "attempts" && isID(s[8]) && s[9] == "logs"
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

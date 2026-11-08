package rules

import "strings"

// place is one row of the GraphQL field allowlist: a place in a query
// and what may be selected there.
type place struct {
	// typ is the type the field at this place returns.
	typ string
	// conds are the other types a fragment may name here, for a field
	// that returns an interface or a union.
	conds map[string]bool
	// fields are the fields allowed here. A field with a row of its own
	// at path.field may have a selection, any other field may not.
	fields map[string]bool
	// args are the argument names each field here may take. A field
	// that is not listed takes none. Values are not checked.
	args map[string]map[string]bool
}

// table maps the path of a place to its row. A query path starts with
// the root field, like "repository.issue". A mutation path starts with
// the payload type, like "AddCommentPayload.commentEdge".
type table map[string]*place

// placeRow is one row of a table as written by hand. conds and fields
// are lists separated by spaces. args is a list of field:argument
// pairs separated by spaces, like "fields:includeDeprecated".
type placeRow struct {
	path, typ, conds, fields, args string
}

// newTable builds a table from rows. A path given twice is a bug in the
// table, so it panics.
func newTable(rows []placeRow) table {
	t := table{}
	for _, r := range rows {
		if t[r.path] != nil {
			panic("graphql table: duplicate place " + r.path)
		}
		p := &place{typ: r.typ, conds: wordSet(r.conds), fields: wordSet(r.fields), args: map[string]map[string]bool{}}
		for _, w := range strings.Fields(r.args) {
			field, arg, ok := strings.Cut(w, ":")
			if !ok || field == "" || arg == "" || !p.fields[field] {
				panic("graphql table: bad argument " + w + " at " + r.path)
			}
			if p.args[field] == nil {
				p.args[field] = map[string]bool{}
			}
			p.args[field][arg] = true
		}
		t[r.path] = p
	}
	return t
}

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// gqlTable is the field allowlist of the GitHub proxy. It lists the
// places in a query or mutation result that gh reads. A field or place
// that is not here is denied. Add new ones by hand, and leave out fields
// that reach data of other repos. A field takes only the arguments its
// row lists. List no argument that picks a repo or a node, like the name
// of User.repository: it would reach a repo no rule allows.
var gqlTable = newTable([]placeRow{
	// Query roots.
	{"viewer", "User", "", "login", ""},
	{"repository", "Repository", "", "id name nameWithOwner", ""},
	// node and nodes hold Issue and PullRequest only, the lookup checks
	// that. They share these rows for now.
	{"node", "Node", "Issue PullRequest", "id url", ""},
	{"nodes", "Node", "Issue PullRequest", "id url", ""},
	{"__type", "__Type", "", "name enumValues fields", "enumValues:includeDeprecated fields:includeDeprecated"},
	{"__type.enumValues", "__EnumValue", "", "name", ""},
	{"__type.fields", "__Field", "", "name", ""},

	// Mutation payloads. A mutation reads back no more than a query.
	{"CreatePullRequestPayload", "CreatePullRequestPayload", "", "clientMutationId", ""},
	{"UpdatePullRequestPayload", "UpdatePullRequestPayload", "", "clientMutationId", ""},
	{"ClosePullRequestPayload", "ClosePullRequestPayload", "", "clientMutationId", ""},
	{"ReopenPullRequestPayload", "ReopenPullRequestPayload", "", "clientMutationId", ""},
	{"ConvertPullRequestToDraftPayload", "ConvertPullRequestToDraftPayload", "", "clientMutationId", ""},
	{"MarkPullRequestReadyForReviewPayload", "MarkPullRequestReadyForReviewPayload", "", "clientMutationId", ""},
	{"CreateIssuePayload", "CreateIssuePayload", "", "clientMutationId issue", ""},
	{"CreateIssuePayload.issue", "Issue", "", "url", ""},
	{"UpdateIssuePayload", "UpdateIssuePayload", "", "clientMutationId", ""},
	{"CloseIssuePayload", "CloseIssuePayload", "", "clientMutationId", ""},
	{"ReopenIssuePayload", "ReopenIssuePayload", "", "clientMutationId", ""},
	// subject is left out. It can be an issue or pull request of another
	// repo.
	{"AddCommentPayload", "AddCommentPayload", "", "clientMutationId commentEdge", ""},
	{"AddCommentPayload.commentEdge", "IssueCommentEdge", "", "node", ""},
	{"AddCommentPayload.commentEdge.node", "IssueComment", "", "url", ""},
	{"UpdateIssueCommentPayload", "UpdateIssueCommentPayload", "", "clientMutationId", ""},
})

// payloadType is the type a mutation returns, like AddCommentPayload
// for addComment.
func payloadType(mutation string) string {
	return strings.ToUpper(mutation[:1]) + mutation[1:] + "Payload"
}

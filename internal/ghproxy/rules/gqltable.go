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
var gqlTable = newTable(concat(
	[]placeRow{
		// Query roots.
		{"viewer", "User", "", "login", ""},
		{"repository", "Repository", "", "id databaseId name nameWithOwner url sshUrl owner description isPrivate " +
			"hasIssuesEnabled hasWikiEnabled viewerPermission defaultBranchRef mergeCommitAllowed rebaseMergeAllowed " +
			"squashMergeAllowed parent pullRequest pullRequests issue issues issueOrPullRequest " +
			"archivedAt createdAt pushedAt updatedAt visibility homepageUrl mirrorUrl openGraphImageUrl " +
			"usesCustomOpenGraphImage securityPolicyUrl isArchived isBlankIssuesEnabled isEmpty isFork " +
			"isInOrganization isMirror isSecurityPolicyEnabled isTemplate isUserConfigurationRepository " +
			"hasDiscussionsEnabled hasProjectsEnabled deleteBranchOnMerge diskUsage forkCount stargazerCount watchers " +
			"viewerCanAdminister viewerDefaultMergeMethod viewerHasStarred viewerSubscription " +
			"templateRepository codeOfConduct contactLinks fundingLinks licenseInfo primaryLanguage languages " +
			"repositoryTopics issueTemplates pullRequestTemplates labels milestone milestones assignableUsers " +
			"mentionableUsers latestRelease release releases rulesets object ref discussion discussions discussionCategories",
			"pullRequest:number pullRequests:states pullRequests:headRefName pullRequests:baseRefName " +
				"pullRequests:first pullRequests:after pullRequests:orderBy issue:number issueOrPullRequest:number " +
				"issues:first issues:after issues:orderBy issues:states issues:filterBy " +
				"languages:first repositoryTopics:first labels:first labels:after labels:query labels:orderBy " +
				"milestone:number milestones:first milestones:after milestones:states assignableUsers:first mentionableUsers:first " +
				"release:tagName releases:first releases:after releases:orderBy " +
				"rulesets:first rulesets:after rulesets:includeParents object:expression ref:qualifiedName discussion:number " +
				"discussions:first discussions:after discussions:orderBy discussions:categoryId discussions:states " +
				"discussions:answered discussionCategories:first"},
		{"repository.owner", "RepositoryOwner", "", "id login", ""},
		{"repository.defaultBranchRef", "Ref", "", "name target", ""},
		{"repository.defaultBranchRef.target", "GitObject", "Commit", "oid", ""},
		{"repository.pullRequests", "PullRequestConnection", "", "totalCount nodes edges pageInfo", ""},
		{"repository.pullRequests.edges", "PullRequestEdge", "", "node", ""},
		{"repository.pullRequests.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{"repository.issues", "IssueConnection", "", "totalCount nodes pageInfo", ""},
		{"repository.issues.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{"repository.watchers", "UserConnection", "", "totalCount", ""},
		{"repository.codeOfConduct", "CodeOfConduct", "", "key name url", ""},
		{"repository.contactLinks", "RepositoryContactLink", "", "about name url", ""},
		{"repository.fundingLinks", "FundingLink", "", "platform url", ""},
		{"repository.licenseInfo", "License", "", "key name nickname", ""},
		{"repository.primaryLanguage", "Language", "", "name", ""},
		{"repository.languages", "LanguageConnection", "", "edges", ""},
		{"repository.languages.edges", "LanguageEdge", "", "size node", ""},
		{"repository.languages.edges.node", "Language", "", "name", ""},
		{"repository.repositoryTopics", "RepositoryTopicConnection", "", "nodes", ""},
		{"repository.repositoryTopics.nodes", "RepositoryTopic", "", "topic", ""},
		{"repository.repositoryTopics.nodes.topic", "Topic", "", "name", ""},
		{"repository.issueTemplates", "IssueTemplate", "", "name title body about", ""},
		{"repository.pullRequestTemplates", "PullRequestTemplate", "", "filename body", ""},
		{"repository.labels", "LabelConnection", "", "totalCount nodes pageInfo", ""},
		{"repository.labels.nodes", "Label", "", "id name color description createdAt updatedAt isDefault url", ""},
		{"repository.labels.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{"repository.milestone", "Milestone", "", "id title", ""},
		{"repository.milestones", "MilestoneConnection", "", "nodes pageInfo", ""},
		{"repository.milestones.nodes", "Milestone", "", "id number title description dueOn", ""},
		{"repository.milestones.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{"repository.assignableUsers", "UserConnection", "", "nodes", ""},
		{"repository.assignableUsers.nodes", "User", "", "id login name", ""},
		{"repository.mentionableUsers", "UserConnection", "", "nodes", ""},
		{"repository.mentionableUsers.nodes", "User", "", "id login name", ""},
		{"repository.latestRelease", "Release", "", "name tagName url publishedAt", ""},
		{"repository.release", "Release", "", "databaseId isDraft", ""},
		{"repository.releases", "ReleaseConnection", "", "nodes pageInfo", ""},
		{"repository.releases.nodes", "Release", "", "name tagName isDraft immutable isLatest isPrerelease createdAt publishedAt", ""},
		{"repository.releases.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		// A ruleset can belong to the organization. Only what applies to this
		// repo is allowed: name, state, owner name and number of rules. No
		// conditions, they can name other repos.
		{"repository.rulesets", "RepositoryRulesetConnection", "", "totalCount nodes pageInfo", ""},
		{"repository.rulesets.nodes", "RepositoryRuleset", "", "databaseId name target enforcement source rules", ""},
		{"repository.rulesets.nodes.source", "RuleSource", "Repository Organization", "nameWithOwner login", ""},
		{"repository.rulesets.nodes.rules", "RepositoryRuleConnection", "", "totalCount", ""},
		{"repository.rulesets.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{"repository.object", "GitObject", "Tree", "id oid entries", ""},
		{"repository.object.entries", "TreeEntry", "", "name path nameRaw pathRaw type mode oid size submodule", ""},
		{"repository.object.entries.submodule", "Submodule", "", "gitUrl branch subprojectCommitOid", ""},
		{"repository.ref", "Ref", "", "id", ""},
		{"repository.discussionCategories", "DiscussionCategoryConnection", "", "nodes", ""},
		{"repository.discussionCategories.nodes", "DiscussionCategory", "", "id name slug emoji isAnswerable", ""},
		{"repository.discussions", "DiscussionConnection", "", "totalCount nodes pageInfo", ""},
		{"repository.discussions.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		// The search text names the repo, see searchArgs.
		{"search", "SearchResultItemConnection", "", "issueCount discussionCount nodes edges pageInfo", ""},
		{"search.edges", "SearchResultItemEdge", "", "node", ""},
		{"search.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{"__type", "__Type", "", "name enumValues fields", "enumValues:includeDeprecated fields:includeDeprecated"},
		{"__type.enumValues", "__EnumValue", "", "name", ""},
		{"__type.fields", "__Field", "", "name", ""},
	},
	// An issue or pull request of the repo the root names. node and nodes
	// hold Issue and PullRequest only, the lookup checks that.
	at("repository.pullRequest", "PullRequest", "", itemRows),
	at("repository.pullRequests.nodes", "PullRequest", "", itemRows),
	at("repository.pullRequests.edges.node", "PullRequest", "", itemRows),
	at("repository.issue", "Issue", "", itemRows),
	at("repository.issues.nodes", "Issue", "", itemRows),
	at("repository.issueOrPullRequest", "IssueOrPullRequest", "Issue PullRequest", itemRows),
	at("repository.discussion", "Discussion", "", itemRows),
	at("repository.discussions.nodes", "Discussion", "", itemRows),
	at("search.nodes", "SearchResultItem", "Issue PullRequest Discussion", itemRows),
	at("search.edges.node", "SearchResultItem", "Issue PullRequest", itemRows),
	at("node", "Node", "Issue PullRequest", itemRows),
	at("nodes", "Node", "Issue PullRequest", itemRows),
	// The parent of a fork is another repo.
	at("repository.parent", "Repository", "", relatedRepoRows),
	at("repository.templateRepository", "Repository", "", relatedRepoRows),

	[]placeRow{
		// Mutation payloads. A mutation reads back no more than a query.
		{"CreatePullRequestPayload", "CreatePullRequestPayload", "", "clientMutationId pullRequest", ""},
		{"CreatePullRequestPayload.pullRequest", "PullRequest", "", "id url", ""},
		{"UpdatePullRequestPayload", "UpdatePullRequestPayload", "", "clientMutationId", ""},
		{"ClosePullRequestPayload", "ClosePullRequestPayload", "", "clientMutationId pullRequest", ""},
		{"ClosePullRequestPayload.pullRequest", "PullRequest", "", "id", ""},
		{"ReopenPullRequestPayload", "ReopenPullRequestPayload", "", "clientMutationId pullRequest", ""},
		{"ReopenPullRequestPayload.pullRequest", "PullRequest", "", "id", ""},
		{"ConvertPullRequestToDraftPayload", "ConvertPullRequestToDraftPayload", "", "clientMutationId pullRequest", ""},
		{"ConvertPullRequestToDraftPayload.pullRequest", "PullRequest", "", "id", ""},
		{"MarkPullRequestReadyForReviewPayload", "MarkPullRequestReadyForReviewPayload", "", "clientMutationId pullRequest", ""},
		{"MarkPullRequestReadyForReviewPayload.pullRequest", "PullRequest", "", "id", ""},
		{"CreateIssuePayload", "CreateIssuePayload", "", "clientMutationId issue", ""},
		{"CreateIssuePayload.issue", "Issue", "", "id url", ""},
		{"UpdateIssuePayload", "UpdateIssuePayload", "", "clientMutationId", ""},
		{"CloseIssuePayload", "CloseIssuePayload", "", "clientMutationId issue", ""},
		{"CloseIssuePayload.issue", "Issue", "", "id", ""},
		{"ReopenIssuePayload", "ReopenIssuePayload", "", "clientMutationId issue", ""},
		{"ReopenIssuePayload.issue", "Issue", "", "id", ""},
		// subject is left out. It can be an issue or pull request of another
		// repo.
		{"AddCommentPayload", "AddCommentPayload", "", "clientMutationId commentEdge", ""},
		{"AddCommentPayload.commentEdge", "IssueCommentEdge", "", "node", ""},
		{"AddCommentPayload.commentEdge.node", "IssueComment", "", "url", ""},
		{"UpdateIssueCommentPayload", "UpdateIssueCommentPayload", "", "clientMutationId", ""},
	},
))

// itemRows are the places below an issue, pull request or discussion of
// the repo a root names. Paths are relative to the item, the first row is
// the item itself. The fields of all three share one row, a field the type
// does not have fails at GitHub. Links to other issues, pull requests and
// repos go to linkedRows and relatedRepoRows.
var itemRows = concat(
	[]placeRow{
		{"", "", "", "id number title state url body createdAt updatedAt author assignees assignedActors labels " +
			"milestone comments reactionGroups stateReason issueType parent subIssues subIssuesSummary " +
			"blockedBy blocking closedByPullRequestsReferences isDraft maintainerCanModify mergeable mergeStateStatus " +
			"additions deletions commits baseRefName baseRef headRefName headRepository headRepositoryOwner " +
			"isCrossRepository reviewRequests reviews latestReviews reviewDecision autoMergeRequest closingIssuesReferences " +
			"closed closedAt isPinned linkedBranches baseRefOid headRefOid changedFiles files fullDatabaseId " +
			"mergeCommit potentialMergeCommit mergedAt mergedBy category isAnswered answerChosenAt answerChosenBy locked",
			"assignees:first assignedActors:first labels:first comments:first comments:last comments:after comments:before " +
				"subIssues:first blockedBy:first blocking:first " +
				"closedByPullRequestsReferences:first closedByPullRequestsReferences:after commits:first commits:last " +
				"reviewRequests:first reviews:first reviews:after latestReviews:first " +
				"closingIssuesReferences:first closingIssuesReferences:after linkedBranches:first files:first"},
		{".author", "Actor", "User Bot", "login id name", ""},
		{".assignees", "UserConnection", "", "nodes totalCount", ""},
		{".assignees.nodes", "User", "", "id login name databaseId", ""},
		{".assignedActors", "AssigneeConnection", "", "nodes totalCount", ""},
		{".assignedActors.nodes", "Assignee", "User Bot", "id login name", ""},
		{".labels", "LabelConnection", "", "nodes totalCount", ""},
		{".labels.nodes", "Label", "", "id name description color", ""},
		{".milestone", "Milestone", "", "number title description dueOn", ""},
		{".comments", "IssueCommentConnection", "", "nodes totalCount pageInfo", ""},
		{".comments.nodes", "IssueComment", "", "id author authorAssociation body createdAt includesCreatedEdit " +
			"isMinimized minimizedReason reactionGroups url viewerDidAuthor isAnswer upvoteCount replies", "replies:last"},
		{".comments.nodes.replies", "DiscussionCommentConnection", "", "totalCount nodes", ""},
		{".comments.nodes.replies.nodes", "DiscussionComment", "", "id url author body createdAt isAnswer upvoteCount reactionGroups", ""},
		{".comments.nodes.replies.nodes.author", "Actor", "User Bot", "login id name", ""},
		{".comments.nodes.replies.nodes.reactionGroups", "ReactionGroup", "", "content users", ""},
		{".comments.nodes.replies.nodes.reactionGroups.users", "ReactorConnection", "", "totalCount", ""},
		{".comments.nodes.author", "Actor", "User Bot", "login id name", ""},
		{".comments.nodes.reactionGroups", "ReactionGroup", "", "content users", ""},
		{".comments.nodes.reactionGroups.users", "ReactorConnection", "", "totalCount", ""},
		{".comments.pageInfo", "PageInfo", "", "hasNextPage endCursor hasPreviousPage startCursor", ""},
		{".reactionGroups", "ReactionGroup", "", "content users", ""},
		{".reactionGroups.users", "ReactorConnection", "", "totalCount", ""},
		{".issueType", "IssueType", "", "id name description color", ""},
		{".subIssues", "IssueConnection", "", "nodes totalCount pageInfo", ""},
		{".subIssuesSummary", "SubIssuesSummary", "", "total completed percentCompleted", ""},
		{".blockedBy", "IssueConnection", "", "nodes totalCount pageInfo", ""},
		{".blocking", "IssueConnection", "", "nodes totalCount pageInfo", ""},
		{".closedByPullRequestsReferences", "PullRequestConnection", "", "nodes totalCount pageInfo", ""},
		{".closingIssuesReferences", "IssueConnection", "", "nodes totalCount pageInfo", ""},
		{".category", "DiscussionCategory", "", "id name slug emoji isAnswerable", ""},
		{".answerChosenBy", "Actor", "User Bot", "login id name", ""},
		// The branch can be in another repo, so only its name and the URL of
		// its repo may be read.
		{".linkedBranches", "LinkedBranchConnection", "", "nodes", ""},
		{".linkedBranches.nodes", "LinkedBranch", "", "ref", ""},
		{".linkedBranches.nodes.ref", "Ref", "", "name repository", ""},
		{".linkedBranches.nodes.ref.repository", "Repository", "", "url", ""},
		{".files", "PullRequestChangedFileConnection", "", "nodes", ""},
		{".files.nodes", "PullRequestChangedFile", "", "path additions deletions changeType", ""},
		{".mergeCommit", "Commit", "", "oid", ""},
		{".potentialMergeCommit", "Commit", "", "oid", ""},
		{".mergedBy", "Actor", "User", "login id name", ""},
		{".commits", "PullRequestCommitConnection", "", "totalCount nodes", ""},
		{".commits.nodes", "PullRequestCommit", "", "commit", ""},
		// associatedPullRequests is left out. It lists pull requests of
		// other repos.
		{".commits.nodes.commit", "Commit", "", "oid statusCheckRollup authors messageHeadline " +
			"messageBody committedDate authoredDate", "authors:first"},
		{".commits.nodes.commit.authors", "GitActorConnection", "", "nodes", ""},
		{".commits.nodes.commit.authors.nodes", "GitActor", "", "name email user", ""},
		{".commits.nodes.commit.authors.nodes.user", "User", "", "id login", ""},
		{".commits.nodes.commit.statusCheckRollup", "StatusCheckRollup", "", "contexts", "contexts:first contexts:after"},
		{".commits.nodes.commit.statusCheckRollup.contexts", "StatusCheckRollupContextConnection", "", "nodes pageInfo " +
			"checkRunCount checkRunCountsByState statusContextCount statusContextCountsByState", ""},
		{".commits.nodes.commit.statusCheckRollup.contexts.nodes", "StatusCheckRollupContext", "CheckRun StatusContext",
			"context state targetUrl createdAt description name checkSuite status conclusion startedAt completedAt detailsUrl " +
				"isRequired", "isRequired:pullRequestId"},
		{".commits.nodes.commit.statusCheckRollup.contexts.nodes.checkSuite", "CheckSuite", "", "workflowRun", ""},
		{".commits.nodes.commit.statusCheckRollup.contexts.nodes.checkSuite.workflowRun", "WorkflowRun", "", "event workflow", ""},
		{".commits.nodes.commit.statusCheckRollup.contexts.nodes.checkSuite.workflowRun.workflow", "Workflow", "", "name", ""},
		{".commits.nodes.commit.statusCheckRollup.contexts.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{".commits.nodes.commit.statusCheckRollup.contexts.checkRunCountsByState", "CheckRunStateCount", "", "state count", ""},
		{".commits.nodes.commit.statusCheckRollup.contexts.statusContextCountsByState", "StatusContextStateCount", "", "state count", ""},
		{".baseRef", "Ref", "", "branchProtectionRule", ""},
		{".baseRef.branchProtectionRule", "BranchProtectionRule", "", "requiresStrictStatusChecks requiredApprovingReviewCount", ""},
		{".headRepositoryOwner", "RepositoryOwner", "User", "id login name", ""},
		{".reviewRequests", "ReviewRequestConnection", "", "nodes", ""},
		{".reviewRequests.nodes", "ReviewRequest", "", "requestedReviewer", ""},
		{".reviewRequests.nodes.requestedReviewer", "RequestedReviewer", "User Bot Team", "login name organization slug", ""},
		{".reviewRequests.nodes.requestedReviewer.organization", "Organization", "", "login", ""},
		{".reviews", "PullRequestReviewConnection", "", "nodes pageInfo totalCount", ""},
		{".reviews.nodes", "PullRequestReview", "", "id author authorAssociation submittedAt body state commit " +
			"reactionGroups includesCreatedEdit url", ""},
		{".reviews.nodes.author", "Actor", "User", "login id name", ""},
		{".reviews.nodes.commit", "Commit", "", "oid", ""},
		{".reviews.nodes.reactionGroups", "ReactionGroup", "", "content users", ""},
		{".reviews.nodes.reactionGroups.users", "ReactorConnection", "", "totalCount", ""},
		{".reviews.pageInfo", "PageInfo", "", "hasNextPage endCursor", ""},
		{".latestReviews", "PullRequestReviewConnection", "", "nodes", ""},
		{".latestReviews.nodes", "PullRequestReview", "", "author authorAssociation submittedAt body state", ""},
		{".latestReviews.nodes.author", "Actor", "User", "login id name", ""},
		{".autoMergeRequest", "AutoMergeRequest", "", "authorEmail commitBody commitHeadline mergeMethod enabledAt enabledBy", ""},
		{".autoMergeRequest.enabledBy", "Actor", "User", "login id name", ""},
	},
	at(".parent", "Issue", "", linkedRows),
	at(".subIssues.nodes", "Issue", "", linkedRows),
	at(".subIssues.pageInfo", "PageInfo", "", pageInfoRows),
	at(".blockedBy.nodes", "Issue", "", linkedRows),
	at(".blockedBy.pageInfo", "PageInfo", "", pageInfoRows),
	at(".blocking.nodes", "Issue", "", linkedRows),
	at(".blocking.pageInfo", "PageInfo", "", pageInfoRows),
	at(".closedByPullRequestsReferences.nodes", "PullRequest", "", linkedRows),
	at(".closedByPullRequestsReferences.pageInfo", "PageInfo", "", pageInfoRows),
	at(".closingIssuesReferences.nodes", "Issue", "", linkedRows),
	at(".closingIssuesReferences.pageInfo", "PageInfo", "", pageInfoRows),
	// The head of a pull request from a fork is another repo.
	at(".headRepository", "Repository", "", relatedRepoRows),
)

// linkedRows are the places below a linked issue or pull request. It can
// be in another repo, so only its title and state and the name of its
// repo may be read. No body, no comments.
var linkedRows = []placeRow{
	{"", "", "", "id number title state url repository", ""},
	{".repository", "Repository", "", "id name nameWithOwner owner", ""},
	{".repository.owner", "RepositoryOwner", "", "id login", ""},
}

// relatedRepoRows are the places below a related repo, like the parent of
// a fork. Only its name and basic fields may be read, no repo lists, no
// issues, no code.
var relatedRepoRows = []placeRow{
	{"", "", "", "id databaseId name nameWithOwner url sshUrl owner description isPrivate hasIssuesEnabled " +
		"hasWikiEnabled viewerPermission defaultBranchRef", ""},
	{".owner", "RepositoryOwner", "", "id login", ""},
	{".defaultBranchRef", "Ref", "", "name", ""},
}

var pageInfoRows = []placeRow{{"", "", "", "hasNextPage endCursor", ""}}

// at puts path in front of the path of each row. The first row is the
// place at path itself and gets typ and conds.
func at(path, typ, conds string, rows []placeRow) []placeRow {
	out := make([]placeRow, len(rows))
	for i, r := range rows {
		r.path = path + r.path
		if i == 0 {
			r.typ, r.conds = typ, conds
		}
		out[i] = r
	}
	return out
}

func concat(lists ...[]placeRow) []placeRow {
	var out []placeRow
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

// pullRequestIDArgs are the arguments below the root that name a pull
// request by node id, as field:argument. The id is looked up with the
// node root ids in the same batched call. It must be a pull request, and
// its repo must pass the rules like the repo of a root.
var pullRequestIDArgs = map[string]bool{"isRequired:pullRequestId": true}

// payloadType is the type a mutation returns, like AddCommentPayload
// for addComment.
func payloadType(mutation string) string {
	return strings.ToUpper(mutation[:1]) + mutation[1:] + "Payload"
}

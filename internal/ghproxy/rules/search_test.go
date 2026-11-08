package rules

import (
	"strings"
	"testing"
	"unicode"
)

// TestSearchRepo covers every rule of the search text, with at least one
// allowed and one denied case each. want is the repo, or "" for a deny.
func TestSearchRepo(t *testing.T) {
	tests := []struct {
		name, text, want string
	}{
		// Space, tab, CR and LF separate words. Other whitespace, control
		// bytes and format characters deny.
		{"plain", "repo:o/r", "o/r"},
		{"space", "fix repo:o/r state:open", "o/r"},
		{"tab", "fix\trepo:o/r", "o/r"},
		{"newline", "fix\nrepo:o/r\r\n", "o/r"},
		{"vertical tab", "fix\vrepo:o/r", ""},
		{"form feed", "fix\frepo:o/r", ""},
		{"next line", "fix\u0085repo:o/r", ""},
		{"no-break space", "fix\u00a0repo:o/r", ""},
		{"em space", "fix repo:o/r\u2003x", ""},
		{"no-break space before repo", "secret x\u00a0repo:o/r", ""},
		{"ideographic space", "fix\u3000repo:o/r", ""},
		{"zero width space around OR", "secret\u200bOR\u200bx repo:o/r", ""},
		{"word joiner around OR", "secret\u2060OR\u2060x repo:o/r", ""},
		{"zero width space in word", "fi\u200bx repo:o/r", ""},
		{"soft hyphen in word", "fi\u00adx repo:o/r", ""},
		{"byte order mark", "\ufefffix repo:o/r", ""},
		{"right-to-left mark", "fix repo:o/r\u200f", ""},
		// Invisible runes that are not Cf.
		{"grapheme joiner around OR", "secret\u034fOR\u034fx repo:o/r", ""},
		{"hangul choseong filler around OR", "secret\u115fOR\u115fx repo:o/r", ""},
		{"hangul filler around OR", "secret\u3164OR\u3164x repo:o/r", ""},
		{"variation selector 16", "fix\ufe0f repo:o/r", ""},
		{"halfwidth hangul filler before repo", "x\uffa0repo:o/r", ""},
		{"variation selector 17", "fix repo:o/r\U000e0100", ""},
		{"unassigned default ignorable", "fix\U000e0fff repo:o/r", ""},
		{"visible hangul", "\u1100\u3131 repo:o/r", "o/r"},
		{"emoji", "\u2764 repo:o/r", "o/r"},
		{"nul", "repo:o/r\x00", ""},
		{"control byte", "fix\x01 repo:o/r", ""},
		{"del", "fix\x7f repo:o/r", ""},
		{"c1 control", "fix\u009b repo:o/r", ""},
		{"bad utf-8", "fix\xff repo:o/r", ""},
		{"empty", "", ""},
		{"only space", " \t ", ""},

		// Groups.
		{"group", "(a OR b) repo:o/r", "o/r"},
		{"nested groups", "((a OR b) AND NOT c) repo:o/r", "o/r"},
		{"group inside word", "x(a OR b) repo:o/r", "o/r"},
		{"paren ends word", "(a)b repo:o/r", "o/r"},
		{"paren ends word before OR", "(a)OR repo:o/r", ""},
		{"OR after paren", "repo:o/r (a)or", ""},
		{"repo in group", "( repo:o/r )", ""},
		{"repo in group with others", "(x repo:o/r)", ""},
		{"repo after open paren", "(repo:o/r) x", ""},
		{"close without open", ") repo:o/r (", ""},
		{"close too many", "(a)) repo:o/r", ""},
		{"open at end", "( a repo:o/r", ""},
		{"open in word at end", "repo:o/r a(", ""},

		// The repo: qualifier.
		{"repo last", "is:open repo:o/r", "o/r"},
		{"repo upper name", "repo:O/R", "O/R"},
		{"repo dot repo", "repo:o/.github", "o/.github"},
		{"no repo", "fix crash", ""},
		{"two repos", "repo:o/r repo:o/r", ""},
		{"negated repo", "-repo:a/b repo:o/r", ""},
		{"negated repo only", "-repo:o/r", ""},
		{"repo inside word", "x-Repo:a/b repo:o/r", ""},
		{"repo upper", "REPO:o/r", ""},
		{"repo mixed case", "Repo:o/r", ""},
		{"repo empty", "repo:", ""},
		{"repo comma", "repo:a/b,c/d", ""},
		{"repo close paren", "(x) repo:a/b)", ""},
		{"repo no slash", "repo:o", ""},
		{"repo extra slash", "repo:o/r/x", ""},
		{"repo wildcard", "repo:o/*", ""},
		{"repo wildcard owner", "repo:*/r", ""},
		{"repo .git", "repo:o/r.git", ""},
		{"repo .wiki", "repo:o/r.wiki", ""},
		{"repo trailing dot", "repo:o/r.", ""},
		{"repo owner dot", "repo:se.cret/r", ""},
		{"repo dots", "repo:o/..", ""},
		{"repo colon", "repo:o/r:x", ""},
		{"repo non-ascii", "repo:o/ré", ""},
		{"repo zero width", "repo:o/r\u200bx", ""},

		// OR, AND and NOT only inside groups.
		{"or in group", "(a or b) repo:o/r", "o/r"},
		{"not in group", "(NOT a) repo:o/r", "o/r"},
		{"word holding not", "notice repo:o/r", "o/r"},
		{"word holding or", "order:x repo:o/r", "o/r"},
		{"bare not", "not found repo:o/r", ""},
		{"bare or", "a Or b repo:o/r", ""},
		{"bare and", "a AND repo:o/r", ""},
		{"bare or at end", "repo:o/r OR", ""},

		// No quote, ' or \ inside a group.
		{"dash in group", "(a-b) repo:o/r", "o/r"},
		{"quote in group", `( "fix crash" ) repo:o/r`, ""},
		{"quote in group word", `(label:"x") repo:o/r`, ""},
		{"apostrophe in group", "(don't) repo:o/r", ""},
		{"backslash in group", `(a\b) repo:o/r`, ""},

		// No \ at depth zero.
		{"slash at depth zero", "a/b repo:o/r", "o/r"},
		{"backslash at depth zero", `label:\"x\" repo:o/r`, ""},
		{"backslash alone", `\ repo:o/r`, ""},

		// No org:, user: or owner:, in any case, at any depth.
		{"organization word", "organization repo:o/r", "o/r"},
		{"author", "author:u repo:o/r", "o/r"},
		{"org", "org:o repo:o/r", ""},
		{"user in group", "(USER:u) repo:o/r", ""},
		{"owner mixed case", "Owner:o repo:o/r", ""},
		{"org in quote", `label:"org:x" repo:o/r`, ""},
		{"org inside word", "-org:x repo:o/r", ""},
		{"user inside word", "myuser:x repo:o/r", ""},

		// Quotes.
		{"quote in word", `label:"good first" repo:o/r`, "o/r"},
		{"quoted phrase", `"fix crash" repo:o/r`, "o/r"},
		{"quote with tab", "\"fix\tcrash\" repo:o/r", "o/r"},
		{"empty quote", `"" repo:o/r`, "o/r"},
		{"phrase holding or", `"orange" repo:o/r`, "o/r"},
		{"phrase with dashes", `"x-or-y" repo:o/r`, "o/r"},
		{"two quotes in word", `label:"a b"x"c d" repo:o/r`, "o/r"},
		{"odd quotes", `label:"x repo:o/r`, ""},
		{"odd quotes at end", `repo:o/r "`, ""},
		{"repo in quote", `"repo:o/r"`, ""},
		{"repo in phrase", `"x repo:o/r y"`, ""},
		{"repo in quote and outside", `label:"repo:a/b" repo:o/r`, ""},
		{"quote hides repo", `-label:"x repo:a/b y" secret`, ""},
		{"open paren in quote", `label:"a (b" repo:o/r`, ""},
		{"close paren in quote", `label:"a)" repo:o/r`, ""},
		{"or in quote", `"x OR y" repo:o/r`, ""},
		{"and in quote", `"x and" repo:o/r`, ""},
		{"not in quote", `label:"NOT" repo:o/r`, ""},
		{"not after tab in quote", "\"x\tnot\" repo:o/r", ""},
		{"apostrophe", `'x' repo:o/r`, ""},
		{"apostrophe in word", "don't repo:o/r", ""},
		{"apostrophe in quote", `label:"don't" repo:o/r`, ""},

		// Shapes gh sends.
		{"gh pr list --search", "( fix crash ) repo:o/r state:open type:pr", "o/r"},
		{"gh issue list --label", `label:"good first" repo:o/r state:open type:issue`, "o/r"},
		{"gh search issues --repo", "( crash ) repo:o/r type:issue", "o/r"},
		{"gh search issues phrase", `( "fix crash" ) repo:o/r type:issue`, ""},
		{"gh api repo in quote", `-label:"x repo:a/b y" secret`, ""},
		{"gh api single quote", `-label:'x repo:a/b y' secret`, ""},
		{"gh search two repos", "( x ) (repo:a/b OR repo:c/d) type:issue", ""},
		{"gh search code not", "not found repo:o/r", ""},
		{"gh is group", "(is:private OR is:public) repo:o/r type:issue", "o/r"},
		{"gh code search words", "fix crash repo:o/r", "o/r"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, why := searchRepo(tt.text)
			if got != tt.want {
				t.Fatalf("searchRepo(%q) = %q, %q, want %q", tt.text, got, why, tt.want)
			}
			if (why == "") != (tt.want != "") {
				t.Errorf("searchRepo(%q) reason %q with repo %q", tt.text, why, got)
			}
		})
	}
}

// TestSearchInvisible checks the reason for an invisible rune that is
// not Cf, and the shape of the defaultIgnorable table.
func TestSearchInvisible(t *testing.T) {
	if _, why := searchRepo("secret\u034fOR\u034fx repo:o/r"); why != "search text holds an invisible character" {
		t.Errorf("reason %q", why)
	}
	// Unicode 15.0.0 lists 4174 Default_Ignorable_Code_Point runes.
	n, latin := 0, 0
	prev := rune(-1)
	for _, r := range defaultIgnorable.R16 {
		if rune(r.Lo) <= prev || r.Hi < r.Lo || r.Stride != 1 {
			t.Fatalf("bad range %+v", r)
		}
		if r.Hi <= unicode.MaxLatin1 {
			latin++
		}
		prev = rune(r.Hi)
		n += int(r.Hi-r.Lo) + 1
	}
	for _, r := range defaultIgnorable.R32 {
		if rune(r.Lo) <= prev || r.Hi < r.Lo || r.Stride != 1 {
			t.Fatalf("bad range %+v", r)
		}
		prev = rune(r.Hi)
		n += int(r.Hi-r.Lo) + 1
	}
	if n != 4174 || latin != defaultIgnorable.LatinOffset {
		t.Errorf("%d runes, latin offset %d, want 4174 and %d", n, defaultIgnorable.LatinOffset, latin)
	}
}

// TestRESTSearch covers REST search: paths, query keys, form decoding
// and the access rules for the repo.
func TestRESTSearch(t *testing.T) {
	cfgOR := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermRead}}}
	cfgPrivate := Config{HasSection: true, Rules: []Rule{{Match: "o/private", Permission: PermRead}}}
	q := "q=repo:o/r"
	runDecide(t, []decideCase{
		{"issues", cfgOR, r("GET", api, "/search/issues", q), true, "rest-read", Done},
		{"code", cfgOR, r("GET", api, "/search/code", q), true, "rest-read", Done},
		{"commits", cfgOR, r("GET", api, "/search/commits", q), true, "rest-read", Done},
		{"repositories", cfgOR, r("GET", api, "/search/repositories", q), true, "rest-read", Done},
		{"head", cfgOR, r("HEAD", api, "/search/issues", q), true, "rest-read", Done},
		{"write rule", cfgWrite, r("GET", api, "/search/issues", q), true, "rest-read", Done},

		// Each allowed key, then all of them.
		{"page", cfgOR, r("GET", api, "/search/issues", q+"&page=2"), true, "rest-read", Done},
		{"per_page", cfgOR, r("GET", api, "/search/issues", q+"&per_page=100"), true, "rest-read", Done},
		{"sort", cfgOR, r("GET", api, "/search/issues", q+"&sort=created"), true, "rest-read", Done},
		{"order", cfgOR, r("GET", api, "/search/issues", q+"&order=desc"), true, "rest-read", Done},
		{"advanced_search", cfgOR, r("GET", api, "/search/issues", q+"&advanced_search=true"), true, "rest-read", Done},
		{"search_type", cfgOR, r("GET", api, "/search/issues", q+"&search_type=x"), true, "rest-read", Done},
		{"all keys", cfgOR, r("GET", api, "/search/issues",
			"page=1&per_page=30&sort=x&order=asc&advanced_search=true&search_type=y&"+q), true, "rest-read", Done},
		{"values not checked", cfgOR, r("GET", api, "/search/issues", q+"&page=x%20y"), true, "rest-read", Done},

		{"unknown key", cfgOR, r("GET", api, "/search/issues", q+"&x=1"), false, "search", Done},
		{"array key", cfgOR, r("GET", api, "/search/issues", "q[]=repo:o/r"), false, "search", Done},
		{"key upper", cfgOR, r("GET", api, "/search/issues", "Q=repo:o/r"), false, "search", Done},
		{"duplicate q", cfgOR, r("GET", api, "/search/issues", q+"&"+q), false, "search", Done},
		{"duplicate page", cfgOR, r("GET", api, "/search/issues", q+"&page=1&page=2"), false, "search", Done},
		{"no q", cfgOR, r("GET", api, "/search/issues", "page=1"), false, "search", Done},
		{"no query", cfgOR, r("GET", api, "/search/issues", ""), false, "search", Done},
		{"empty q", cfgOR, r("GET", api, "/search/issues", "q="), false, "search", Done},
		{"semicolon", cfgOR, r("GET", api, "/search/issues", q+";x=1"), false, "search", Done},
		{"bad escape", cfgOR, r("GET", api, "/search/issues", q+"%zz"), false, "search", Done},

		// Form decoding: + is a space, %2B a plain +.
		{"plus is space", cfgOR, r("GET", api, "/search/issues", "q=fix+repo:o/r+is:open"), true, "rest-read", Done},
		{"escaped space", cfgOR, r("GET", api, "/search/issues", "q=fix%20repo%3Ao%2Fr"), true, "rest-read", Done},
		{"plus or", cfgOR, r("GET", api, "/search/issues", "q=repo:a/b+OR+repo:c/d"), false, "search", Done},
		{"plus not", cfgOR, r("GET", api, "/search/issues", "q=not+found+repo:o/r"), false, "search", Done},
		{"escaped plus", cfgOR, r("GET", api, "/search/issues", "q=repo:o/r%2Bis:open"), false, "search", Done},
		{"escaped plus or", cfgOR, r("GET", api, "/search/issues", "q=a%2BOR%2Bb+repo:o/r"), true, "rest-read", Done},
		{"escaped nul", cfgOR, r("GET", api, "/search/issues", "q=repo:o/r%00"), false, "search", Done},
		{"escaped no-break space", cfgOR, r("GET", api, "/search/issues", "q=secret+x%C2%A0repo:o/r"), false, "search", Done},
		{"escaped zero width space", cfgOR, r("GET", api, "/search/issues", "q=secret%E2%80%8BOR%E2%80%8Bx+repo:o/r"), false, "search", Done},
		{"escaped grapheme joiner", cfgOR, r("GET", api, "/search/issues", "q=secret%CD%8FOR%CD%8Fx+repo:o/r"), false, "search", Done},
		{"escaped quote in group", cfgOR, r("GET", api, "/search/issues", "q=(%22a%22)+repo:o/r"), false, "search", Done},

		// Other search paths.
		{"users", cfgWrite, r("GET", api, "/search/users", q), false, "search", Done},
		{"labels", cfgWrite, r("GET", api, "/search/labels", q), false, "search", Done},
		{"topics", cfgWrite, r("GET", api, "/search/topics", q), false, "search", Done},
		{"issues sub", cfgWrite, r("GET", api, "/search/issues/x", q), false, "search", Done},
		{"issues upper", cfgWrite, r("GET", api, "/search/Issues", q), false, "search", Done},
		{"search upper", cfgWrite, r("GET", api, "/Search/issues", q), false, "repo-unknown", Done},
		{"escaped search", cfgWrite, r("GET", api, "/search/%69ssues", q), false, "rest", Done},
		{"trailing slash", cfgWrite, r("GET", api, "/search/issues/", q), false, "rest", Done},
		{"post", cfgWrite, r("POST", api, "/search/issues", q), false, "rest-write", Done},

		// The repo goes through the access rules.
		{"repo without rule", cfgOR, r("GET", api, "/search/issues", "q=repo:o/other"), false, "rest-read", Done},
		{"public repo without rule", cfgPrivate, r("GET", api, "/search/issues", "q=repo:cli/cli"), false, "rest-read", Done},
		{"no section", cfgNone, r("GET", api, "/search/issues", q), false, "rest-read", Done},
		{"empty list", cfgEmpty, r("GET", api, "/search/issues", q), false, "rest-read", Done},
		// The search check is step 3, before the config rule.
		{"bad search no section", cfgNone, r("GET", api, "/search/issues", "q=x"), false, "search", Done},
	})

	// The repo and the rule show up for the log.
	d := Decide(r("GET", api, "/search/issues", "q=repo:O/R"), cfgOR)
	if !d.Allow || d.Repo != "O/R" || d.Cfg != 1 {
		t.Errorf("allow fields: %+v", d)
	}
	d = Decide(r("GET", api, "/search/issues", "q=repo:cli/cli"), cfgPrivate)
	want := "stillsuit: denied by GitHub proxy: GET /search/issues, no github rule matches cli/cli"
	if d.Allow || d.Repo != "cli/cli" || d.Reason != want {
		t.Errorf("public repo: %+v", d)
	}
	// The query never shows up in the text.
	d = Decide(r("GET", api, "/search/issues", "q=secret+repo:o/r&secret=1"), cfgOR)
	if d.Allow || strings.Contains(d.Reason, "secret") {
		t.Errorf("query in text: %q", d.Reason)
	}
}

// TestGraphQLSearch checks the search root field of a GraphQL query: the
// search text goes through searchRepo, and the repo through the rules.
func TestGraphQLSearch(t *testing.T) {
	cfgOR := Config{HasSection: true, Rules: []Rule{{Match: "o/r", Permission: PermRead}}}
	search := func(args string) string {
		return `{ search(` + args + `) { issueCount nodes { ... on Issue { title } } } }`
	}
	textVar := func(q string) map[string]any { return map[string]any{"q": q} }
	const withVar = `query($q: String!) { search(query: $q, type: ISSUE, first: 10) { issueCount } }`
	tests := []struct {
		name  string
		cfg   Config
		query string
		vars  any
		rule  string
		want  string
	}{
		{"literal", cfgOR, search(`query: "repo:o/r is:open", type: ISSUE, first: 10`), nil, "graphql-query", ""},
		{"variable", cfgOR, withVar, textVar("( fix crash ) repo:o/r state:open type:pr"), "graphql-query", ""},
		{"last and after", cfgOR, search(`type: ISSUE, last: 10, after: "c", query: "repo:o/r"`), nil, "graphql-query", ""},
		{"aliased", cfgOR, `{ a: search(query: "repo:o/r", type: ISSUE, first: 1) { n: issueCount } }`, nil, "graphql-query", ""},
		{"edges", cfgOR, `{ search(query: "repo:o/r", type: ISSUE, first: 1) { edges { node { ... on PullRequest { title } } } } }`, nil, "graphql-query", ""},
		{"default grant", Config{Defaults: []DefaultGrant{{Repo: "o/r", Permission: PermRead, Remote: "origin"}}},
			withVar, textVar("repo:o/r"), "graphql-query", ""},

		// The search text.
		{"no repo", cfgOR, withVar, textVar("is:open"), "search", "no rule allows POST /graphql: search needs exactly one repo: qualifier"},
		{"two repos", cfgOR, withVar, textVar("repo:o/r repo:o/s"), "search", "no rule allows POST /graphql: search needs exactly one repo: qualifier"},
		{"repo in a group", cfgOR, withVar, textVar("(repo:o/r OR repo:o/s)"), "search",
			"no rule allows POST /graphql: search needs exactly one repo: qualifier"},
		{"org", cfgOR, withVar, textVar("repo:o/r org:o"), "search", "no rule allows POST /graphql: search text holds org:"},
		{"or outside a group", cfgOR, withVar, textVar("repo:o/r OR x"), "search", "no rule allows POST /graphql: search text has OR outside a group"},
		{"second root decides", cfgOR, `{ a: search(query: "repo:o/r", type: ISSUE, first: 1) { issueCount } b: search(query: "x", type: ISSUE, first: 1) { issueCount } }`,
			nil, "search", "no rule allows POST /graphql: search needs exactly one repo: qualifier"},

		// The arguments.
		{"no query", cfgOR, search(`type: ISSUE, first: 10`), nil, "graphql", "no rule allows POST /graphql: search needs a query"},
		{"query twice", cfgOR, search(`query: "repo:o/r", query: "repo:o/s", type: ISSUE`), nil, "graphql",
			"no rule allows POST /graphql: search takes query, type, first, last and after only, each once"},
		{"other argument", cfgOR, search(`query: "repo:o/r", type: ISSUE, before: "c"`), nil, "graphql",
			"no rule allows POST /graphql: search takes query, type, first, last and after only, each once"},
		{"query number", cfgOR, search(`query: 1, type: ISSUE`), nil, "graphql",
			"no rule allows POST /graphql: search query must be a string literal or a string variable"},
		{"query variable missing", cfgOR, withVar, map[string]any{}, "graphql",
			"no rule allows POST /graphql: search query must be a string literal or a string variable"},

		// The selection.
		{"repository results", cfgOR, `{ search(query: "repo:o/r", type: REPOSITORY, first: 1) { nodes { ... on Repository { name } } } }`, nil, "graphql",
			"no rule allows POST /graphql: fragment on Repository is not allowed at search.nodes"},
		{"repositoryCount", cfgOR, `{ search(query: "repo:o/r", type: REPOSITORY, first: 1) { repositoryCount } }`, nil, "graphql",
			"no rule allows POST /graphql: field SearchResultItemConnection.repositoryCount is not allowed"},

		// The repo goes through the access rules.
		{"repo without rule", cfgOR, withVar, textVar("repo:o/other"), "graphql-query", "POST /graphql, no github rule matches o/other"},
		{"no section", cfgNone, withVar, textVar("repo:o/r"), "graphql-query", "POST /graphql, no github section in the config"},
		// The search check comes before the config rule.
		{"bad search no section", cfgNone, withVar, textVar("x"), "search", "no rule allows POST /graphql: search needs exactly one repo: qualifier"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := Decide(mutReq(t, tt.query, tt.vars), tt.cfg)
			if d.Allow != (tt.want == "") || d.Rule != tt.rule || d.Pending != Done {
				t.Fatalf("got %+v", d)
			}
			if tt.want != "" && d.Reason != denyPrefix+tt.want {
				t.Errorf("reason %q", d.Reason)
			}
			if tt.want == "" && d.Repo != "o/r" {
				t.Errorf("repo %q", d.Repo)
			}
		})
	}
}

# GitHub proxy

The proxy runs inside `stillsuit` on the host. It holds the GitHub token and adds it to requests that a rule allows. The token never enters the container. The proxy stops when `stillsuit` exits.

Which repos the agent can reach, and whether it can write, comes from the `github` section of the config file alone, see [Access rules](#access-rules). The current repo is no exception: a rule names it with a placeholder. Without a rule, only clone and fetch of public repos work, and they go out without the token, see [Clone and fetch without a rule](#clone-and-fetch-without-a-rule). The developer can change the rules of a running session, see [Changes during a session](#changes-during-a-session).

The agent uses normal `git` and `gh`. Their GitHub traffic goes through the proxy. Everything else keeps its normal path. A request that skips the proxy reaches GitHub without a token. It fails or stays anonymous. The one exception is an `ssh_hosts` entry for GitHub, which lets ssh use the developer's own key, see [ssh.md](ssh.md#allowlist).

## Listener and access

- Listens on `127.0.0.1` on a random port. Never on another address.
- Needs a per-session password: user `stillsuit`, 32 random bytes, sent as `Proxy-Authorization: Basic`.
- A wrong or missing password gets 407.
- A request that is not `CONNECT` gets 405. Plain HTTP proxying is not supported.
- The container reaches it as `host.containers.internal:<port>`, see [container.md](container.md) for the Linux mapping.
- The password keeps out other host processes and other containers. Any process in the container can read it and use the proxy. The rules are the only limit.

## Routing in the container

- git: the per-URL setting `http.https://github.com/.proxy` is set at run time through `GIT_CONFIG_*`. Tools that use git (pip `git+https`, npm GitHub deps, `go get`) are covered.
- gh: a wrapper script sets `HTTPS_PROXY` to the GitHub proxy for `gh` only, see [image.md](image.md).
- Not covered: direct API calls such as `curl https://api.github.com`. They fail with a visible auth error.
- SSH remotes (`git@github.com:` and `ssh://git@github.com/`) are rewritten to HTTPS, so they use the proxy too.

## Token

- Read at start with `gh auth token --hostname github.com`. This also happens when the session has no GitHub access at all, and a missing `gh` login is still fatal. This keeps the start the same for every config.
- Read again during the session, because `gh` logins can hold tokens that expire after hours. `gh` renews such a token itself when it is asked for one in its last 10 minutes. The old token stops working then.
  - The first request of a session reads it again, and so does a request that comes 5 minutes or more after the last read. There is one read at a time, and requests wait for it.
  - A 401 from GitHub reads it again too, at most once per 5 seconds. With a new token, the proxy repeats the request once. A request with a streamed body, such as a git pack, cannot be repeated. The client gets the 401, and the next request uses the new token.
  - When a read fails, the old token stays and the log gets a `token-error` line.
  - A clone or fetch without a rule never reads it, also not after a 401.
  - A read goes on when its request is cancelled. Killing `gh` while it renews a token can lose the login.
- The account is the one that is active in `gh` at start. A later `gh auth switch` does not change a running session. `gh` before 2.40 cannot be asked for one account, so there the session follows the active one. With `GH_TOKEN` or `GITHUB_TOKEN` set on the host, the token comes from that variable.
- Kept in memory only. Never written, never logged. The proxy also scrubs every token of the session and its Basic form from its own log lines.
- A token with a space or a character outside printable ASCII is refused.
- Header on requests that a rule allows:

| Host | Header |
| --- | --- |
| `github.com` | `Authorization: Basic base64(x-access-token:<token>)` |
| `api.github.com` | `Authorization: token <token>` |
| `uploads.github.com` | `Authorization: token <token>` |

The proxy always overwrites the header. It never swaps a placeholder. A clone or fetch without a rule gets no header.

## Access rules

The `github` section of the config file (`~/.config/stillsuit/config.json`, or the file given with `--config`) is an ordered list of rules, see [cli.md](cli.md). Each rule is `{ "match": "owner/repo", "permissions": "<name>" }`.

```json
"github": [
  { "match": "@origin", "permissions": "write" },
  { "match": "@remotes", "permissions": "read" },
  { "match": "myorg/secret-repo", "permissions": "read" },
  { "match": "myorg/*", "permissions": "write" },
  { "match": "*/*", "permissions": "read" }
]
```

- `match` is `owner/repo`. A `*` stands for any run of characters, also none, inside one name. It never crosses the `/`. Matching ignores case.
- A `match` with a `.` in the owner part is a config error, because owner names have no dots, see [cli.md](cli.md).
- `match` can also be a placeholder, `@origin` or `@remotes`, for the GitHub repos behind the remotes of the current dir, see [current-repo.md](current-repo.md#placeholders). A placeholder rule matches the repos of its set, compared without case. With an empty set it matches nothing and keeps its number.
- The first rule that matches the repo wins. Later rules are not looked at, even if they grant more. So a narrow rule can sit in front of a wide one. This holds for placeholder rules too.
- Checks that count rules count every rule: the repo-less reads, and the GraphQL pre-checks before a node lookup. A placeholder rule counts like a plain rule, also with an empty set and also when an earlier rule shadows all its repos. It grants no repo then, so the repo check after the pre-check denies.
- A repo that matches no rule is denied, reads included. The one exception is [clone and fetch without a rule](#clone-and-fetch-without-a-rule). This also holds for the current repo.
- No `github` section, or an empty list, matches no repo.

Permission sets:

| Name | Allows |
| --- | --- |
| `read` | clone and fetch, REST reads, GraphQL queries. |
| `write` | everything in `read`, plus the writes in [Write rules](#write-rules) |

Rules and permission sets are two separate concepts on purpose. A rule says which repos. A permission set says what is allowed. This is the extension point for later: custom permission sets and finer rules can be added without changing the shape of the config. A `delete` permission is on the [roadmap](../roadmap.md).

### Clone and fetch without a rule

Public repos can be cloned and fetched without a rule. This is for submodules and git dependencies (pip `git+https`, npm, `go get`) in sessions with narrow rules. It is always on, also with an empty list and with no `github` section.

- When no rule matches the repo, the proxy sends the request to GitHub without the token. GitHub decides what is public. The proxy does no lookup and keeps no state for it.
- It covers exactly the two requests with the permission `read` on `github.com` in the [Rules](#rules) table: `info/refs?service=git-upload-pack` and `git-upload-pack`. All request checks apply first.
- Everything else still needs a rule: push, `gh`, REST, search, GraphQL and LFS.
- When a rule matches, the token is used, also for a public repo. A request is never switched between with and without the token.
- When GitHub answers 401, 403, 404 or 429, the client gets a deny, see [Deny messages](#deny-messages). The status, headers and body of GitHub do not pass. The repo can be private or missing, or GitHub throttles requests without a token.
- Any other answer passes as for a repo with a rule.

### Placeholder rules

A placeholder rule names the GitHub repos behind the remotes of the current dir, see [current-repo.md](current-repo.md#placeholders). The sets are fixed at start.

- `@origin` covers the repos behind the remote `origin`, `@remotes` the repos behind every remote.
- It is an ordinary rule. It has a number, and the first matching rule decides. A wildcard rule in front of it wins for the current repo.
- In deny messages it shows its match, for example `rule 2 (@remotes) grants read`. In log lines it shows as `cfg=<n>` like any rule.
- `@remotes write` gives write to upstream too. For a fork, write `@origin write` then `@remotes read`.

### Changes during a session

`stillsuit add github`, `remove github` and `list github` change and show the rules of a running session, see [control.md](control.md#github).

- The proxy checks each request against the rules as they are when the request arrives. This holds for every request on an open connection too.
- A request that was allowed runs to its end. A change never closes a connection.
- The first rule added to a session without a `github` section starts the list. Denials then say `no github rule matches`.
- An added rule counts like a rule from the config.
- Removing the last rule leaves only [clone and fetch without a rule](#clone-and-fetch-without-a-rule), also for the current repo.
- Rule numbers in deny messages and in `cfg=<n>` log lines refer to the list at the time of the request. The log shows the whole list after each change.
- The node lookup cache stays. It holds repo names, not decisions.
- Nothing is written back to the config file.
- A remove does not take back what already happened: clones, fetches, pushes and anything the agent read. This is an accepted risk, see [control.md](control.md#remove-github).

### How a request is tied to a repo

| Request | Repo comes from |
| --- | --- |
| git on `github.com` | `/{owner}/{repo}[.git]/...` in the path |
| REST on `api.github.com` and `uploads.github.com` | `/repos/{owner}/{repo}/...` in the path |
| REST search | the one `repo:` qualifier in the search text, see [Search](#search) |
| REST path in the repo-less read list below | none, see below |
| any other REST path, for example `/repositories/{id}/...`, `/orgs/{o}/repos` or `/notifications` | not possible, denied with rule `repo-unknown` |
| GraphQL query | each root field and each `isRequired(pullRequestId)`, see [GraphQL queries](#graphql-queries) |
| GraphQL mutation | the node id in the input, resolved by the proxy, see [GraphQL mutations](#graphql-mutations) |

With the token, a session reads only the repos its rules match. This holds for git, REST and GraphQL alike. A public repo needs a rule for everything but clone and fetch. A read that would show repo data without naming the repo is denied.

The repo-less read list is closed. It holds `GET` and `HEAD` on exactly these paths:

| Path | Used for |
| --- | --- |
| `/` | `gh auth status` reads the token scopes there |
| `/user` | the developer's own profile |
| `/users/{login}` | a plain profile read |
| `/rate_limit` | the rate limit |
| `/meta` | GitHub's public metadata |
| `/licenses` and `/licenses/{key}` | the license list |

Everything else at account level is denied, because it lists or shows repos outside the rules. Examples are `/notifications`, every path under `/orgs`, `/user/repos`, `/users/{login}/repos` and other repo lists. So `gh repo list`, `gh org list` and notification reads fail. Gists, emojis and octocat are not in the list either. Nothing in the agent flow needs them.

The first three segments of every REST path must have no `%`, and the `repos` segment is compared ignoring case. A path that is neither under `/repos/{owner}/{repo}`, nor a search, nor in this list is denied. So an escape like `/%72epos` or a repo-scoped path outside `/repos/` cannot slip past the repo check.

A repo-less read is allowed when at least one rule exists, a placeholder rule included. Writes with no repo are always denied.

A renamed or transferred repo is matched under the name in the request. GitHub answers an old name with a 301 to `/repositories/{id}/...`. The proxy does not follow it. That path is denied with `repo-unknown`, so the client fails. Use the new name.

### Links into other repos

Some reads of an allowed repo show data of other repos. Titles and states of linked issues and pull requests may be read. Bodies, comments and code of other repos may not. Names and basic fields of a related repo, such as the parent of a fork, may be read too.

These REST reads under `/repos/{owner}/{repo}` are denied with rule `cross-repo`, in the `no rule allows` form. Segment names are compared ignoring case. Each row also covers every path below it. A trailing slash, as in `/forks/`, is denied too, but with rule `rest`, because the [path rules](#path-rules) deny the empty segment first.

| Path under `/repos/{o}/{r}` | Why |
| --- | --- |
| `/forks` | lists other repos |
| `/compare/{basehead}` where `{basehead}` holds a `:`, also as `%3A` | the `owner:branch` form compares with a branch of another repo. Branch names never hold a `:`. |
| `/issues/{n}/timeline` | cross-reference events hold the full issue of the other repo, body included |
| `/issues/{n}/sub_issues`, `/issues/{n}/parent`, `/issues/{n}/dependencies` | full issues, body included, which can be in other repos |
| `/commits/{ref}/pulls` | pull requests of the commit, which can be in other repos, like `associatedPullRequests` in GraphQL |

`gh` uses none of these reads. It reads parent, sub-issues and blockers through GraphQL.

REST answers that hold a repo object of another repo stay allowed. Examples are `head.repo` of a pull request from a fork and `parent` and `source` of a fork. They hold the repo name and metadata, not bodies or code.

GraphQL limits the same links through the [field allowlist](#graphql-queries).

Commits of other repos in the same fork network can still be read by a known SHA, through git and through REST reads such as `/commits/{sha}`. GitHub keeps one object store per fork network, so the proxy cannot tell where a commit came from. This is an accepted risk, see [overview.md](overview.md).

### Search

A search is tied to the one repo its search text names. This holds for REST search and for the GraphQL `search` field. It keeps `gh pr list`, `gh issue list --search`, `gh pr status` and `gh search` with `--repo` working.

- REST search is `GET` or `HEAD` on `/search/issues`, `/search/code`, `/search/commits` and `/search/repositories`. Other search paths, such as `/search/users`, are denied.
- The URL query of a REST search has exactly one `q`. It may also hold `page`, `per_page`, `sort`, `order`, `advanced_search` and `search_type`, each at most once. Any other key, or a duplicate, is denied. The proxy does not check their values.
- The URL query is decoded like a form: `+` is a space, then `%` escapes are decoded. So `repo:a/b+OR+repo:c/d` holds the word `OR`, and `%2B` is a plain `+`.
- The search text must be valid UTF-8.
- Whitespace separates words in the search text: space, tab, carriage return and newline. Any other Unicode space, such as a no-break space, denies the search, and so does any other control byte. GitHub might split words on these where the proxy does not, or the other way round.
- A format character, such as a zero width space (U+200B), a word joiner (U+2060) or a soft hyphen, denies the search anywhere in the text. It is invisible, and GitHub might read it as whitespace.
- Any other Unicode default ignorable rune (`Default_Ignorable_Code_Point`) denies the search too, for example a combining grapheme joiner (U+034F), a Hangul filler (U+115F, U+3164) or a variation selector (U+FE0F). These are invisible as well.
- Whitespace inside a quote at depth zero does not separate words, see Quotes below.

The search text names exactly one repo, and that repo sits outside every group. Groups and the words `OR`, `AND` and `NOT` are allowed only inside groups. At depth zero, words are joined by an implicit AND only, so the `repo:` qualifier limits the whole search, whatever the groups hold. `gh` needs this, because it wraps the search words in a group: `( fix crash ) repo:o/r state:open type:pr`.

Groups:

- Each `(` opens a group and each `)` closes the last open one. This holds wherever the parenthesis sits, also inside a word. A parenthesis inside a quote denies the search, see Quotes below.
- For the group checks, a parenthesis also ends a word and is a word of its own. So `(a)OR` is the four words `(`, `a`, `)` and `OR`.
- The depth of a word is the number of groups open where it starts. A word at depth zero is outside every group.
- A `)` with no open group denies the search, and so does a group still open at the end of the text.

The `repo:` qualifier:

- A word that holds `repo:` anywhere, in any case, counts as a `repo:` qualifier. So `-repo:a/b`, `(repo:a/b` and `-label:"x repo:a/b y"` count.
- The search text has exactly one such word. It is `repo:owner/name`, at depth zero, outside quotes, with whitespace or the start or end of the text on both sides.
- The `repo:` of that word is lowercase. `REPO:o/r` and `Repo:o/r` count as `repo:` words but are denied, in case GitHub does not read them as a qualifier.
- The value runs up to the next whitespace. So in `repo:a/b,c/d` the value is `a/b,c/d`, and in `repo:a/b)` it is `a/b)`. Both fail the name rules.
- The name follows the [name rules](#path-rules). It has no wildcard.
- The repo needs a rule with `read`, like any other read. A public repo without one is denied.

Other words:

- No word at depth zero is `OR`, `AND` or `NOT`, in any case. So a bare `not` or `or` outside groups denies the search, even when the developer meant a plain word.
- No word inside a group holds a `"`, a `'` or a `\`. A quote or an escape could hide a parenthesis from the proxy and move the `repo:` into a group.
- No word at depth zero holds a `\`. `gh` quotes a value that holds a `"` as `\"`, and the proxy does not read escapes.
- No word holds `org:`, `user:` or `owner:`, in any case, at any depth.

Quotes:

GitHub reads a quoted phrase as plain text. So a quote can hide a `repo:` from GitHub, as in `-label:"x repo:a/b y" secret`. The proxy reads quotes at depth zero the same way, so it sees what GitHub sees:

- A `"` at depth zero opens a quote, and the next `"` closes it. A quote can start and end inside a word, as in `label:"good first"`.
- A quoted phrase is part of one word. Whitespace inside it does not separate words. So `label:"good first"` is one word.
- An odd number of `"` in the search text denies the search.
- A `repo:` inside a quote makes its word count as a `repo:` qualifier. That word is not `repo:owner/name`, so the search is denied.
- A `(` or `)` inside a quote denies the search, and so does `OR`, `AND` or `NOT` in any case as a whitespace-separated part of the phrase. If GitHub ever reads the quote differently, the phrase still holds no group and no operator.
- Only `"` is a quote. A `'` at depth zero denies the search. GitHub documents only `"` as a quote. If GitHub also read `'` as one, a `repo:` inside `'...'` would hide from GitHub. So searches like `don't` fail for now.

Shapes `gh` sends:

| `gh` call | Search text | Result |
| --- | --- | --- |
| `gh pr list --search "fix crash"` | `( fix crash ) repo:o/r state:open type:pr` | allowed |
| `gh issue list --label "good first"` | `label:"good first" repo:o/r state:open type:issue` | allowed, the quote is at depth zero |
| `gh search issues --repo o/r crash` | `( crash ) repo:o/r type:issue` | allowed |
| `gh search issues --repo o/r "fix crash"` | `( "fix crash" ) repo:o/r type:issue` | denied, quote inside a group |
| `gh api` on `search/issues` with this `q` | `-label:"x repo:a/b y" secret` | denied, `repo:` inside a quote |
| `gh api` on `search/issues` with this `q` | `-label:'x repo:a/b y' secret` | denied, `'` at depth zero |
| `gh search issues --repo a/b --repo c/d x` | `( x ) (repo:a/b OR repo:c/d) type:issue` | denied, two `repo:` words inside a group |
| `gh search code --repo o/r not found` | `not found repo:o/r` | denied, `not` at depth zero |

`gh` combines several values of `is:` and `in:` into a group with `OR`, for example `(is:private OR is:public)`. Such a group holds no `repo:` and no quote, so it passes. Code, commit and repo searches, and hosts without advanced issue search, get the words without a group. There a bare `OR`, `AND` or `NOT` in any case denies.

A search that breaks these rules is denied with rule `search`, in the `no rule allows` form with the reason. The proxy never adds or rewrites a qualifier.

## Rules

These rules apply to requests inside an intercepted `CONNECT` to `github.com:443`, `api.github.com:443` or `uploads.github.com:443`. Two more hosts get a plain tunnel with no token, and every other `CONNECT` target is refused, see [Interception and tunnels](#interception-and-tunnels). Inside an intercepted connection, everything not listed here is denied. The decision uses the host, the method, the path, the query and, for GraphQL and git push, the body. `gh` never sends a body with a REST read, so a `GET` or `HEAD` on `api.github.com` with a body is denied. This also holds for a chunked body of unknown length.

Every allow below also needs a matching [access rule](#access-rules), a placeholder rule included, with the permission shown. The first two rows also work [without a rule](#clone-and-fetch-without-a-rule). Rows marked write need the `write` permission, all others need `read`.

| Host | Request | Permission | Rule name |
| --- | --- | --- | --- |
| `github.com` | `GET /{owner}/{repo}[.git]/info/refs?service=git-upload-pack` | read | `git-upload-pack-refs` |
| `github.com` | `POST /{owner}/{repo}[.git]/git-upload-pack` with no query | read | `git-upload-pack` |
| `github.com` | `info/refs` with `service=git-receive-pack`, or `POST git-receive-pack` | write, see [Git push](#git-push) | `git-receive-pack` |
| `github.com` | any other path or method | deny | `git`, `git-info-refs`, `git-upload-pack` |
| `api.github.com` | `GET` or `HEAD` on `/repos/{owner}/{repo}/...` or on a path in the repo-less read list | read | `rest-read` |
| `api.github.com` | `GET` or `HEAD` on a path in [Links into other repos](#links-into-other-repos) | deny, `no rule allows` form | `cross-repo` |
| `api.github.com` | `GET` or `HEAD` on a search path with a search text that passes [Search](#search) | read | `rest-read` |
| `api.github.com` | `GET` or `HEAD` on a search path with any other search text | deny, `no rule allows` form | `search` |
| `api.github.com` | writes in the [Write rules](#write-rules) table | write | `rest-write-releases` |
| `api.github.com` | any other write, for example pull request, issue or comment routes | deny | `rest-write` |
| `api.github.com` | the requests in [Never allowed](#never-allowed) | deny | `never` |
| `api.github.com` | `POST /graphql` where every operation is a `query` that passes [GraphQL queries](#graphql-queries) | read | `graphql-query` |
| `api.github.com` | `POST /graphql` with a `query` that does not pass [GraphQL queries](#graphql-queries) | deny, `no rule allows` form | `graphql`, `search` for the search text, `graphql-project` for a project field |
| `api.github.com` | `POST /graphql` with an allowed mutation | write, see [GraphQL mutations](#graphql-mutations) | `graphql-mutation` |
| `api.github.com` | `POST /graphql` with any other mutation, a `subscription`, or a document that does not parse | deny, `no rule allows` form | `graphql` |
| `api.github.com` | `GET /graphql`, or any path variant of it | deny | `graphql` |
| `api.github.com` | any path whose first segment is `api` (any case, also decoded) | deny | `rest` |
| `api.github.com` | `GET` or `HEAD` with a body, other than on a path variant of `/graphql` | deny, `no rule allows` form | `rest` |
| `uploads.github.com` | `POST` release asset upload, see [Write rules](#write-rules) | write | `rest-write-release-asset-upload` |
| `uploads.github.com` | anything else | deny | `uploads` |

The inner `Host` header must equal the `CONNECT` host, case-insensitive, with an optional `:443`. Another port, a subdomain or a trailing dot is denied with rule `host`.

### Path rules

- git paths must be `/{owner}/{repo}` plus `.git` optional, then `info/refs`, `git-upload-pack` or `git-receive-pack`.
  - `info/refs` needs a query of exactly `service=git-upload-pack` or `service=git-receive-pack`. Any other or duplicate key is denied.
  - No `%` is allowed in git paths.
- Name rules apply to every owner and repo segment, in git paths, in `/repos/{owner}/{repo}` REST paths and in the repo name returned by a node lookup:
  - Repo names use letters, digits, `-`, `_` and `.`. A repo name may start with one dot (`.github`). Repo names of only dots or starting with `..` are denied.
  - Owner names use letters, digits, `-` and `_`. They have no dots. GitHub owner names never contain one, so `secret.` cannot stand in for the owner `secret`.
  - After removing one optional lowercase `.git` suffix (git paths only), the repo name must not end in `.git`, `.wiki` or `.`, in any case. So `secret.git`, `secret.GIT`, `secret.` and `secret.wiki` are denied. `{owner}/{repo}.wiki.git` is a separate repo that no rule can match, and wikis are not supported.
  - This stops a path that GitHub resolves to `secret` from getting the permission of a different rule.
  - The denial rule is `git` for git paths and `repo-unknown` for REST.
- Paths with an empty segment (`//`), a `.` or `..` segment, a backslash, a space, a control byte or a non-ASCII byte are denied.
- REST paths with `%2f`, `%2e`, `%5c` or `%00` are denied, and so are bad escapes. Other escapes (for example `%20`) are allowed.
- One exception: `%2F` in any case is allowed in the last part of these `GET` and `HEAD` paths on `api.github.com`, because `gh` sends a `/` in a name that way. Paths are under `/repos/{owner}/{repo}`:
  - `contents/{path}`
  - `git/ref/{ref}`, for example for the tag lookup of `gh skill preview`
  - `releases/tags/{tag}`
  - `rules/branches/{branch}`
- This is safe because the rules decide on the path with `%2F` decoded, so it reads nothing that a plain `/` does not. All path rules apply to the decoded path. A path with both `%2F` and `%25` is denied, because `%25` can hide a second encoding. The proxy forwards the path without decoding the `%2F`.
- On `api.github.com`, a first segment that starts with `graphql` (any case, any suffix, also decoded) is denied unless the request is exactly `POST /graphql`. This closes variants like `/graphql.json` and `/%67raphql`. No real REST endpoint starts that way. Paths under `/api`, such as `/api/graphql`, are denied by the `rest` rule.

### GraphQL rules

- Method `POST` and path exactly `/graphql`. No URL query string.
- Exactly one `Content-Type` header, `application/json`, with at most a `charset=utf-8` parameter. Forms and multipart are denied.
- No `Content-Encoding`.
- The body is at most 1 MiB. The proxy forwards exactly the bytes it checked.
- The body is one JSON object with no duplicate keys at any depth, also inside `variables`, no trailing data and only the fields `query`, `operationName` and `variables`.
- Keys are compared exactly and case-sensitively after unescaping. `QUERY` is an unknown field, it never stands in for `query`.
- `operationName`, if present, is a string or null.
- `query` is a non-empty string that parses and has at least one operation.
- A document where every operation is a `query` is a read. A document with several queries is allowed. Each query is checked as described in [GraphQL queries](#graphql-queries).
- A document with a `mutation` is checked as described in [GraphQL mutations](#graphql-mutations). A `subscription` is denied.

### GraphQL queries

A query is tied to repos through its root fields. The proxy checks the whole document against a closed list of root fields and a field allowlist per type. Anything it cannot tie to a repo, or does not know, denies the whole document. The proxy has no copy of GitHub's schema. It does not filter responses.

Root fields:

| Root field | Repo comes from |
| --- | --- |
| `repository(owner, name)` | the `owner` and `name` arguments |
| `node(id)` | the repo of the node, resolved by the node lookup |
| `nodes(ids)` | the repo of each node, resolved by the node lookup |
| `search(query)` | the one `repo:` qualifier, see [Search](#search) |
| `viewer` | none, a repo-less read like `GET /user` |
| `__type(name)` | none, a repo-less read like `viewer` |

- Any other root field is denied, for example `organization`, `user`, `repositoryOwner`, `relay`, `resource` and `__schema`. `__typename` is allowed anywhere.
- `__type` is the only introspection root. `gh` uses it to check which features the server has, for example before every search on `github.com`: `SearchType: __type(name: "SearchType") { enumValues(includeDeprecated: true) { name } }`. The rules:
  - `name` is a string literal, not a variable
  - the selection holds only `name`, `enumValues` and `fields`
  - `enumValues` and `fields` take only the argument `includeDeprecated` and select only `name`
- Aliases are fine. Several roots in one document are fine, also for different repos. Each repo needs a rule with `read`. The first repo that fails decides the denial.
- Arguments that name a repo or a node are string literals or variables that hold strings. The `ids` argument of `nodes` is a list of strings, as a literal or in a variable. An empty list denies the document, it has no repo to tie. Owner and repo names follow the [name rules](#path-rules).
- `repository` takes only `owner` and `name`, each once. Any other argument is denied, also `followRenames`.
- `search` takes only `query`, `type`, `first`, `last` and `after`, each once. `query` is required and is a string literal or a variable that holds a string. Any other argument is denied.
- `repository` follows renames. An old name that a rule matches can return the renamed repo, even when no rule matches its new name. This is an accepted risk, see [overview.md](overview.md). The REST rule is stricter, see [How a request is tied to a repo](#how-a-request-is-tied-to-a-repo).
- `isRequired(pullRequestId)` on a status check (`gh pr checks`) names a pull request by node id. The id is a string literal or a variable that holds a string. It is looked up and decided like a node root id, in the same batched call: the node must be a PullRequest, and its repo must match a rule with `read`. A document is tied to every such repo too. `pullRequestNumber` is not allowed.
- `node` and `nodes` take Issue and PullRequest ids only. An id that cannot be resolved, or a node of another type, denies the document with rule `repo-unknown`. So `gh discussion` commands that read a comment through `node` with a DiscussionComment id fail.
- A document holds at most 100 node ids, in `node`, `nodes` and `isRequired` together. Literal ids and ids in variables count, and so does every occurrence: a repeated id, or a fragment spread twice, counts each time. The lookup works as for [mutations](#graphql-mutations), with the same cache, but it is one upstream call per document:
  - PullRequest ids come from the cache when they are in it
  - all other ids go upstream together in one fixed `nodes(ids)` query
  - the call has the timeouts of a forwarded request, see [Timeouts](#timeouts)
  - each id writes its own `lookup` line
  - the answer is matched to the ids by position and count, not by id, because GitHub may answer an id in another format than the one asked. An answered id that equals a different asked id denies the document with rule `repo-unknown`, and nothing from that answer is cached
- `viewer` is the developer's user. Its allowed fields are in the field allowlist below. Connections such as `repositories` or `organizations` are not in it.
- When no rule exists at all, a query is denied before any lookup.

Field allowlist:

- A hand-written table lists the allowed fields at each place in a query that `gh` reads, and the type each field returns. It is tested against queries captured from `gh`.
- A place is the path of fields from the root. The allowed fields depend on the place, not only on the type. For example, an Issue under `closingIssuesReferences` is not an Issue under `repository.issue`, and can allow fewer fields.
- A field that is not in the table for its place is denied. So is a place that is not in the table. A new field or place is added by hand.
- Each field takes only the arguments the table lists for it at its place. A field with no list takes none. Any other argument denies the document, also under an alias or with a variable. The values are not checked, apart from the root rules above. No field below the root may take an argument that picks a repo or a node, for example `name` on `User.repository`. The one exception is `isRequired(pullRequestId)`, see above. Some arguments pick something inside the repo and are allowed. For example, `object(expression)` names a git object of the repo, like the REST contents and git reads. `ref(qualifiedName)` names a branch or tag of the repo, and only its `id` may be read. `discussions(categoryId)` only filters the discussions of the repo.
- Fragments and inline fragments are allowed. Their type condition must be a type the table knows for that place.
- Only the directives `@include` and `@skip` are allowed, on fields, fragment spreads and inline fragments. They can only leave fields out. A directive on an operation, a fragment definition or a variable definition denies the document.
- A fragment is checked again at every place it is used. Passing at one place says nothing about another.
- These deny the whole document:
  - a fragment that spreads itself, directly or through other fragments
  - a spread of a fragment that is not defined
  - a fragment that is defined but never used
  - two fragments with the same name
- Fields nest at most 25 deep, counted from the root field after fragments are expanded. Fragments and inline fragments add no level. After expansion a document has at most 10000 fields. Deeper or larger documents are denied. The deepest `gh` queries are about half as deep.
- Fields that reach data of other repos are left out of the table. Examples:
  - `owner { repositories }`, `author { repositories }` and other repo lists on users and organizations
  - `forks`
  - `associatedPullRequests` on a commit
  - `projectItems` and `projectCards`. A project belongs to an owner, not a repo, so project titles and field values could come from outside the rules. `gh issue view`, `gh pr view` and `gh pr edit` read projects in a query of their own, and that query is denied, with a body that `gh` ignores, so that `gh` shows the item without projects, see [Deny messages](#deny-messages).
  - `projects` and `projectsV2` on a repo, for the same reason
- `viewerDefaultCommitEmail` and `viewerPossibleCommitEmails` are left out too. They hold the email addresses of the developer's account, not data of the repo.
- A ruleset can belong to the organization of the repo. The table allows what `gh ruleset list` shows: `databaseId`, `name`, `target`, `enforcement`, the name of the owner and the number of rules. The conditions are left out, they can name other repos.
- Issue templates, pull request templates, contact links, funding links and the code of conduct can come from the `.github` repo of the owner. They are allowed, because GitHub shows them as part of this repo.
- A branch linked to an issue can be in another repo. Only its name and the `url` of its repo are allowed.
- `submodule.gitUrl` of a directory listing can name another repo. It is allowed, because it is content of this repo.
- Linked issues and pull requests can be in other repos. Examples are `parent`, `subIssues`, `blockedBy`, `blocking`, `closingIssuesReferences`, `closedByPullRequestsReferences` and the `source` of a timeline cross-reference. Below them the table allows only:
  - `id`, `number`, `title`, `state`, `url` and `__typename`
  - `repository` with `id`, `name`, `nameWithOwner` and `owner { id login }`
  - the connection fields `nodes`, `totalCount` and `pageInfo { hasNextPage endCursor }`
- A related repo can be another repo too. Examples are `parent` of a fork, `templateRepository`, and `headRepository` of a pull request from a fork. Below them the table allows only the naming and basic fields `gh` reads:
  - `id`, `databaseId`, `name`, `nameWithOwner`, `url`, `sshUrl` and `__typename`
  - `owner { id login }`
  - `description`, `isPrivate`, `hasIssuesEnabled`, `hasWikiEnabled`, `viewerPermission` and `defaultBranchRef { name }`
- `headRepositoryOwner` of a pull request allows only `id`, `login` and `name`.
- So `gh issue view` with its default fields and the `RepositoryInfo` and `RepositoryNetwork` queries of `gh` keep working. Bodies, comments, files and commits of the linked items stay denied.

A query that `gh` sends with a field the table does not have fails with a visible deny. Update the table when a new `gh` version needs a new field.

The table covers the `--json` fields and the other GraphQL reads of `gh` v2.108.0 on one repo. Reads that only serve a denied write are not in the table, for example `issueTypes`. These reads of one repo stay unsupported:

| `gh` read | Why |
| --- | --- |
| `projectItems` and `projectCards` in `gh pr` and `gh issue`, `projects` and `projectsV2` in `gh repo view --json` | projects belong to an owner |
| `viewerDefaultCommitEmail` and `viewerPossibleCommitEmails` in `gh repo view --json` | account data, not repo data |
| `gh discussion view` with a comment id or comment URL | reads the comment through `node`, which takes only Issue and PullRequest ids |
| `gh skill install` | reads the GraphQL field `Release.tagCommit`, which is not in the table |
| `gh release verify` and `gh release verify-asset` | the tag lookup works, but trust data and signatures come from hosts off the [GitHub host list](egress.md#github-hosts) |
| `gh secret` and `gh variable` reads with an `--env` name that holds a `/`, and `gh release create --fail-on-no-commits` when the latest tag holds one | `gh` sends the `/` as `%2F` on a path where the [path rules](#path-rules) deny it |

## Write rules

All rows need a matching rule with `write`. Paths are under `/repos/{owner}/{repo}`, written `...` below. `{id}` is digits only. The table is the full list. Anything not in it is denied. It is meant to be used as a table test.

| Host | Method | Path | Rule name |
| --- | --- | --- | --- |
| `api.github.com` | POST | `.../releases` | `rest-write-releases` |
| `api.github.com` | PATCH | `.../releases/{id}` | `rest-write-releases` |
| `api.github.com` | PATCH | `.../releases/assets/{id}` | `rest-write-releases` |
| `api.github.com` | POST | `.../releases/generate-notes` | `rest-write-releases` |
| `uploads.github.com` | POST | `.../releases/{id}/assets` with a `name` query and an optional `label` query | `rest-write-release-asset-upload` |

Details:

- Paths match exactly. A trailing slash is denied. The API routes take no query string. A query on them is denied.
- Upload queries may hold `name` and `label` only, each at most once. Any other key or a duplicate is denied.
- Release asset uploads are streamed with no size limit. The 1 MiB body limit is only for GraphQL.
- Creating a release can create its tag. This is accepted.
- No body is inspected on these routes. The proxy does not check what a release says.
- Pull request, issue and comment endpoints and `POST .../git/refs` are not in the list. They are denied with the normal no-rule message. GraphQL mutations and push cover the day-to-day flow.
- Each write is allowed over one path only, the one `gh` uses. Reads work over REST and GraphQL. The supported surface for agents is `gh` commands, not raw `gh api` calls.
- Fields like labels, assignees, milestone and projects inside an allowed GraphQL mutation pass. Only the separate mutations for them are denied.
- `generate-notes` is used by `gh release create --generate-notes`.
- Merging a PR is not in the list, so it stays denied. This includes `PUT .../pulls/{n}/merge`, auto merge and `merge-upstream`.
- Review endpoints, label endpoints, forks and `PATCH .../git/refs/...` are not in the list, so they are denied.

### Never allowed

These are denied even with `write`. The rule name is `never`. The list applies after the request checks of step 1 in the [decision order](#deny-messages). So a request that fails those checks gets their rule instead, for example `DELETE /graphql` gets `graphql` and `DELETE /api/x` gets `rest`. The list is for the deny message and for tests. The list is not what protects. The protection is that anything not in the tables above is denied.

Every row applies to methods other than `GET` and `HEAD`. Reads on the same paths follow `rest-read`, so `gh run list` works. In the paths, `**` means any further segments, also none, and `{o}`, `{r}` and `{b}` are single segments.

| Method | Path | Why |
| --- | --- | --- |
| `DELETE` | any path that passes the request checks, on every host | no deletes of any kind |
| `PATCH` | `/repos/{o}/{r}` | repo settings |
| any | `/repos/{o}/{r}/branches/{b}/protection/**`, `/repos/{o}/{r}/rulesets/**`, `/repos/{o}/{r}/pages/**`, `/repos/{o}/{r}/environments/**` | branch protection, rulesets, pages, environments |
| `POST` | `/user/repos`, `/orgs/{o}/repos`, `/repos/{o}/{r}/transfer`, `/repos/{o}/{r}/forks` | repo create, transfer and fork |
| any | `/repos/{o}/{r}/hooks/**`, `/repos/{o}/{r}/keys/**`, `/repos/{o}/{r}/collaborators/**`, `/repos/{o}/{r}/invitations/**` | webhooks, deploy keys, access |
| any | `/repos/{o}/{r}/actions/**`, `/repos/{o}/{r}/dependabot/**`, `/repos/{o}/{r}/codespaces/**` | secrets, workflow dispatch and changes |
| `POST` | `/repos/{o}/{r}/dispatches` | repository dispatch |
| `PATCH` | `/repos/{o}/{r}/git/refs/**` | force-style ref updates |

Two body-based cases also use rule `never`: a push that deletes a ref and a push that moves an existing tag, see [Git push](#git-push).

A workflow file can still change by pushing it. The proxy cannot see file content in a push.

### Git push

A push is two requests: `GET info/refs?service=git-receive-pack`, then `POST git-receive-pack`. Both need `write`.

- The body starts with pkt-lines. The allowed kinds before the commands are `shallow` lines and the command lines. Each command is `<old> <new> <ref>`. The first one carries the capabilities after a NUL byte. Any other line kind is denied.
- The proxy reads the ref commands at the start of the `POST` body, then streams the rest (the pack) as it is. The command part is limited to 64 KiB.
- Parsing stops at the first flush packet. Push options come after it and are not read.
- An empty command list (only a flush packet) is allowed. It is a probe.
- A `push-cert` block is denied.
- `Content-Encoding` on the `POST` is denied. The path takes no query.
- A ref outside `refs/heads/` and `refs/tags/` is denied. The prefixes are compared case-sensitively.
- A command that deletes a ref (new id all zeros) is denied.
- A command that moves an existing tag (old id not zeros, ref under `refs/tags/`) is denied.
- A non-fast-forward update of a branch cannot be detected. The proxy has no objects to compare. A force push passes.
- The pack is not inspected. A push can carry any content, also workflow files.

The real guard against bad pushes, for example to the default branch, is branch protection on the server. The proxy only narrows what the host token can do.

### GraphQL mutations

`gh` uses GraphQL for day-to-day PR and issue work. A mutation is allowed when all of these hold:

- the document has exactly one operation, a `mutation`, with exactly one root field
- the root field is in the list below, aliases are fine
- no fragment spread or inline fragment appears in the root selection set, and a `__typename` sibling counts as a second root field, so it is denied
- fragment definitions elsewhere in the document are denied, because the checked operation does not need them
- the selection under the root field passes the field allowlist and the limits of [GraphQL queries](#graphql-queries). Its first place is the payload type of the mutation, for example `AddCommentPayload`. So a mutation reads back no more than a query could. `addComment` cannot reach other repos through `subject`.
- the root field takes exactly one argument, `input: $input`, and `variables.input` is an object with a string in the id field named below. Inline input literals are denied. `variables` may hold the key `input` only. The declared type of `$input` is not checked, the GitHub server validates it.
- the repo behind that id matches a rule with `write`

The checks above run first. When no rule at all grants `write`, the mutation is denied before any lookup.

The proxy finds the repo itself. It sends a fixed GraphQL query for that node id with the host token. The query asks for the repo name with owner. The answer is cached for the session, keyed by id and type, for Repository and PullRequest ids only. A repo rename can make a cached name stale. This is an accepted risk, see [overview.md](overview.md). Issue and IssueComment ids can move to another repo by transfer, so they are looked up on every request. If the lookup fails, or the node is not of the expected type, the mutation is denied.

The lookup goes upstream like a forwarded request, through the same transport and with the same timeouts. Each lookup writes a `lookup` line to the session log with the node type, the id and the repo, or the reason it failed.

| Mutation | Id field in `input` | Node type | Used by |
| --- | --- | --- | --- |
| `createPullRequest` | `repositoryId` | Repository | `gh pr create` (title, body, base, head, draft, maintainer can modify) |
| `updatePullRequest` | `pullRequestId` | PullRequest | `gh pr edit` with title, body, base or milestone, `gh pr create` to set labels and milestone, `gh issue edit` on a PR number |
| `closePullRequest` | `pullRequestId` | PullRequest | `gh pr close`, `gh issue close` on a PR number |
| `reopenPullRequest` | `pullRequestId` | PullRequest | `gh pr reopen`, `gh issue reopen` on a PR number |
| `convertPullRequestToDraft` | `pullRequestId` | PullRequest | `gh pr ready --undo` |
| `markPullRequestReadyForReview` | `pullRequestId` | PullRequest | `gh pr ready` |
| `createIssue` | `repositoryId` | Repository | `gh issue create` with title, body, labels and milestone |
| `updateIssue` | `id` | Issue | `gh issue edit` with title, body or milestone |
| `closeIssue` | `issueId` | Issue | `gh issue close` |
| `reopenIssue` | `issueId` | Issue | `gh issue reopen` |
| `addComment` | `subjectId` | Issue or PullRequest | `gh pr comment`, `gh issue comment` |
| `updateIssueComment` | `id` | IssueComment | `gh pr comment --edit-last`, `gh issue comment --edit-last` |

The list is the minimum for creating and editing PRs, issues and comments. The "Used by" column was checked against the `gh` v2.103.3 source, and `--label` and `--milestone` against v2.108.0. `--label` on `gh pr create` and `gh issue create` works: `gh` reads the labels of the repo and sends their ids in a listed mutation. `--milestone` works the same way, also on `gh pr edit` and `gh issue edit`. Flags that add reviewers, assignees or projects, or that change labels later (`--reviewer`, `--assignee`, `--project`, `--add-label`, `--remove-label`, `--add-reviewer`) use mutations that are not listed. Those calls fail, and for `gh pr create` the PR may already exist when the second call is denied. Everything else stays denied, for example merge, auto merge, reviews, the label, assignee and project mutations, and every `delete*` mutation.

## Deny messages

A denied request gets status 403. The reason says why the request is denied.

- Git protocol requests on `github.com` get the reason and a newline as `text/plain; charset=utf-8`. git prints a 403 body only when it is text/plain.
- Everything else in an intercepted connection gets a JSON body in the GitHub error format, `{"message": "<reason>"}`, with `Content-Type: application/json; charset=utf-8`. `gh api` and other clients parse the body, so they show the reason.

A denial before the request is classified, such as a bad request target or Host header, follows the CONNECT host.

The upstream is not contacted, with two exceptions:

- the node lookup for a GraphQL mutation or the node ids of a query (`node`, `nodes`, `isRequired`), see [GraphQL mutations](#graphql-mutations)
- a clone or fetch without a rule that GitHub refuses, see [Clone and fetch without a rule](#clone-and-fetch-without-a-rule)

The formats:

```
stillsuit: denied by GitHub proxy: POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read
stillsuit: denied by GitHub proxy: POST /repos/up/r/releases needs permission write, rule 1 (@remotes) grants read
stillsuit: denied by GitHub proxy: GET /repos/o/r/releases, no github rule matches o/r
stillsuit: denied by GitHub proxy: GET /repos/o/r/releases, no github section in the config
stillsuit: denied by GitHub proxy: GET /o/r.git/info/refs, no github rule matches o/r, and GitHub refused it without a token
stillsuit: denied by GitHub proxy: GET /o/r.git/info/refs, no github section in the config, and GitHub refused it without a token
stillsuit: denied by GitHub proxy: DELETE /repos/o/r/issues/1 is never allowed
stillsuit: denied by GitHub proxy: no rule allows PUT /repos/o/r/pulls/1/merge
stillsuit: denied by GitHub proxy: POST /graphql createIssue needs permission write, no rule grants write
stillsuit: denied by GitHub proxy: POST /o/r.git/git-receive-pack is never allowed: deletes refs/heads/x
stillsuit: denied by GitHub proxy: POST /graphql, no github rule matches o/other
stillsuit: denied by GitHub proxy: no rule allows POST /graphql: field Repository.forks is not allowed
stillsuit: denied by GitHub proxy: no rule allows GET /search/issues: search needs exactly one repo: qualifier
stillsuit: denied by GitHub proxy: no rule allows GET /repos/o/r/forks: reads other repos
stillsuit: denied by GitHub proxy: no rule allows GET /search/issues: a read must not have a body
stillsuit: denied by GitHub proxy: GET /orgs/o/repos, could not tie the request to a repo
```

- Rules are counted from 1 in the order of the session list. It starts as the config list and changes with `stillsuit add github` and `remove github`. The text shows the number and the `match` value. A placeholder rule shows its placeholder: `POST /repos/me/app/releases needs permission write, rule 2 (@remotes) grants read`.
- The `no rule allows PUT ...` form is for a request that no table lists, such as a pull request write. Its rule name is `rest-write` for REST writes. It names no config rule.
- `no github rule matches`, `no github section` and the `needs permission` form with a rule number are for requests that a table lists. `no github rule matches` and `no github section` come first. `needs permission` comes when a rule matched with too little. `no github rule matches` and `no github section` mean that no rule covers the repo. No deny message names a remote.
- `and GitHub refused it without a token` follows only on a clone or fetch. The text does not tell whether the repo is private, missing or throttled.
- A GraphQL query names the repo of the root that failed.
- A repo found by the node lookup, for a mutation or a node id of a query, is not named. The text names the node id instead: `POST /graphql, no github rule matches the repo of node <id>`. Otherwise any node id would tell the client the name of a private repo the token can see. The repo is in the `lookup` line of the session log, which the container cannot read.
- A request with no repo, such as `GET /user`, leaves the repo out: `GET /user, no github section in the config` or `GET /user, no github rule matches`.
- All denial reasons start with `stillsuit: denied by GitHub proxy`. The formats above show the reason, not the whole body.
- One deny has another reason: a GraphQL query denied because it selects `projectItems` or `projectCards`. The body is JSON as for every deny, with the usual deny text plus `, Resource not accessible by proxy rules` at the end:

  ```
  {"message":"stillsuit: denied by GitHub proxy: no rule allows POST /graphql: field Issue.projectItems is not allowed, Resource not accessible by proxy rules"}
  ```

  `gh issue view`, `gh pr view` and `gh pr edit` send that query on its own. `gh` fails the whole command on any other 403, but ignores a project error whose text contains `Resource not accessible by`. So the issue or pull request shows without project info. The project data stays denied. This relies on that `gh` string match, the pinned fixture version catches a change on a bump. The rule name in the log is `graphql-project`.
- Decision order, for table tests:
  1. request checks (host, path, headers, a body on a REST read)
  2. `never` (`is never allowed`)
  3. the table lookup (`no rule allows`)
  4. for a GraphQL mutation, or a query with node ids, the node lookup. When no rule at all grants `write`, the mutation is denied here before any lookup, with `no rule grants write`. When no rule exists at all, the query is denied here before any lookup, with the text of step 5.
  5. the config rule (`no github rule matches`, `no github section`). A clone or fetch goes out without the token here, and is denied only when GitHub refuses it.
  6. the permission (`needs permission`)
  7. body checks of a push (`is never allowed: <reason>`), because the body is read last

  So a `DELETE` on a repo with no rule gets `is never allowed`. A `DELETE` that fails a request check, such as `DELETE /graphql`, gets the rule of that check.
- A reason can follow after a colon, for example `git push deletes a ref`.

Method and path in the text are printable ASCII and cut at 200 bytes. The path has no query, like the log line. An empty `github` list gets the same `no github rule matches` text as a repo with no matching rule.

Other denials have their own text and rule name. They get 403 unless noted:

| Rule name | Cause |
| --- | --- |
| `request-target` | the inner request target is an absolute URL, not a path |
| `host` | the inner `Host` header differs from the `CONNECT` host |
| `repo-unknown` | the request names a repo by id, is an account-level REST read outside the repo-less read list, a REST repo name breaks the name rules, or a node id of a mutation or query cannot be resolved. The text says `could not tie the request to a repo` |
| `upgrade` | an `Upgrade` header is present |
| `method-override` | a header like `X-HTTP-Method-Override`, `X-HTTP-Method` or `X-Method-Override` is present. A `_` in the name counts as `-` |
| `sni` | the client sends a TLS server name that differs from the `CONNECT` host. The connection closes |
| `tunnel-target` | a tunnel to a host off the [GitHub host list](egress.md#github-hosts), to a port other than 443, or to a loopback, link-local, unspecified or multicast address |
| `connect-only` | the request is not `CONNECT`. Status 405 |
| `connect-target` | the `CONNECT` target is not `host:port`. Status 400 |

## Token injection invariants

- The token goes only to `github.com`, `api.github.com` and `uploads.github.com`.
- The token goes only on a request that a rule allows, and on the node lookups. A clone or fetch without a rule never holds it. Such a request goes through its own forwarder, which does not have the token.
- The upstream is always the `CONNECT` target. The inner `Host` header must match it. Absolute request URLs are refused.
- TLS to the upstream is verified. The token is sent only over such a connection. Compression is off.
- Plain HTTP requests are refused.
- The proxy follows no redirects, with one exception: [Actions downloads](#actions-downloads). That request holds no token and no client header.
- Client `Authorization`, `Cookie`, `Forwarded` and `Proxy-*` headers are dropped, and so are request trailers.
- Method override headers are denied.
- Upgrade requests are denied, so a 101 cannot turn the connection into something the rules do not see.
- ALPN offers only `http/1.1`.

## Interception and tunnels

`CONNECT github.com:443`, `CONNECT api.github.com:443` and `CONNECT uploads.github.com:443`:

- The proxy ends TLS with a leaf from the stillsuit CA, see [image.md](image.md) for the CA.
- Each inner request is checked as described above and forwarded to the same host.
- Responses are streamed and flushed at once.
- An upstream TLS error (untrusted CA, wrong name) gives a generic 502. Nothing is sent.

`CONNECT codeload.github.com:443` and `CONNECT release-assets.githubusercontent.com:443` are plain TCP tunnels with no TLS termination and no token. gh reaches them through redirects for archives and release assets. Every other `CONNECT` target is refused with `tunnel-target`, including `github.com` on another port. See the [GitHub host list](egress.md#github-hosts). Tunnels refuse loopback, link-local (including `169.254.169.254`), unspecified and multicast addresses. The check runs on the dialed IP after DNS, so names that resolve to loopback are refused too. A tunnel through an upstream proxy skips this check, because the upstream proxy resolves the name, see the accepted risks in [overview.md](overview.md).

Out of scope, so failures are expected:

- git LFS
- `raw.githubusercontent.com` for private repos
- GitHub Enterprise hosts
- gh downloads from hosts off the [GitHub host list](egress.md#github-hosts), except [Actions downloads](#actions-downloads)

Each git command shows one `auth-fail` log line. curl sends the first `CONNECT` without credentials, gets 407 and retries. This is normal.

## Actions downloads

GitHub answers a log or artifact download with a 302 to a signed URL on another host. The container cannot reach that host. So the proxy fetches the URL on the host and streams the answer to the client in place of the 302. This makes `gh run view --log`, `gh run view --log-failed` and `gh run download` work.

It applies to `GET` on exactly these paths of `api.github.com`, with digits only as ids. The rules check the request first, so the repo needs `read`:

- `/repos/{owner}/{repo}/actions/runs/{id}/logs`
- `/repos/{owner}/{repo}/actions/runs/{id}/attempts/{n}/logs`
- `/repos/{owner}/{repo}/actions/jobs/{id}/logs`
- `/repos/{owner}/{repo}/actions/artifacts/{id}/zip`

Any answer other than a 302 passes as it is. So does every redirect of any other request.

The request to the target:

- The target must be an `https` URL on port 443, with a host name and no user info. IP addresses and `localhost` are refused.
- The address check after DNS is the one for tunnels. Through an upstream proxy it is skipped, see the accepted risks in [overview.md](overview.md).
- It is a new request. It holds no token and no header of the client.
- TLS is verified like all upstream traffic.

The answer:

- The status passes as it is, for example a 403 for an expired signature.
- Of the headers only `Content-Type`, `Content-Length`, `Content-Encoding` and `Content-Disposition` pass.
- The body has no size limit. The download stops when the client disconnects.
- A missing `Location`, a refused target, a second redirect, a status below 200 or a failed connection gives a 502 with a JSON `message` that starts with `stillsuit: GitHub proxy could not download from`.

The signature in the URL is a credential. The log and the error texts name only the host. One exception: when the download host echoes the request in a malformed answer, the logged cause can hold part of the signed URL or all of it. The client never sees it.

Rejected: tunnels to the storage hosts. Their names vary, so the tunnel list would need a name pattern. Anyone can register an Azure storage account with a name that matches. The proxy cannot see the traffic in a tunnel, so the agent could send data there.

## Upstream proxy

When the host is behind an upstream proxy, the GitHub proxy sends its outbound traffic through it.

- GitHub traffic, tunnels and Actions downloads use `HTTPS_PROXY` and `NO_PROXY`, like curl. `HTTP_PROXY` alone is not used for them.
- Proxy schemes other than `http` and `https` make the start fail, and so does an unparsable setting. The error text is fixed and never holds the proxy URL.
- Tunnels and Actions downloads through the upstream proxy send their own `CONNECT` with Basic auth taken from the proxy URL.
- Upstream TLS trusts the host system store plus the certificates in `proxy_ca_file`. Set the file when the upstream proxy inspects TLS.

## Timeouts

| Case | Limit |
| --- | --- |
| TLS handshake and dials | 15 s |
| Request headers | 30 s |
| Idle HTTP connection | 2 min |
| Upstream response headers | 2 min |
| Idle tunnel | 5 min |
| Close, wait for handlers | 5 s |

## Logging

One line per request goes to the session log, see [session.md](session.md). It holds the decision, the method, the host, the path and the matched rule. The path has no query. For a request tied to a repo it also holds `cfg=<n>`, the number of the matching config rule, or `cfg=none`. An allowed GraphQL query tied to several repos holds one value per root tied to a repo, joined by commas, for example `cfg=2,1`. A deny for a missing permission holds `need=<permission>`. `token=none` marks a clone or fetch without a rule, sent without the token. When GitHub refuses it, a `deny` line with the status of GitHub follows. The token is never logged.

```
ghproxy: allow GET api.github.com /user rule=rest-read
ghproxy: allow POST api.github.com /repos/o/r/releases rule=rest-write-releases cfg=2
ghproxy: deny POST api.github.com /repos/o/r/releases rule=rest-write-releases need=write cfg=1
ghproxy: allow GET github.com /o/r.git/info/refs rule=git-upload-pack-refs cfg=none token=none
ghproxy: deny GET github.com /o/r.git/info/refs rule=git-upload-pack-refs cfg=none token=none status=404
ghproxy: tunnel codeload.github.com:443
ghproxy: download results-receiver.actions.githubusercontent.com:443
```

An Actions download gets a `download` line after its `allow` line, or `download-error` when it fails.

Other line kinds: `lookup`, `auth-fail`, `upstream-error`, `tunnel-error`, `download-error`, `tls-error` and `token-error`.

What is logged at which level is a design note for later, see [../architecture.md](../architecture.md).

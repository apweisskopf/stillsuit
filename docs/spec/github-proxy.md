# GitHub proxy

The proxy runs inside `stillsuit` on the host. It holds the GitHub token and adds it to allowed requests. The token never enters the container. The proxy stops when `stillsuit` exits.

Which repos the agent can reach, and whether it can write, comes from the `github` section of the config file and from the default grant for the current repo, see [Access rules](#access-rules). Without either, all GitHub access is denied. The developer can change the rules of a running session, see [Changes during a session](#changes-during-a-session). The default grant stays.

The agent uses normal `git` and `gh`. Their GitHub traffic goes through the proxy. Everything else keeps its normal path. A request that skips the proxy reaches GitHub without a token. It fails or stays anonymous. Nothing leaks, so egress needs no lockdown. The one exception is an `ssh_hosts` entry for GitHub, which lets ssh use the developer's own key, see [ssh.md](ssh.md#allowlist).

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

- Read once at start with `gh auth token --hostname github.com`. This also happens when the session has no GitHub access at all, and a missing `gh` login is still fatal. This keeps the start the same for every config.
- Kept in memory only. Never written, never logged. The log writer also scrubs the token and its Basic form from every line.
- A token with a space or a character outside printable ASCII is refused.
- Header on allowed requests:

| Host | Header |
| --- | --- |
| `github.com` | `Authorization: Basic base64(x-access-token:<token>)` |
| `api.github.com` | `Authorization: token <token>` |
| `uploads.github.com` | `Authorization: token <token>` |

The proxy always overwrites the header. It never swaps a placeholder.

## Access rules

The `github` section of the config file (`~/.config/stillsuit/config.json`, or the file given with `--config`) is an ordered list of rules, see [cli.md](cli.md). Each rule is `{ "match": "owner/repo", "permissions": "<name>" }`.

```json
"github": [
  { "match": "myorg/secret-repo", "permissions": "read" },
  { "match": "myorg/*", "permissions": "write" },
  { "match": "*/*", "permissions": "read" }
]
```

- `match` is `owner/repo`. A `*` stands for any run of characters, also none, inside one name. It never crosses the `/`. Matching ignores case.
- A `match` with a `.` in the owner part is a config error, because owner names have no dots, see [cli.md](cli.md).
- The first rule that matches the repo wins. Later rules are not looked at, even if they grant more. So a narrow rule can sit in front of a wide one.
- A repo that matches no rule gets the default grant when it is the current repo, see [Default grant](#default-grant). Any other repo is denied entirely, reads included.
- No `github` section, or an empty list, denies every repo except the default grant.

Permission sets:

| Name | Allows |
| --- | --- |
| `read` | clone and fetch, REST reads, GraphQL queries. |
| `write` | everything in `read`, plus the writes in [Write rules](#write-rules) |

Rules and permission sets are two separate concepts on purpose. A rule says which repos. A permission set says what is allowed. This is the extension point for later: custom permission sets and finer rules can be added without changing the shape of the config. See [../roadmap.md](../roadmap.md).

### Default grant

When the current dir is a git repo with remotes on `github.com`, those repos get a default level, see [current-repo.md](current-repo.md). The levels and repos are fixed at start.

- The default grant is checked after the rules. It applies only when no rule matches the repo. A matching rule decides, even when it grants less.
- A level of `read` or `write` works like a rule with that permission set. `no` grants nothing.
- The default grant is not a rule. It has no number and does not shift the rule numbers.
- In deny messages it shows as `the default for remote <name>`. The remote name is escaped and chosen as in [current-repo.md](current-repo.md#remotes). In log lines it shows as `cfg=default`.
- A repo whose only default is `no` counts as a repo with no default grant. Its requests log `cfg=none` and are denied with `no github rule matches` or `no github section`, as if the repo had no remote.

### Changes during a session

`stillsuit add github`, `remove github` and `list github` change and show the rules of a running session, see [control.md](control.md#github).

- The proxy checks each request against the rules as they are when the request arrives. This holds for every request on an open connection too.
- A request that was allowed runs to its end. A change never closes a connection.
- The first rule added to a session without a `github` section starts the list. Denials then say `no github rule matches`.
- An added rule counts like a rule from the config. It wins over the default grant for its repos, also when it grants less.
- A remove never removes the default grant. Removing the last rule leaves the default grant in place.
- Rule numbers in deny messages and in `cfg=<n>` log lines refer to the list at the time of the request. The log shows the whole list after each change.
- The node lookup cache stays. It holds repo names, not decisions.
- Nothing is written back to the config file.
- A remove does not take back what already happened: clones, fetches, pushes and anything the agent read. This is an accepted risk, see [control.md](control.md#remove-github).

### How a request is tied to a repo

| Request | Repo comes from |
| --- | --- |
| git on `github.com` | `/{owner}/{repo}[.git]/...` in the path |
| REST on `api.github.com` and `uploads.github.com` | `/repos/{owner}/{repo}/...` in the path |
| REST path in the repo-less read list below | none, see below |
| any other REST path, for example `/repositories/{id}/...` or `/networks/{o}/{r}/...` | not possible, denied with rule `repo-unknown` |
| GraphQL query | none, see below |
| GraphQL mutation | the node id in the input, resolved by the proxy, see [GraphQL mutations](#graphql-mutations) |

The repo-less read list is closed. It holds `GET` and `HEAD` on paths whose first segment is one of `user`, `users`, `orgs`, `search`, `rate_limit`, `notifications`, `meta` and `licenses`, plus exactly `GET /` (`gh auth status` reads the token scopes there). Gists, emojis and octocat are not in the list. Nothing in the agent flow needs them. The first three segments of every REST path must have no `%`, and the `repos` segment is compared ignoring case. A path that is neither under `/repos/{owner}/{repo}` nor in this list is denied. So an escape like `/%72epos` or a repo-scoped path outside `/repos/` cannot slip past the repo check.

A request with no repo is allowed when it is a read and at least one rule exists or the default grant gives `read` or `write` to at least one repo. Writes with no repo are always denied. This keeps `gh auth status`, `gh search` and most `gh` commands working. Accepted risk: the agent can read every repo the host token can read, file contents included, through these account-level paths and through GraphQL queries. The rules and the default grant limit git, repo REST paths and writes. They do not limit these reads. A default grant alone opens them, so with the default levels an empty config started in a GitHub repo opens them too. See [overview.md](overview.md) and [current-repo.md](current-repo.md#accepted-risks).

A renamed or transferred repo is matched under the name in the request. The proxy does not follow redirects. GitHub answers an old name with a 301 to `/repositories/{id}/...`. That path is denied with `repo-unknown`, so the client fails. Use the new name.

## Rules

These rules apply to requests inside an intercepted `CONNECT` to `github.com:443`, `api.github.com:443` or `uploads.github.com:443`. Every other `CONNECT` target is a plain tunnel with no token, see [Interception and tunnels](#interception-and-tunnels). Inside an intercepted connection, everything not listed here is denied. The decision uses the host, the method, the path, the query and, for GraphQL and git push, the body.

Every allow below also needs a matching [access rule](#access-rules), or the [default grant](#default-grant), with the permission shown. Rows marked write need the `write` permission, all others need `read`.

| Host | Request | Permission | Rule name |
| --- | --- | --- | --- |
| `github.com` | `GET /{owner}/{repo}[.git]/info/refs?service=git-upload-pack` | read | `git-upload-pack-refs` |
| `github.com` | `POST /{owner}/{repo}[.git]/git-upload-pack` with no query | read | `git-upload-pack` |
| `github.com` | `info/refs` with `service=git-receive-pack`, or `POST git-receive-pack` | write, see [Git push](#git-push) | `git-receive-pack` |
| `github.com` | any other path or method | deny | `git`, `git-info-refs`, `git-upload-pack` |
| `api.github.com` | `GET` or `HEAD` on `/repos/{owner}/{repo}/...` or on a path in the repo-less read list | read | `rest-read` |
| `api.github.com` | writes in the [Write rules](#write-rules) table | write | `rest-write-releases` |
| `api.github.com` | any other write, for example pull request, issue or comment routes | deny | `rest-write` |
| `api.github.com` | the requests in [Never allowed](#never-allowed) | deny | `never` |
| `api.github.com` | `POST /graphql` where every operation is a `query` | read | `graphql-query` |
| `api.github.com` | `POST /graphql` with an allowed mutation | write, see [GraphQL mutations](#graphql-mutations) | `graphql-mutation` |
| `api.github.com` | `POST /graphql` with any other mutation, a `subscription`, or a document that does not parse | deny, `no rule allows` form | `graphql` |
| `api.github.com` | `GET /graphql`, or any path variant of it | deny | `graphql` |
| `api.github.com` | any path whose first segment is `api` (any case, also decoded) | deny | `rest` |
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
- A document where every operation is a `query` is a read. A document with several queries is allowed.
- A document with a `mutation` is checked as described in [GraphQL mutations](#graphql-mutations). A `subscription` is denied.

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
- Pull request, issue and comment endpoints and `POST .../git/refs` are not in v1. They are denied with the normal no-rule message. GraphQL mutations and push cover the day-to-day flow. See [../roadmap.md](../roadmap.md).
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
- the root field takes exactly one argument, `input: $input`, and `variables.input` is an object with a string in the id field named below. Inline input literals are denied. `variables` may hold the key `input` only. The declared type of `$input` is not checked, the GitHub server validates it.
- the repo behind that id matches a rule with `write`, or has no matching rule and a default grant of `write`

The checks above run first. When no rule at all grants `write`, and the default grant gives `write` to no repo, the mutation is denied before any lookup.

The proxy finds the repo itself. It sends a fixed GraphQL query for that node id with the host token. The query asks for the repo name with owner. The answer is cached for the session, keyed by id and type, for Repository and PullRequest ids only. A repo rename can make a cached name stale. This is an accepted risk, see [overview.md](overview.md). Issue and IssueComment ids can move to another repo by transfer, so they are looked up on every request. If the lookup fails, or the node is not of the expected type, the mutation is denied.

The lookup goes upstream like a forwarded request, through the same transport and with the same timeouts. Each lookup writes a `lookup` line to the session log with the node type, the id and the repo, or the reason it failed.

| Mutation | Id field in `input` | Node type | Used by |
| --- | --- | --- | --- |
| `createPullRequest` | `repositoryId` | Repository | `gh pr create` (title, body, base, head, draft) |
| `updatePullRequest` | `pullRequestId` | PullRequest | `gh pr edit` with title, body, base or milestone |
| `closePullRequest` | `pullRequestId` | PullRequest | `gh pr close` |
| `reopenPullRequest` | `pullRequestId` | PullRequest | `gh pr reopen` |
| `convertPullRequestToDraft` | `pullRequestId` | PullRequest | `gh pr ready --undo` |
| `markPullRequestReadyForReview` | `pullRequestId` | PullRequest | `gh pr ready` |
| `createIssue` | `repositoryId` | Repository | `gh issue create` with title and body |
| `updateIssue` | `id` | Issue | `gh issue edit` with title or body |
| `closeIssue` | `issueId` | Issue | `gh issue close` |
| `reopenIssue` | `issueId` | Issue | `gh issue reopen` |
| `addComment` | `subjectId` | Issue or PullRequest | `gh pr comment`, `gh issue comment` |
| `updateIssueComment` | `id` | IssueComment | `gh pr comment --edit-last` |

The list is the minimum for creating and editing PRs, issues and comments. The "Used by" column is from knowledge of the `gh` docs and was not checked against `gh` source. Verify it with the real `gh` when the tests are written. Flags that add labels, reviewers, assignees or projects (`--label`, `--reviewer`, `--assignee`, `--project`, `--add-label`, `--remove-label`, `--add-reviewer`) use mutations that are not listed. Those calls fail, and for `gh pr create` the PR may already exist when the second call is denied. Everything else stays denied, for example merge, auto merge, reviews, the label, assignee and project mutations, and every `delete*` mutation.

## Deny messages

A denied request gets status 403, `text/plain`, and a body that says which rule or missing permission caused the denial. The upstream is not contacted. The one exception is the node lookup for a GraphQL mutation, see [GraphQL mutations](#graphql-mutations). It is the only upstream call made before a deny. The formats:

```
stillsuit: denied by GitHub proxy: POST /repos/o/r/releases needs permission write, rule 2 (o/*) grants read
stillsuit: denied by GitHub proxy: POST /repos/up/r/releases needs permission write, the default for remote upstream grants read
stillsuit: denied by GitHub proxy: GET /repos/o/r/releases, no github rule matches o/r
stillsuit: denied by GitHub proxy: GET /repos/o/r/releases, no github section in the config
stillsuit: denied by GitHub proxy: DELETE /repos/o/r/issues/1 is never allowed
stillsuit: denied by GitHub proxy: no rule allows PUT /repos/o/r/pulls/1/merge
stillsuit: denied by GitHub proxy: POST /graphql createIssue needs permission write, no rule grants write
stillsuit: denied by GitHub proxy: POST /o/r.git/git-receive-pack is never allowed: deletes refs/heads/x
```

- Rules are counted from 1 in the order of the session list. It starts as the config list and changes with `stillsuit add github` and `remove github`. The text shows the number and the `match` value.
- The last form is for a request that no table lists, such as a pull request write. Its rule name is `rest-write` for REST writes. It names no config rule.
- The other forms are for requests that a table lists and that are tied to a repo. `no github rule matches` and `no github section` come first. `needs permission` comes when a rule or the default grant matched with too little. `no github rule matches` and `no github section` mean that neither a rule nor the default grant covers the repo.
- A request with no repo, such as `GET /user`, leaves the repo out: `GET /user, no github section in the config` or `GET /user, no github rule matches`.
- All denial bodies start with `stillsuit: denied by GitHub proxy`.
- Decision order, for table tests:
  1. request checks (host, path, headers)
  2. `never` (`is never allowed`)
  3. the table lookup (`no rule allows`)
  4. for a GraphQL mutation, the node lookup. When no rule at all grants `write` and no default grant gives `write`, the mutation is denied here before any lookup, with `no rule grants write`.
  5. the config rule, then the default grant (`no github rule matches`, `no github section`)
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
| `repo-unknown` | the request names a repo by id, a REST repo name breaks the name rules, or a mutation id cannot be resolved. The text says `could not tie the request to a repo` |
| `upgrade` | an `Upgrade` header is present |
| `method-override` | a header like `X-HTTP-Method-Override`, `X-HTTP-Method` or `X-Method-Override` is present. A `_` in the name counts as `-` |
| `sni` | the client sends a TLS server name that differs from the `CONNECT` host. The connection closes |
| `tunnel-target` | a tunnel to a loopback, link-local, unspecified or multicast address |
| `connect-only` | the request is not `CONNECT`. Status 405 |
| `connect-target` | the `CONNECT` target is not `host:port`. Status 400 |

## Token injection invariants

- The token goes only to `github.com`, `api.github.com` and `uploads.github.com`.
- The upstream is always the `CONNECT` target. The inner `Host` header must match it. Absolute request URLs are refused.
- TLS to the upstream is verified. The token is sent only over such a connection. Compression is off.
- Plain HTTP requests are refused.
- The proxy never follows redirects.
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

Any other `CONNECT` target, including `github.com` on another port, is a plain TCP tunnel with no TLS termination and no token. Examples are release downloads and package registries. Tunnels refuse loopback, link-local (including `169.254.169.254`), unspecified and multicast addresses. The check runs on the dialed IP after DNS, so names that resolve to loopback are refused too. A tunnel through an upstream proxy skips this check, because the upstream proxy resolves the name, see the accepted risks in [overview.md](overview.md).

Out of scope, so failures are expected:

- git LFS
- `raw.githubusercontent.com` for private repos
- GitHub Enterprise hosts

Each git command shows one `auth-fail` log line. curl sends the first `CONNECT` without credentials, gets 407 and retries. This is normal.

## Upstream proxy

When the host is behind an upstream proxy, the GitHub proxy sends its outbound traffic through it.

- GitHub traffic and tunnels use `HTTPS_PROXY` and `NO_PROXY`, like curl. `HTTP_PROXY` alone is not used for them.
- Proxy schemes other than `http` and `https` make the start fail, and so does an unparsable setting. The error text is fixed and never holds the proxy URL.
- Tunnels through the upstream proxy send their own `CONNECT` with Basic auth taken from the proxy URL.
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

One line per request goes to the session log, see [session.md](session.md). It holds the decision, the method, the host, the path and the matched rule. The path has no query. For a request tied to a repo it also holds `cfg=<n>`, the number of the matching config rule, `cfg=default` for the default grant, or `cfg=none`. A default of `no` logs `cfg=none`. A deny for a missing permission holds `need=<permission>`. The token is never logged.

```
ghproxy: allow GET api.github.com /user rule=rest-read
ghproxy: allow POST api.github.com /repos/o/r/releases rule=rest-write-releases cfg=2
ghproxy: deny POST api.github.com /repos/o/r/releases rule=rest-write-releases need=write cfg=1
ghproxy: tunnel example.com:443
```

Other line kinds: `lookup`, `auth-fail`, `upstream-error`, `tunnel-error` and `tls-error`.

What is logged at which level is a design note for later, see [../architecture.md](../architecture.md).

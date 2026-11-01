# GitLab

stillsuit gives the agent git over HTTPS to one self-hosted GitLab host. Clone, fetch and push work per project, as the config allows.

GitLab enforces the rules itself. At session start stillsuit mints a fine-grained personal access token for exactly the projects in the config. The token goes into the container, like the AWS credentials. git uses it for the GitLab host only. stillsuit revokes it when the session ends.

The model is a short-lived, scoped credential in the container plus the filesystem limits. It is not about hiding the token from the agent. There is no GitLab proxy. This differs from GitHub, where the proxy holds the token and enforces the rules, see [github-proxy.md](github-proxy.md).

Scope:

- git over HTTPS: clone, fetch and push
- one GitLab host per config, HTTPS on port 443
- GitLab with fine-grained personal access tokens, GitLab 19.2 or later, any tier

Not in scope: the GitLab REST API, `glab` in the container, merge requests, git LFS and plain HTTP GitLab. See [../roadmap.md](../roadmap.md).

## Config

The `gitlab` object of the config file holds the host and an ordered list of rules, see [cli.md](cli.md#the-gitlab-section).

```json
"gitlab": {
  "host": "gitlab.example.com",
  "rules": [
    { "match": "team/secret", "permissions": "read" },
    { "match": "team/**", "permissions": "write" },
    { "match": "**", "permissions": "read" }
  ]
}
```

- No `gitlab` section means GitLab support is off. stillsuit does not call `glab`, mints nothing and sets no GitLab config in the container.
- With a section, `host` is required and `glab` must have a token for it, see [Host token](#host-token).
- `host` is lowercased when the config is loaded. stillsuit uses the lowercase form everywhere, also in the git config keys.
- An empty `rules` list is valid. No project matches, so nothing is minted.

### Rules

- `match` is the full project path, `namespace/project` or deeper with subgroups, for example `team/sub/app`.
- A `*` stands for any run of characters, also none, inside one segment. It never crosses a `/`.
- A `**` segment stands for any number of whole segments, also none. `team/**` matches `team/app` and `team/sub/app`. `**` alone matches every project.
- `**` must be a whole segment. `a**` or `**b` is a config error.
- Matching ignores case. GitLab paths are case-insensitive.
- The first rule that matches a project wins. Later rules are not looked at, even if they grant more.
- A project that matches no rule gets no access.

Permission sets:

| Name | Allows | Token permissions |
| --- | --- | --- |
| `read` | clone and fetch | `download_code` |
| `write` | everything in `read`, plus push | `download_code`, `push_code` |

The names are the fine-grained permission names that GitLab lists through GraphQL (`accessTokenPermissions`). The docs show only titles like "Code: Download". A permission set maps to a fixed list of names in stillsuit. Later waves add names to the lists or add sets, without a change of the config shape, see [../roadmap.md](../roadmap.md).

GitLab answers an unknown permission name with 500, not with a 4xx. The names are fixed in stillsuit and covered by tests, never taken from the config.

## Host token

The developer's own GitLab token is the host token. It comes from `glab` only, like the GitHub token comes from `gh`. There is no env var and no file fallback.

- stillsuit calls `glab` once at start, in the preflight, see [cli.md](cli.md#preflight), and at most once more at exit, see below. It runs `glab config get token --host <host>` and reads the token from stdout. The command reads the system keyring when `glab` keeps the token there (`use_keyring: true` for the host), and the `glab` config file otherwise.
- `glab` also reads the token from `GITLAB_TOKEN`, `GITLAB_ACCESS_TOKEN` and `OAUTH_TOKEN`. stillsuit removes these from the environment of the `glab` call, so the token comes from the `glab` login.
- The call runs in the home dir, not in the project dir. `glab` falls back to a repo-local config in `.git/glab-cli/`, which the agent can write.
- The call has a timeout of 10 seconds. A keyring that asks for an unlock prompt can take longer. The timeout then fails the preflight.
- An empty answer means `glab` has no token for the host.
- A token with a space or a character outside printable ASCII is refused.
- The token needs the `api` scope. Minting needs it, `read_api` gets 403.
- Kept in host memory for the whole session, for the cleanup, the mint and the revoke at exit. Never written, never logged, never passed into the container. Only the session token enters the container.

`glab` logins through OAuth store an access token that expires after about 2 hours. `glab config get` does not refresh it, but other `glab` commands do.

- At start, if GitLab rejects the host token with 401, the error says to run `glab auth status --hostname <host>`, which refreshes it, and to try again.
- At exit, the session may have outlived the token read at start. If the revoke gets 401, stillsuit reads the token from `glab` again, with the same rules and timeout as in the preflight, and retries the revoke once. If that fails too, the record stays for the next start, see [Revoke at exit](#revoke-at-exit).

## Host API calls

stillsuit calls the GitLab REST API on the host with the host token, to list projects, mint, look up and revoke tokens. The rules for every call:

- The base URL is `https://<host>/api/v4`. Every call goes to that scheme, host and port 443.
- The token goes in `Authorization: Bearer <token>`. No other header or query carries it.
- The project list is capped at 100 pages (10,000 projects) and 2 minutes. After 100 full pages stillsuit fetches one more page. If it holds a project, or the 2 minutes pass first, the list fails with an error.
- No redirects are followed. A 3xx answer is an error.
- Page URLs are built by stillsuit, never taken from the `Link`, `x-next-page` or any other header.
- Each call has a timeout of 30 seconds, from the dial to the end of the body. A body larger than 10 MiB is an error.
- TLS is verified against the host system roots plus the certificates in `proxy_ca_file`. The file adds to the system roots, it does not replace them.
- Calls honor `HTTPS_PROXY` and `NO_PROXY` of the host, the same way as the GitHub proxy, see [github-proxy.md](github-proxy.md#upstream-proxy). `HTTP_PROXY` alone is not used.
- Errors show the method, the path without query, the status and the GitLab `message` or `error` field, cut at 200 bytes. Never a token.

## Session token

The session id is the random part of the session dir name, see [session.md](session.md#session-dir).

### Mint

At start, after the [cleanup](#cleanup):

1. List the projects the developer is a member of. Membership through a group counts. stillsuit builds each page URL itself: `GET /api/v4/projects?membership=true&simple=true&order_by=id&sort=asc&per_page=100&id_after=<n>`. The first page has no `id_after`. Each next page uses the highest id of the page before. The list ends with a page of fewer than 100 projects. A page with an id not above `id_after` is an error.
2. Match each project's `path_with_namespace` against the rules. The first match gives `read` or `write`. A project with no match is left out.
3. Write the pending [token record](#token-record).
4. Mint the token with `POST /api/v4/user/personal_access_tokens`, `Content-Type: application/json`.

The request body, verbatim apart from the values in angle brackets:

```json
{
  "name": "stillsuit-<session id>",
  "description": "stillsuit session token. Revoked when the session ends.",
  "expires_at": "<today in UTC plus 2 days, YYYY-MM-DD>",
  "granular_scopes": [
    {
      "access": "selected_memberships",
      "project_ids": [<read project ids>],
      "permissions": ["download_code"]
    },
    {
      "access": "selected_memberships",
      "project_ids": [<write project ids>],
      "permissions": ["download_code", "push_code"]
    }
  ]
}
```

- Project ids are sorted ascending.
- An entry with no projects is left out. If no project matched at all, nothing is minted and no record is written, see [Failures](#failures).
- The permissions come from the [permission sets](#rules).
- The GitLab docs give no limit on the number of project ids per entry or per token. This is not verified. A mint that GitLab refuses fails the start with GitLab's status and message.

The rules become project ids once, at start. A project created or renamed during the session is not covered until the next start. A project that the developer can see but is not a member of, for example an `internal` project, is not covered.

Token facts:

- The `stillsuit-` prefix shows the developer which tokens stillsuit made.
- GitLab ends a token at midnight UTC at the start of its expiry date. So the token lives at least 24 hours and at most 48 hours, even when no revoke happens. A session longer than that loses GitLab access. Quit and run `stillsuit --resume` for a new token.
- The token has no permission on personal access tokens. The agent holds it, but cannot list, mint or revoke tokens with it. stillsuit uses the host token for that.
- `--resume` is a new session and mints a new token.

Ctrl-C or a signal during the mint aborts the request and the start, see [session.md](session.md#signals). GitLab may still have created the token. The stop step then handles the pending record like the cleanup does, by its exact name.

### Token record

stillsuit stores the token id, never the token.

- Path: `~/.local/state/stillsuit/gitlab-tokens/<session id>.json`, mode 0600, in a dir with mode 0700.
- Fields: `session`, `host`, `name`, `expires_at`, and `id` once known.
- Before the mint request, stillsuit writes a pending record with no `id`. After the mint it writes the record again with the `id`.
- Every write goes to a temp file in the same dir, then a rename. A reader never sees half a record.
- The record lives outside the session dir, so a failed revoke can keep it after the session dir is gone.

### Revoke

A revoke uses the host token.

- A record with an `id`: `DELETE /api/v4/personal_access_tokens/<id>`. A non-admin can revoke their own tokens by id this way.
- A pending record with no `id`: `GET /api/v4/personal_access_tokens?search=<name>&state=active`, one page of 100. Every token whose name equals the record's name exactly is revoked by id. stillsuit never revokes by a name pattern or prefix.
- A pending record with no matching token is kept until it expires. An aborted mint may still create the token after the lookup.

Answers:

- A 204 counts as revoked. GitLab also answers 204 for a token that is already revoked or expired.
- A 404 counts as revoked too. The token no longer exists.
- Any other answer is a failure.

Otherwise the record is deleted when every revoke of it succeeded. A record that is already gone, for example deleted by a parallel start, counts as done.

### Revoke at exit

The stop step revokes the session token, see [session.md](session.md#stop).

- On success the record is deleted.
- A 401 gets one new read of the host token from `glab` and one retry, see [Host token](#host-token).
- A signal during the revoke aborts it and keeps the record. The next start revokes.
- On failure stillsuit prints one line with the token name, the id and the error, and keeps the record. The next start tries again. The exit code does not change.
- A failed or aborted start after the pending record was written revokes the same way.

### Cleanup

At start, before the mint, stillsuit goes through the token records of other sessions. It uses the dead-session rule of the sweep, see [session.md](session.md#sweep):

- A record of a live session is skipped. That is a session whose dir exists and whose lock is held, or whose dir has no lock file and is at most 1 minute old.
- A record whose session is dead is revoked as in [Revoke](#revoke). A session is dead when its dir is gone, its lock is free, or its dir has no lock file and is older than 1 minute.
- A record whose expiry date has passed is deleted without a call, whatever the session state. Passed means today in UTC is on or after `expires_at`.
- A record for another host is skipped until it expires. stillsuit has a host token for the configured host only.
- A record that cannot be read or parsed gets one warning line and is kept.
- A temp file of a record write, `.<id>.tmp-*` in the records dir, is deleted when it is older than 1 minute. A younger one may belong to a write in progress.
- On a system without working file locks, for example some NFS homes, the sweep does nothing, and the cleanup revokes nothing either. It only deletes expired records and stale temp files.

Cleanup errors never stop the start. Each failure gets one warning line and the record stays.

A `stillsuit-` token without a record is never touched. It can belong to a live session on another machine.

Revoked and expired tokens stay in the developer's token list. GitLab cannot delete a token, only revoke it, and keeps revoked and expired tokens for audit. The GitLab UI shows only active tokens by default. stillsuit makes one token per session, so the list grows by one inactive token per session.

## In the container

The session token reaches the container as a file, the same way as the AWS credentials:

- stillsuit writes it to `<session>/gitlab/token`, mode 0600, in a dir with mode 0700, right after the mint. It is written once, in place, and holds only the token.
- The dir is mounted read-only at `/etc/stillsuit/gitlab`.
- No env var holds the token. An env var would be inherited by every child process of the agent and shows up in env dumps, as the Claude token does, see [credentials.md](credentials.md). A file in a mounted dir also leaves room for a refresh in a running session later.
- When no token was minted, there is no file and no git config for GitLab.

git config, set through `GIT_CONFIG_*` in this order, see [container.md](container.md#git). `<host>` is the configured host in lowercase.

| Key | Value |
| --- | --- |
| `credential.https://<host>.helper` | empty |
| `credential.https://<host>.helper` | `!f() { if [ "$1" = get ]; then printf 'username=oauth2\npassword=%s\n' "$(cat /etc/stillsuit/gitlab/token)"; fi; }; f` |
| `http.https://<host>/.followRedirects` | `false` |
| `url.https://<host>/.insteadOf` | `git@<host>:` |
| `url.https://<host>/.insteadOf` | `ssh://git@<host>/` |

How the token stays on the GitLab host:

- git uses a `credential.<url>` setting only for URLs with the same scheme, host and port. The helper is scoped to `https://<host>` on port 443. It never answers for another host, a subdomain, another port or plain HTTP.
- The empty helper value resets the helper list. `GIT_CONFIG_*` entries are read after the system, global and repo config, so helpers from those files neither answer for the host nor get its credential to store.
- The helper answers only `get`. It ignores `store` and `erase`.
- git follows no redirects for the host, so a redirect cannot carry the token elsewhere. A renamed project answers with a redirect, so use the new path.

Other rules:

- SSH remotes of the host are rewritten to HTTPS. An SSH remote with a port, such as `ssh://git@<host>:2222/`, is not rewritten. It goes out as plain ssh and needs an `ssh_hosts` entry, see [ssh.md](ssh.md).
- git reaches the host like all other traffic, directly or through the upstream proxy. stillsuit does not change `NO_PROXY` for it.
- git trusts the host through the system store of the image. A GitLab host with a private CA needs that CA in `proxy_ca_file`, see [image.md](image.md#cas).
- git LFS is not set up. `glab` is not in the image.

What GitLab answers, tested on GitLab CE:

| Case | Answer |
| --- | --- |
| clone a project with `read` or `write` | ok |
| clone a project the developer cannot reach | 404, git says "repository not found", the same as a missing project |
| clone a project the developer can reach but no rule matched | 403 with a message that names the missing permission |
| push to a project with `write` | ok |
| push to a project with `read` | 403 with a message that names the missing permission |
| the REST API with the token | 403, the token has no REST permission |
| any request after the revoke | 401 |

Basic auth works with user `oauth2` and the token. Not verified: whether the token can read a public or internal project outside its scope. A public project can be cloned without a token anyway.

## Failures

| Case | Result |
| --- | --- |
| `gitlab` section, `glab` missing | preflight error, exit 1 |
| `glab` has no token for the host | preflight error, exit 1. The message says to run `glab auth login --hostname <host>` |
| the keyring cannot be read, or `glab` times out | preflight error, exit 1, with the `glab` error |
| the host token is rejected (401) or lacks `api` (403) | start error, exit 1, with a hint, see [Host token](#host-token) |
| the project list fails | start error, exit 1 |
| a rule matches no project | one warning line per rule, with its number and `match`. The start goes on |
| no project matches any rule | one warning line. Nothing is minted and no GitLab git config is set |
| the pending record cannot be written | start error, exit 1. Nothing is minted |
| the token record or `gitlab/token` cannot be written after the mint | start error, exit 1. The token is revoked as at exit |
| the mint fails or times out | start error, exit 1, with the GitLab status and message. The pending record is handled as at exit |
| Ctrl-C during the mint | the start aborts with exit 130. The pending record is handled as at exit |
| revoke at exit fails | one warning line, the record stays, see [Revoke at exit](#revoke-at-exit) |
| cleanup at start fails | one warning line per record, the start goes on |

Errors and log lines never hold a token. They may hold the token name, the token id and the GitLab message. The log writer scrubs the session token and every host token read from `glab`, also the one read again at exit, from every line, as it does for the GitHub token.

## Logging

The session log gets:

- one `gitlab: token minted id=<id> name=<name> expires=<date> read=<n> write=<n>` line, with the number of projects per set
- one `gitlab: rule <n> (<match>) matches no project` line per such rule
- the project paths per set, one line each
- one line per revoke and per cleanup record, with the name, the id and the result

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| The agent can read the session token and copy it out of the container. It stays valid until it is revoked at exit, at the next start after a crash, or at its expiry date, at most 48 hours. | stillsuit passes short-lived, scoped credentials, like AWS. The token reaches only the projects in the rules, git only. GitLab enforces the scope. |
| No push check. A push can force a branch, delete a branch or move a tag, as far as GitLab allows it. | Protected branches and tags on the server are the only guard. Give `write` only to projects where that is acceptable. |
| The host token has full `api` scope and lives on the host. | Minting needs it. It is the same trust level as the GitHub token, and it never enters the container. |
| A push to a `read` project, or a clone of a project the developer can reach but no rule matched, returns 403 and names the missing permission. This shows that the project exists. A project the developer cannot reach returns 404 and shows nothing. | GitLab decides the answer. The developer can see these projects anyway. |
| Projects created during the session are not covered until the next start. | Rules become project ids at start. |
| One inactive `stillsuit-<session id>` token per session stays in the developer's token list. | GitLab cannot delete tokens, only revoke them. The UI hides inactive tokens by default. |
| `http.<url>.*` settings in git use the most specific URL, unlike credential helpers. A repo config such as `http.https://<host>/group/.followRedirects=true` overrides the host entry. | Only the agent can write repo config, and it can read the token anyway. |

## Rejected ideas

| Idea | Why not |
| --- | --- |
| Classic personal access tokens | Scopes are per feature, never per project. `write_repository` writes to every repo the developer can push to. |
| Project and group access tokens | Each one creates a bot user, not the developer. They must be set up on each project or need the projects in one group. |
| A dedicated agent user with impersonation tokens | Not the developer, and needs an admin. |
| A proxy that injects the token, so it never enters the container | stillsuit passes short-lived, scoped credentials to the agent and limits the filesystem. It does not hide tokens from the agent. GitLab enforces the scope, so a proxy adds a MITM and code for no real gain. |
| A request-parsing proxy for GitLab like the GitHub one | Fine-grained tokens let GitLab enforce the rules. Parsing would need any-depth paths and numeric project ids. |
| The host token from an env var or a file | `glab` is the single source, like `gh` for GitHub. |
| Plain HTTP GitLab | The token would cross the network in clear text. |
| Minting through the admin endpoint `POST /users/:id/personal_access_tokens` | It needs an admin and rejects a body with only `granular_scopes`. |
| Revoking leftover tokens by name prefix | It would revoke live sessions on other machines. |

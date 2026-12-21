# GitLab

stillsuit gives the agent git over HTTPS and `glab` for one self-hosted GitLab host. Per project, as the config allows:

- git clone, fetch and push
- `glab` reads of projects, merge requests, pipelines and jobs
- `glab` creates, edits and comments on merge requests

GitLab enforces the rules itself. At session start stillsuit mints a fine-grained personal access token for exactly the projects that the rules in the config match. The current repo is no exception: a rule names it with a placeholder, see [current-repo.md](current-repo.md). The token goes into the container, like the AWS credentials. git and `glab` use it for the GitLab host only. stillsuit revokes it when the session ends. A change of the rules in a running session swaps the token for a new one, see [Changes during a session](#changes-during-a-session).

The model is a short-lived, scoped credential in the container plus the filesystem limits. It is not about hiding the token from the agent. There is no GitLab proxy. This differs from GitHub, where the proxy holds the token and enforces the rules, see [github-proxy.md](github-proxy.md).

Scope:

- git over HTTPS: clone, fetch and push
- the GitLab REST and GraphQL API through `glab` in the container: reads, plus merge request creation, edits and comments
- one GitLab host per config, HTTPS on port 443, optionally under a context root
- GitLab with fine-grained personal access tokens, GitLab 19.2 or later, any tier

Not in scope: issues, user lookups by name, git LFS and plain HTTP GitLab. See [Rejected ideas](#rejected-ideas) and [../roadmap.md](../roadmap.md).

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

- No `gitlab` section means GitLab support is off. stillsuit does not call `glab` on the host, mints nothing and sets no GitLab config in the container. A remote on another host gets the GitLab hint at start, see [current-repo.md](current-repo.md#output).
- With a section, `host` is required and `glab` must have a token for it, see [Host token](#host-token).
- The host name in `host` is lowercased when the config is loaded. stillsuit uses the lowercase form everywhere, also in the git config keys.
- An empty or missing `rules` list is valid. It means no rules, so nothing is minted, also for the current repo.

### Context root

`host` may carry a context root, for example `"host": "gitlab.example.com/git"`. The form rules are in [cli.md](cli.md#the-gitlab-section).

In this document `<host>` is the host name, `gitlab.example.com`, and `<base>` is the GitLab URL: `https://<host>/<root>` with a context root, `https://<host>` without one. With the example:

- REST API: `https://gitlab.example.com/git/api/v4`
- clone URL: `https://gitlab.example.com/git/<group>/<project>.git`

The context root goes only into URL paths. Everything that names a host uses the host name alone:

- the TLS connection, the dial and the upstream proxy
- the host token lookup in `glab`
- `GITLAB_HOST` for `glab` in the container, the root goes in `GITLAB_SUBFOLDER`

Two places use the full form with the root:

- the `host` field of the token record
- the `glab auth login` hint

The context root keeps its case. git and `glab` compare it with case, so a remote must spell it as in the config. A remote such as `https://<host>/GIT/...` for the root `git` gets no session token.

### Rules

- `match` is the full project path, `namespace/project` or deeper with subgroups, for example `team/sub/app`.
- A `*` stands for any run of characters, also none, inside one segment. It never crosses a `/`.
- A `**` segment stands for any number of whole segments, also none. `team/**` matches `team/app` and `team/sub/app`. `**` alone matches every project.
- `**` must be a whole segment. `a**` or `**b` is a config error.
- Matching ignores case. GitLab paths are case-insensitive.
- `match` can also be a placeholder, `@origin` or `@remotes`, for the projects on the configured host behind the remotes of the current dir, see [current-repo.md](current-repo.md#placeholders). It matches the project paths of its set, without the context root, compared without case. With an empty set it matches nothing and keeps its number.
- The first rule that matches a project wins. Later rules are not looked at, even if they grant more.
- A project that matches no rule gets no access. There is no fallback after the rules, also not for the current repo.

Permission sets:

| Name | Allows | Token permissions |
| --- | --- | --- |
| `read` | clone and fetch. REST and GraphQL reads of the project, its files, branches, commits, tags, labels, members, merge requests with their comments, pipelines and jobs | `download_code`, `read_project`, `read_repository`, `read_merge_request`, `read_pipeline`, `read_job`, `read_branch`, `read_commit`, `read_repository_tag`, `read_label`, `read_member` |
| `write` | everything in `read`, plus push, and create, edit and comment on merge requests | the `read` list, plus `push_code`, `create_merge_request`, `update_merge_request` |

Each name in `read` is needed by at least one `glab` read command, except `read_repository_tag`, `read_label` and `read_member`. These three are cheap extras. The agent can learn the same facts through git or the merge requests anyway.

On top of the project permissions, every token gets `read_user` at the user boundary. `glab` calls `GET /user` for `@me` filters, `glab repo clone`, `glab repo view <name>` without a namespace and the `:user` placeholder of `glab api`. It returns the developer's own profile. Nothing else is granted at account level.

The names are the fine-grained permission names that GitLab lists through GraphQL (`accessTokenPermissions`). The docs show only titles like "Code: Download". A permission set maps to a fixed list of names in stillsuit. New names can be added to the lists without a change of the config shape.

GitLab does not check names and boundaries well on mint:

- An unknown permission name gets 500, not a 4xx.
- A name at the wrong boundary, for example `read_user` in a project entry, mints with 201 but grants nothing.

So the names and their boundaries are fixed in stillsuit and covered by tests, never taken from the config.

## Host token

The developer's own GitLab token is the host token. It comes from `glab` only, like the GitHub token comes from `gh`. There is no env var and no file fallback.

- stillsuit calls `glab` once at start, in the preflight, see [cli.md](cli.md#preflight). It calls it again only after a 401: at most once at exit and at most once per change during the session, see below. It runs `glab config get token --host <host>` and reads the token from stdout. `<host>` is the host name without the context root. `glab` keys its host entries by host name and keeps the root in the `subfolder` setting or in the path of `api_host`. The command reads the system keyring when `glab` keeps the token there (`use_keyring: true` for the host), and the `glab` config file otherwise.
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
- A change during the session does the same. If a call gets 401, stillsuit reads the token from `glab` again and retries that call once. The new host token is kept for later calls.

## Host API calls

stillsuit calls the GitLab REST API on the host with the host token, to list projects, mint, look up and revoke tokens. The rules for every call:

- The base URL is `<base>/api/v4`, see [Context root](#context-root). Every call goes to that scheme, host and port 443. API paths in this document, such as `/api/v4/projects`, sit under the context root.
- The token goes in `Authorization: Bearer <token>`. No other header or query carries it.
- The project list is capped at 100 pages (10,000 projects) and 2 minutes. After 100 full pages stillsuit fetches one more page. If it holds a project, or the 2 minutes pass first, the list fails with an error.
- No redirects are followed. A 3xx answer is an error.
- Page URLs are built by stillsuit, never taken from the `Link`, `x-next-page` or any other header.
- Each call has a timeout of 30 seconds, from the dial to the end of the body. A body larger than 10 MiB is an error.
- TLS is verified against the host system roots plus the certificates in `proxy_ca_file`. The file adds to the system roots, it does not replace them.
- Calls honor `HTTPS_PROXY` and `NO_PROXY` of the host, the same way as the GitHub proxy, see [github-proxy.md](github-proxy.md#upstream-proxy). `HTTP_PROXY` alone is not used.
- Errors show the method, the path without query, with the context root included, the status and the GitLab `message` or `error` field, cut at 200 bytes. Never a token.

## Session token

The session id is the random part of the session dir name, see [session.md](session.md#session-dir).

### Mint

At start, after the [cleanup](#cleanup):

1. List the projects the developer is a member of. Membership through a group counts. stillsuit builds each page URL itself: `GET /api/v4/projects?membership=true&simple=true&order_by=id&sort=asc&per_page=100&id_after=<n>`. The first page has no `id_after`. Each next page uses the highest id of the page before. The list ends with a page of fewer than 100 projects. A page with an id not above `id_after` is an error. The list is skipped when no rule can match. A placeholder rule with an empty set cannot match. So a start outside a GitLab repo with only placeholder rules stays quiet.
2. Match each project's `path_with_namespace` against the rules, placeholder rules included. The first match gives `read` or `write`. A project with no match is left out. Before the warnings of this step, stillsuit prints one start line per project of the current repo, with its level and the deciding rule, or why it gets no access, see [current-repo.md](current-repo.md#output).
3. Write the pending [token record](#token-record).
4. Mint the token with `POST /api/v4/user/personal_access_tokens`, `Content-Type: application/json`.

The request body, verbatim apart from the values in angle brackets:

```json
{
  "name": "<token name>",
  "description": "stillsuit session token. Revoked when the session ends.",
  "expires_at": "<today in UTC plus 2 days, YYYY-MM-DD>",
  "granular_scopes": [
    {
      "access": "selected_memberships",
      "project_ids": [<read project ids>],
      "permissions": [<read permissions>]
    },
    {
      "access": "selected_memberships",
      "project_ids": [<write project ids>],
      "permissions": [<write permissions>]
    },
    {
      "access": "user",
      "permissions": ["read_user"]
    }
  ]
}
```

- The token name is `stillsuit-<session id>` at start. A token minted during the session is named `stillsuit-<session id>-<n>`, see [Token record](#token-record).
- Project ids are sorted ascending.
- The permissions come from the [permission sets](#rules), in the order of the table.
- Each project sits in exactly one entry. GitLab refuses a token with two entries for the same project with 422. So the `write` entry holds the full `read` list plus the write names, and a project is never also in the `read` entry. The first matching rule puts each project in one set, so this holds by construction.
- A project entry with no projects is left out. If no project matched at all, nothing is minted and no record is written, see [Failures](#failures). The `read_user` entry alone is never minted.
- The GitLab docs give no limit on the number of project ids per entry or per token. This is not verified. A mint that GitLab refuses fails the start with GitLab's status and message.

The rules become project ids at start and again at each `add gitlab` during the session. A `remove gitlab` reuses the last project list, see [On remove](#on-remove). A project created or renamed during the session is not covered until the next start or the next add. A project that the developer can see but is not a member of, for example an `internal` project, is not covered. This holds for placeholder rules too.

Token facts:

- The `stillsuit-` prefix shows the developer which tokens stillsuit made.
- GitLab ends a token at midnight UTC at the start of its expiry date. So the token lives at least 24 hours and at most 48 hours, even when no revoke happens. A session longer than that loses GitLab access. Quit and run `stillsuit -- --resume` for a new token, or make a change, for example `stillsuit add gitlab` with an existing rule. Every change mints a token with a new expiry date.
- The token has no permission on personal access tokens. The agent holds it, but cannot list, mint or revoke tokens with it. stillsuit uses the host token for that.
- The token has no permission on issues, project settings, member changes or other users' profiles.
- `--resume` is a new session and mints a new token.

Ctrl-C or a signal during the mint aborts the request and the start, see [session.md](session.md#signals). GitLab may still have created the token. The stop step then handles the pending record like the cleanup does, by its exact name.

### Token record

stillsuit stores the token id, never the token.

- Path: `~/.local/state/stillsuit/gitlab-tokens/<session id>.json`, mode 0600, in a dir with mode 0700.
- Each token has its own record. The token minted at start has the path above and the name `stillsuit-<session id>`. A token minted during the session gets `<session id>-<n>.json` and the name `stillsuit-<session id>-<n>`. So every token name is unique, which a revoke by name needs, see [Revoke](#revoke).
- `n` goes up by one for every mint attempt during the session, that is every pending record written. A failed or aborted mint uses up its number too. A number is never used twice in a session. The first mint during the session gets 2, also when the start minted nothing.
- Fields: `session`, `host`, `name`, `expires_at`, and `id` once known. `session` is the session id in every record of the session.
- `host` holds the configured `host` as loaded: the lowercase host name, plus `/<root>` when there is a context root, for example `gitlab.example.com/git`. A record from before context roots holds the host name only and matches a config without a root.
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

The stop step revokes every token of the session that has a record, see [session.md](session.md#stop). Normally that is the current token only. A token whose revoke failed during the session has its record too, see [Changes during a session](#changes-during-a-session). The stop step revokes those old tokens first.

- On success the record is deleted.
- A 401 gets one new read of the host token from `glab` and one retry, see [Host token](#host-token).
- A signal during the revoke aborts it and keeps the record. The next start revokes.
- On failure stillsuit prints one line with the token name, the id and the error, and keeps the record. The next start tries again. The exit code does not change.
- A failed or aborted start after the pending record was written revokes the same way.

### Cleanup

At start, before the mint, stillsuit goes through the token records of other sessions. It uses the dead-session rule of the sweep, see [session.md](session.md#sweep):

- A record of a live session is skipped. That is a session whose dir exists and whose lock is held, or whose dir has no lock file and is at most 1 minute old. The session is the one in the `session` field, for every record of that session.
- A record whose session is dead is revoked as in [Revoke](#revoke). A session is dead when its dir is gone, its lock is free, or its dir has no lock file and is older than 1 minute.
- A record whose expiry date has passed is deleted without a call, whatever the session state. Passed means today in UTC is on or after `expires_at`.
- A record for another host is skipped until it expires. stillsuit has a host token for the configured host only. The record's `host` must equal the configured `host` as loaded, context root included. A record with another context root is skipped too, so a revoke never goes to another base URL than its mint.
- A record that cannot be read or parsed gets one warning line and is kept.
- A temp file of a record write, `.<id>.tmp-*` or `.<id>-<n>.tmp-*` in the records dir, is deleted when it is older than 1 minute. A younger one may belong to a write in progress.
- On a system without working file locks, for example some NFS homes, the sweep does nothing, and the cleanup revokes nothing either. It only deletes expired records and stale temp files.

Cleanup errors never stop the start. Each failure gets one warning line and the record stays.

A `stillsuit-` token without a record is never touched. It can belong to a live session on another machine.

Revoked and expired tokens stay in the developer's token list. GitLab cannot delete a token, only revoke it, and keeps revoked and expired tokens for audit. The GitLab UI shows only active tokens by default. stillsuit makes one token per session and one per change, so the list grows by one inactive token for each.

## Changes during a session

`stillsuit add gitlab` and `remove gitlab` change the rules of a running session, see [control.md](control.md#gitlab). A token cannot change its scope, so each change swaps the token. An add keeps the old token until the new one is in place. A remove fails closed: it takes the old token away first.

The session keeps the record of an old token whose revoke failed. Every later change retries the revoke of these records first, as in [Revoke](#revoke). The retry runs inside the time budget of the change, with a cap of 20 seconds for all records together. A retry that fails or that the cap cuts off keeps the record and gets one warning line. It does not stop the change. The stop step retries them too, see [Revoke at exit](#revoke-at-exit).

### On add

1. Change the rules of the session.
2. List the projects again, with the same rules as at start, see [Mint](#mint). Match them against the new rules and the placeholder sets of the start.
3. Write the pending record of the new token, then mint it, then write its record with the `id`.
4. Write the new token to `gitlab/token`, in place. If the write fails, write the old token back. If that fails too, delete the file, so no reader gets a cut token. The session then has no token in the container until the next change, and the command says so.
5. Revoke the old token and delete its record, as in [Revoke](#revoke).

The retry of old records and steps 2 to 5 have a time budget of 2 minutes 30 seconds, below the wait of the command, see [control.md](control.md#control-channel). The project list keeps its own cap of 2 minutes within it. The revoke of a new token after a failure gets its own 20 seconds after the budget. So a change ends within 2 minutes 50 seconds. When the budget runs out in steps 2 to 4, the change fails. When it runs out in step 5, the revoke fails.

A failure in steps 2 to 4 undoes the change. The rules stay as they were. A new token that was minted or may have been minted is revoked as at exit. The old token stays in the file. A failure in step 5 keeps the change. The record of the old token stays for the next change or the stop step. The old token stays valid at GitLab until a revoke succeeds.

### On remove

A remove only takes rules away, so it lists no projects. It uses the project list of the start or of the last kept add. A project created or renamed since then is matched as it was in that list. Reusing the list never adds a project. It also keeps a slow or failing project list out of the remove.

1. Change the rules of the session.
2. Delete `gitlab/token`. Then revoke the old token and delete its record, as in [Revoke](#revoke).
3. Match the known projects against the new rules and the placeholder sets of the start.
4. Write the pending record of the new token, then mint it, then write its record with the `id`.
5. Write the new token to `gitlab/token`.

The retry of old records and steps 2 to 5 have the same time budget of 2 minutes 30 seconds, and the revoke of a new token the same 20 seconds after it. When the budget runs out, the remove fails. A revoke cut off by the budget counts as a failed revoke. The record of the old token stays for the next change or the stop step.

A failure in any step keeps the change and leaves the session without a token:

- The rules stay as changed.
- When the file cannot be deleted in step 2, the remove still revokes the old token. Then it tries the delete again. When that fails too, it empties the file. Then the remove fails.
- When the revoke of the old token fails, nothing is minted. The record of the old token stays for the next change or the stop step. The old token stays valid at GitLab until a revoke succeeds.
- When the mint or the write fails, a new token that was minted or may have been minted is revoked as at exit. The file is deleted.
- The command exits 1. git and `glab` then have no token, as in a session that minted nothing at start. A later change can mint again.
- The error ends with "The session has no GitLab token until the next change". When the file can be neither deleted nor emptied, it ends with "The token file still holds the old token" instead.

So the agent may have no GitLab access for a moment, during a remove or after a failed one. When the revoke of the old token succeeds, it never has wider access than the rules ask for. When the revoke fails, the token file is still deleted, so git and `glab` lose the token. A copy the agent made stays usable, see [Accepted risks](#accepted-risks).

### No project left

When no project matches after a change, nothing is minted. The old token is revoked and `gitlab/token` is deleted. git and `glab` then have no token, as in a session that minted nothing at start. A later change can mint again.

### Other rules

- The placeholder sets are the ones from the start. A remote changed during the session changes nothing, see [current-repo.md](current-repo.md#placeholders).
- A rule that matches no project gets the same warning as at start. A new rule from `add gitlab` that matches no project fails the change, see [control.md](control.md#add-gitlab).
- Warnings of a change go to the stderr of the command and to the session log, never to the terminal of the session. This holds for every warning above, for example a rule that matches no project or a failed revoke of the old token. The stderr of a `glab` re-read during a change is captured too. On failure it goes into the error of the command.
- A failed change sends its warnings with the error. The command prints them before the error. A change that the stop step cuts off answers that the session is ending. Its warnings stay in the log.
- Each change runs alone, like every change through the control channel. The stop step does not wait for the HTTP calls of a running change. It cancels them. An add is then undone and a remove fails, as on a failure. A token that was minted or may have been minted keeps its record, and the stop step revokes it by that record, see [session.md](session.md#stop).
- A git or `glab` call in the container that runs during a change can still use the old token. Once the old token is revoked, such a call gets 401. A retry uses the new token.

## In the container

The session token reaches the container as a file, the same way as the AWS credentials:

- stillsuit writes it to `<session>/gitlab/token`, mode 0600, in a dir with mode 0700, right after the mint. It holds only the token. A change during the session writes the new token in place, never by atomic rename, or deletes the file when nothing is minted, see [Changes during a session](#changes-during-a-session). A reader can see a half-written file during a rewrite. The call then fails, and a retry works. This is accepted, as for the AWS files.
- The dir is mounted read-only at `/etc/stillsuit/gitlab` in every session with a `gitlab` section, also when nothing was minted at start. The dir is then empty.
- No env var holds the token. An env var would be inherited by every child process of the agent and shows up in env dumps, as the Claude token does, see [credentials.md](credentials.md). A file in a mounted dir also lets a running session swap the token.
- With a `gitlab` section, the session always sets `STILLSUIT_GITLAB_HOST`, `STILLSUIT_GITLAB_ROOT` with a context root, and the git config below, also when nothing was minted. The env of a running container cannot change, so a later change could not set them, see [control.md](control.md#gitlab-setup-at-start). Without a `gitlab` section none of them is set.

git config, set through `GIT_CONFIG_*` in this order, see [container.md](container.md#git). `<host>` is the host name in lowercase. `<base>` is `https://<host>/<root>` with a context root and `https://<host>` without one, see [Context root](#context-root).

| Key | Value |
| --- | --- |
| `credential.<base>.helper` | empty |
| `credential.<base>.helper` | `!f() { if [ "$1" = get ] && [ -s /etc/stillsuit/gitlab/token ]; then printf 'username=oauth2\npassword=%s\n' "$(cat /etc/stillsuit/gitlab/token)"; fi; }; f` |
| `http.<base>/.followRedirects` | `false` |
| `url.<base>/.insteadOf` | `git@<host>:` |
| `url.<base>/.insteadOf` | `ssh://git@<host>/` |

With the root `git`, the remote `git@<host>:team/app.git` becomes `https://<host>/git/team/app.git`.

How the token stays on the GitLab host:

- git uses a `credential.<url>` setting only for URLs with the same scheme, host and port. The helper is scoped to `<base>` on port 443. It never answers for another host, a subdomain, another port or plain HTTP.
- With a context root, the helper and `followRedirects` apply only under the root. git matches the path of a `credential.<url>` or `http.<url>` key by whole segments, without `credential.useHttpPath`. `https://<host>/git` covers `https://<host>/git/team/app.git`, but not `https://<host>/gitx/...` or `https://<host>/other/...`. Other paths on the host get no session token.
- The empty helper value resets the helper list. `GIT_CONFIG_*` entries are read after the system, global and repo config, so helpers from those files neither answer for the host nor get its credential to store.
- The helper answers only `get`. It ignores `store` and `erase`.
- The helper answers only when the token file exists and is not empty. Otherwise git gets no credential and, with `GIT_TERMINAL_PROMPT=0`, fails at once for a project that needs one. A public project can still be cloned.
- git follows no redirects under `<base>`. Other paths on the host get no token, so their redirects carry none. A renamed project answers with a redirect, so use the new path.

Other rules:

- SSH remotes of the host are rewritten to HTTPS. An SSH remote with a port, such as `ssh://git@<host>:2222/`, is not rewritten. It goes out as plain ssh and needs an `ssh_hosts` entry, see [ssh.md](ssh.md). A remote of the current repo with an SSH URL that is neither rewritten nor allowed gets a warning at start, see [current-repo.md](current-repo.md#ssh-remotes).
- git and glab reach the host like all other traffic, directly or through the upstream proxy. The host or the proxy needs an `egress` entry, see [egress.md](egress.md#the-list). stillsuit does not change `NO_PROXY` for it.
- git trusts the host through the system store of the image. A GitLab host with a private CA needs that CA in `proxy_ca_file`, see [image.md](image.md#cas).
- git LFS is not set up.

### glab

The image has `glab` and a wrapper at `/usr/local/lib/stillsuit/bin/glab`, ahead of the real `glab` and of a mise shim in `PATH`, see [image.md](image.md#the-glab-wrapper) and [image.md](image.md#wrappers-and-mise). The wrapper runs the real `glab` with the session token for the GitLab host.

- Without the token file, with an empty token file or without `STILLSUIT_GITLAB_HOST`, it exits 1 with a message and does not run `glab`. Without a token the message says that the session has no GitLab token and to run `stillsuit add gitlab` on the host.
- It unsets `GITLAB_TOKEN`, `GITLAB_ACCESS_TOKEN` and `OAUTH_TOKEN`.
- It reads the token from `/etc/stillsuit/gitlab/token` on each call and sets `GITLAB_TOKEN` to it. The token is in the env of `glab` and its child processes only, never in the env of the agent.
- It sets `GITLAB_HOST` to the value of `STILLSUIT_GITLAB_HOST`, the host name in lowercase, without scheme, port or context root.
- It unsets `GITLAB_URI`, `GL_HOST`, `GITLAB_API_HOST` and `GITLAB_SUBFOLDER`. With a context root it then sets `GITLAB_SUBFOLDER` to the value of `STILLSUIT_GITLAB_ROOT`. stillsuit sets `STILLSUIT_GITLAB_ROOT` only when the config has a context root. `glab` then calls `<base>/api/v4` and maps a remote `<base>/<group>/<project>.git` to the project `<group>/<project>`. `GITLAB_SUBFOLDER` is the env form of the `glab` `subfolder` setting.

It also sets, for `glab` only:

| Variable | Value | Why |
| --- | --- | --- |
| `GLAB_API_PROTOCOL` | `https` | API calls go over HTTPS. This is the `glab` default, set so an outer value cannot change it by accident. |
| `GLAB_GIT_PROTOCOL` | `https` | `glab repo clone` and remotes that `glab` adds use HTTPS and the credential helper. The `glab` default is ssh. |
| `GLAB_NO_PROMPT` | `1` | No prompts. The agent has no terminal to answer them. |
| `GLAB_CHECK_UPDATE` | `false` | The update check calls the public gitlab.com API. |
| `GLAB_SEND_TELEMETRY` | `false` | Telemetry posts usage events to the GitLab host with the session token. |

The wrapper sets defaults. It is not a security boundary. The agent can read the token file and set other `GLAB_*` vars itself, for example `GLAB_API_PROTOCOL`, or call the real `glab` directly.

The wrapper does no expiry check. When the token has expired, `glab` gets a 401 and the wrapper passes it through.

The test route is a fake `glab` on `PATH` that records its env and args. It checks:

- the token is set only for `glab`
- the outer `GITLAB_TOKEN`, `GITLAB_ACCESS_TOKEN` and `OAUTH_TOKEN` are removed
- the `GLAB_*` values
- `GITLAB_SUBFOLDER` with and without `STILLSUIT_GITLAB_ROOT`
- exit 1 when the token file or `STILLSUIT_GITLAB_HOST` is missing, or the token file is empty

The image integration test runs the wrapper with and without the token file.

Observed behavior of `glab` with the session token, seen with `glab` 1.128.0 on GitLab CE. Tests never contact real GitLab, so the manual "Real GitLab" checklist checks these facts, see [../testing.md](../testing.md):

- `glab` sends an env token only to the `GITLAB_HOST` host, or to hosts the agent names itself through `GITLAB_REPO` or the `glab` config. The agent can read the token anyway.
- In a clone, a git remote must point at the configured host, under the context root if there is one. Otherwise `glab` refuses. Outside a clone, name the project with `-R group/project`.
- `glab` trusts the host through the system store of the image, like git. A private CA goes in `proxy_ca_file`, see [image.md](image.md#cas).
- GraphQL works with the token, with the same permissions as REST. A query for a project without access returns `null`.
- Merge request comments work through discussions: `glab mr view --comments` and `glab mr note create`. The deprecated `glab mr note -m` and `.../merge_requests/<n>/notes` in the REST API get 403. They need work item permissions, see [Rejected ideas](#rejected-ideas).
- Filters by another user's name, such as `--assignee <name>` or `--reviewer <name>`, get 403. `@me` works.
- Issue commands get 403.
- `glab mr create` without `--target-branch` prints a warning on GitLab CE and uses the default branch. The target branch rules it looks up exist in EE only.
- `glab auth status` says the host is not authenticated. It looks for a login in the `glab` config, not for the env token. Other commands work.

What GitLab answers, observed on GitLab CE and checked by the same manual "Real GitLab" checklist:

| Case | Answer |
| --- | --- |
| clone a project with `read` or `write` | ok |
| clone a project the developer cannot reach | 404, git says "repository not found", the same as a missing project |
| clone a project the developer can reach but no rule matched | 403 with a message that names the missing permission |
| push to a project with `write` | ok |
| push to a project with `read` | 403 with a message that names the missing permission |
| `glab` reads on a project with `read` or `write` | ok |
| `glab mr create`, `glab mr update` and `glab mr note create` on a project with `write` | ok |
| the same on a project with `read` | 403 with a message that names the missing permission |
| any `glab` call on a project the developer can reach but no rule matched | 403 with a message that names the missing permission |
| any `glab` call on a project the developer cannot reach | 404 "Project Not Found" |
| any request after the revoke or the expiry | 401 |

Basic auth works with user `oauth2` and the token. Not verified: whether the token can read a public or internal project outside its scope. A public project can be cloned without a token anyway. Not observed on real GitLab: a context root. Its `glab` behavior comes from the `glab` source, its git matching from local git tests.

## Failures

| Case | Result |
| --- | --- |
| `gitlab` section, `glab` missing | preflight error, exit 1 |
| `glab` in the container without a session token | the wrapper exits 1. The message points to `stillsuit add gitlab` on the host |
| `glab` has no token for the host | preflight error, exit 1. The message says to run `glab auth login --hostname <host>`, with `/<root>` added when there is a context root. `glab` splits that into the host name and its `subfolder` setting |
| the keyring cannot be read, or `glab` times out | preflight error, exit 1, with the `glab` error |
| the host token is rejected (401) or lacks `api` (403) | start error, exit 1, with a hint, see [Host token](#host-token) |
| the project list fails | start error, exit 1 |
| the first project list page answers 404 or a redirect (3xx) | the project list fails. The message says to check the context root in `gitlab.host` |
| a rule matches no project | one warning line per rule, with its number and `match`. The start goes on. A placeholder rule whose set holds only projects missing from the project list gets it too. A placeholder rule with an empty set gets none, the session log already shows its set as `none` |
| a rule matches a project of the current repo that is not in the project list | its start line says `not in project list`. The start goes on |
| no project matches any rule | one warning line, only when the config has a rule that can match. A placeholder rule with an empty set cannot match. Nothing is minted. The mount, the env and the git config are set all the same, see [In the container](#in-the-container) |
| the pending record cannot be written | start error, exit 1. Nothing is minted |
| the token record or `gitlab/token` cannot be written after the mint | start error, exit 1. The token is revoked as at exit |
| the mint fails or times out | start error, exit 1, with the GitLab status and message. The pending record is handled as at exit |
| Ctrl-C during the mint | the start aborts with exit 130. The pending record is handled as at exit |
| revoke at exit fails | one warning line, the record stays, see [Revoke at exit](#revoke-at-exit) |
| an add fails to list, mint or write, or runs out of time | the add is undone, the old token stays, exit 1 for the command, see [On add](#on-add) |
| the write of the new token file fails during an add, and so does the write back of the old token | the file is deleted, the add is undone, exit 1. The session has no token in the container until the next change |
| the revoke of the old token after an add fails | one warning line, the add stays, the record stays for the next change or the stop step |
| a remove fails to delete the file, revoke the old token, mint or write, or runs out of time | the remove stays, the token file is deleted, a new token is revoked, exit 1. A failed revoke keeps the record of the old token for the next change or the stop step. The session has no token in the container until the next change, see [On remove](#on-remove) |
| cleanup at start fails | one warning line per record, the start goes on |

Errors and log lines never hold a token. They may hold the token name, the token id and the GitLab message. The log writer scrubs every session token minted in the session and every host token read from `glab`, at start, during a change and at exit, from every line, as it does for the GitHub token.

## Logging

The session log gets:

- one `gitlab: token minted id=<id> name=<name> expires=<date> read=<n> write=<n>` line, with the number of projects per set, at start and at each change
- one `gitlab: rule <n> (<match>) matches no project` line per such rule
- the start lines of the current repo projects, as on stderr without the `stillsuit: ` prefix, see [current-repo.md](current-repo.md#output)
- the project paths per set, one line each
- one line per revoke and per cleanup record, with the name, the id and the result

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| The agent can read the session token and copy it out of the container. It stays valid until it is revoked at exit, at the next start after a crash, or at its expiry date, at most 48 hours. | stillsuit passes short-lived, scoped credentials, like AWS. The token reaches only the projects in the rules and the developer's own profile. GitLab enforces the scope. |
| No push check. A push can force a branch, delete a branch or move a tag, as far as GitLab allows it. | Protected branches and tags on the server are the only guard. Give `write` only to projects where that is acceptable. |
| The host token has full `api` scope and lives on the host. | Minting needs it. It is the same trust level as the GitHub token, and it never enters the container. |
| A push to a `read` project, or a clone or `glab` call on a project the developer can reach but no rule matched, returns 403 and names the missing permission. This shows that the project exists. A project the developer cannot reach returns 404 and shows nothing. | GitLab decides the answer. The developer can see these projects anyway. |
| `write` lets the agent create, edit and comment on any merge request in the project, also those of other people. It can change title, description, labels, draft state and target branch. | The agent needs to update its own merge requests. GitLab has no permission for own merge requests only. Merging stays under the project's approval and protected branch rules. Give `write` only to projects where that is acceptable. |
| `read` also gives the member list, labels and tags of each project. | Low risk. The agent can reach the same facts through git and the merge requests. |
| `read_user` lets the agent read the developer's own profile through `GET /user`. | `glab` needs it for `@me`, `repo clone` and more. It covers the developer only, not other users. |
| Projects created during the session are not covered until the next start or the next `add gitlab`. | Rules become project ids at start and at each add. A remove reuses the last list. Reusing the list never adds a project. |
| One inactive `stillsuit-<session id>` token per session, and one more per change, stays in the developer's token list. | GitLab cannot delete tokens, only revoke them. The UI hides inactive tokens by default. |
| After a change, the old token stays valid at GitLab when its revoke fails, until a later revoke succeeds. After a remove, the token file is still deleted, so git and `glab` lose the token. A copy the agent made stays usable. A `remove gitlab` does not take back access the agent already used. | An add warns, a remove fails with exit 1 and leaves the session without a token. Every later change and the stop step retry the revoke first. The token still expires after at most 48 hours. Remove narrows what comes next, as for GitHub. |
| A failed `remove gitlab` leaves the session without a GitLab token until the next change. A successful one leaves it without a token for a moment. | A remove fails closed. The agent may lose access for a while. When the revoke of the old token succeeds, it never gets wider access than the rules ask for. |
| `http.<url>.*` settings in git use the most specific URL, unlike credential helpers. A repo config such as `http.<base>/group/.followRedirects=true` overrides the stillsuit entry. | Only the agent can write repo config, and it can read the token anyway. |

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
| Issue support: `read_work_item` and `create_work_item` | Issues, issue comments and merge request notes all sit under work item permissions. `create_work_item` is the only way to comment on an issue, and it also lets the agent open issues. Merge request comments through discussions are enough. |
| `read_user` at the instance boundary | It lists every user on the instance. It would only enable filters by another user's name, such as `--assignee <name>`. `@me` works without it. |

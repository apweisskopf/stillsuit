# TFC

TFC enforces the scope, like AWS and GitLab. The host mints a short-lived team token for each team the developer names, from the developer's personal token. Only the team tokens enter the container, as Terraform CLI config files. stillsuit deletes them on remove and at exit. There is no proxy.

The personal token reaches every workspace the developer can reach, often with admin rights. TFC has no fine-grained token. A team is the only scope it offers, so stillsuit works with existing teams.

Scope:

- TFC at `app.terraform.io` only
- existing teams that the developer is a member of, named as `<org>/<team>`
- several teams per session

stillsuit does not install `terraform`. The agent installs it, for example with mise.

## Trade-offs

| Part | Choice | Value | Cost | Cheaper option taken |
| --- | --- | --- | --- | --- |
| Credential | A team token per team, minted on the host from the personal token | The personal token never enters the container. The server enforces the team scope. | Three API calls per team at start and per add | No proxy. A team token goes into the container like AWS credentials. |
| Lifetime | Fixed 12 hours | Matches the longest AWS session. One rule to explain. | A session longer than 12 hours loses access | No refresh, no setting. Renew with `stillsuit remove tfc`, then `stillsuit add tfc`. |
| Personal token | Read at start and at each `add tfc`, kept in host memory | Deletes at exit work without a file read. An add picks up a new `terraform login`. | A token revoked on the host during the session makes the deletes fail | No 401 retry, no env var, no credentials helper |
| Who mints on add | The session, not the command | One code path for start, add, remove and exit | The env of the command plays no part, unlike `add aws` | No token passed over the socket |
| HTTP client | The GitLab client options, moved to a shared package | One place for redirects, size cap, upstream proxy and CA | A small refactor of `internal/gitlab` | No second client |
| Crash cleanup | None | A record store would delete leftovers hours earlier | A crashed session leaves tokens valid for up to 12 hours | No token record in the state dir. The 12 hour expiry is the safety net. |
| Failed delete | One line, no retry | A retry would shorten the life of a rare leftover | The token stays valid until it expires | No record kept for a later retry |
| Values per command | `add tfc` and `remove tfc` take one team | No partial failure to undo | Two teams need two commands | No undo of the first mint when the second fails |
| Default team | A fixed link to `default.tfrc.json`, which the session rewrites on every change | The AWS default rule, with no write into the container `HOME` | One more file to write per change | No `podman exec`, no link that moves |
| Mount | `/etc/stillsuit/tfc` read-only in every session | A later `add tfc` reaches the container. `~/.terraform.d` stays writable. | Team files are not under `~/.terraform.d` | Same pattern as `/etc/stillsuit/gitlab` |
| Team lookup | By name on every mint | Readable names, no ID in the CLI | One extra call per mint | No cache |

## CLI

```
stillsuit --tfc-team ORG/TEAM [--tfc-team ORG/TEAM]...
stillsuit add tfc ORG/TEAM
stillsuit remove tfc ORG/TEAM
stillsuit list tfc
```

`--tfc-team ORG/TEAM` gives the session a token for this team. Repeatable. `--tfc-team=ORG/TEAM` works too.

Config key `tfc_teams`, like `aws_profiles`: a list of `ORG/TEAM` values used when no `--tfc-team` flag is given. Flags replace the list.

The value:

- has exactly one `/`
- `ORG` and `TEAM` are not empty and use only letters, digits, `-` and `_`. Neither part can hold a `.`, so the file name `<org>.<team>.tfrc.json` is never ambiguous.
- does not start with `-`

A bad flag value is an error with exit code 2. A bad or duplicated `tfc_teams` entry is a config error with exit code 1, like `aws_profiles`. A duplicate flag counts once, compared exactly.

`tfc` is a new kind for `add`, `remove` and `list`. The full kind order, in the kind menus and `list`, is `aws`, `tfc`, `github`, `gitlab`, `ssh`, `dir`. `ps` has no TFC column.

`add tfc` and `remove tfc` need their value. Without one it is an error with exit code 2, also in a terminal. The kind menus of `add` and `remove` leave `tfc` out.

Entries in the other docs:

- [cli.md](cli.md): the synopsis, the flag row, the `tfc_teams` key and its config errors, and `~/.terraform.d` in the refused dirs.
- [cli.md](cli.md#exit-codes): exit 1 gets "TFC login or team token mint". Exit 2 needs nothing new, a bad `--tfc-team` value is a bad argument.
- [control.md](control.md): the values of `tfc`, the kind list, `--tfc-team` in the startup flags that are unknown after a command word, and the kind order above.
- [container.md](container.md#mounts): a row for `/etc/stillsuit/tfc`, read-only, in every session.
- [container.md](container.md#command): a new step 2 of the start script, `~/.terraform.d` and the link. On failure a warning.
- [image.md](image.md#the-ssh-relay): the start script creates `~/.terraform.d` and the link right after it sets the mode of `HOME`.
- [session.md](session.md#start): step 8 creates `tfc/`, then for each team reads the personal token, runs the account check, mints after the GitLab mint and writes the files.
- [session.md](session.md#stop): step 4 deletes the team tokens, next to the GitLab revoke.
- [session.md](session.md#logs): the log holds "the TFC team names, token ids, descriptions and expiry times". The list of what it never holds gets "a TFC token".

## Personal token

The personal token is the one `terraform login` writes.

- stillsuit reads `credentials."app.terraform.io".token` from `~/.terraform.d/credentials.tfrc.json` on the host. Other keys of the file are ignored.
- A missing file, a file that is not valid JSON, or no token for `app.terraform.io` is an error. The message is always the fixed `terraform login` message of [Failures](#failures). It never wraps or shows the JSON parse error.
- The token must be printable ASCII without spaces, the rule of the GitLab host token. Otherwise it is refused, and the error never shows it.
- `TF_TOKEN_app_terraform_io`, `TF_CLI_CONFIG_FILE` and credentials helpers on the host play no part.
- `~/.terraform.d` is a refused dir. It holds the personal token, so it can never be the project dir or an added dir, see [cli.md](cli.md#refused-dirs).

When it is read:

- At start, once for each team, as for `add tfc`. A session without teams never reads it, so a developer who does not use TFC needs no login.
- At each `add tfc`. The new value replaces the one in memory.

It stays in host memory for the session, like the GitLab host token, see [gitlab.md](gitlab.md#host-token). Never written, never logged, never passed into the container. `remove tfc` and the deletes at exit use the value in memory.

An add reads the file again for two reasons. A session with no team at start holds no token yet. And after a 401 the fix is `terraform login` on the host, which an add must pick up. There is no 401 retry.

## Account check

Right after each read, stillsuit calls `GET /account/details` with the personal token.

- It is the early check that the token works, before any mint. A 401 is a failure, see [Failures](#failures).
- It gives the TFC username for the token description.
- An answer with `is-service-account` true means a team or org token sits in the file. It is refused with its own error. Only a user token can mint for the developer's teams.

At start this runs in step 8 of [session.md](session.md#start), before the first mint and before the image build.

## Host API calls

All calls go to `https://app.terraform.io/api/v2` with the personal token. They reuse the HTTP client options of the GitLab host calls, see [gitlab.md](gitlab.md#host-api-calls):

- The token goes in `Authorization: Bearer <token>`. No other header or query carries it.
- No redirects are followed. A 3xx answer is an error.
- Each call has a timeout of 30 seconds, from the dial to the end of the body. A body larger than 10 MiB is an error.
- TLS is verified against the host system roots plus `proxy_ca_file`.
- Calls honor `HTTPS_PROXY` and `NO_PROXY` of the host.
- `Content-Type: application/vnd.api+json` for the mint.
- Errors show the method, the path, the status and the first TFC error `detail` or `title`, cut at 200 bytes. Never a token.

The client is unexported in `internal/gitlab`. A small refactor moves the transport, the redirect rule, the per-call timeout and the size cap into a shared package that both use. `internal/gitlab` keeps its paths, its 401 reread of `glab` and its error text.

## Mint

For each team, in this order:

1. Look up the team: `GET /organizations/<org>/teams?filter[names]=<team>`. The team is the entry whose `name` equals `<team>` exactly. No match is the error below.
2. Mint: `POST /teams/<team id>/authentication-tokens`, the plural path. It adds a token next to the existing tokens of the team.

The request body, verbatim apart from the values in angle brackets:

```json
{
  "data": {
    "type": "authentication-tokens",
    "attributes": {
      "description": "stillsuit <username> <session id>",
      "expired-at": "<now in UTC plus 12 hours, RFC 3339>"
    }
  }
}
```

- `<username>` comes from the [Account check](#account-check). `<session id>` matches `stillsuit ps`. TFC requires a description that is unique within the team. A session holds at most one token per team, so the description is unique.
- The singular path `/teams/<id>/authentication-token` replaces the team's token. stillsuit never calls it.
- The expiry shown and logged is the `expired-at` of the answer, not the one asked for. An org token policy can make it shorter.
- The session keeps the token ID of each team in memory, for the delete. Never on disk.
- Each team token goes to the log scrubber before it is written.

At start the mint runs in step 8 of [session.md](session.md#start), after the GitLab mint. A failed mint ends the start with exit code 1. The stop step deletes the tokens already minted.

## Delete

`DELETE /authentication-tokens/<token id>`.

- 204 counts as deleted. 404 counts as deleted too, the token is gone.
- Any other answer is a failure. stillsuit prints one line with the team, the token ID and the error, and says the token stays valid until its expiry time. Nothing is retried. The exit code does not change.

At exit the stop step deletes every team token of the session, after the container is gone and before the session dir is deleted, next to the GitLab revoke in [session.md](session.md#stop). The deletes share 30 seconds. A signal during the deletes aborts them. The tokens then live until they expire.

After a crash nothing deletes the tokens. They expire after at most 12 hours. The next start does not look for them. Expired tokens stay in the team token list until the developer deletes them in the UI.

## In the container

Layout:

```
~/.terraform.d/credentials.tfrc.json -> /etc/stillsuit/tfc/default.tfrc.json
/etc/stillsuit/tfc/default.tfrc.json           the one team, or {}
/etc/stillsuit/tfc/<org>.<team>.tfrc.json      one per team
```

Files in the session dir:

- `<session>/tfc/`, mode 0700, created at start in every session, also with no team
- `<org>.<team>.tfrc.json`, one per team, mode 0600, in the `credentials.tfrc.json` format: `{"credentials": {"app.terraform.io": {"token": "<team token>"}}}`
- `default.tfrc.json`, mode 0600, always there. It holds the same content as the team file when the session has exactly one team, and `{}` otherwise.
- The files are written with a JSON encoder. No code path formats a token value into text.
- After every mint and remove the session writes the team file, then `default.tfrc.json`. Always in place, never by atomic rename. A remove deletes the team file.

The `tfc/` dir is mounted read-only at `/etc/stillsuit/tfc` in every session, like `/etc/stillsuit/gitlab`. A dir mount shows new, rewritten and deleted files at once. Terraform reads its CLI config on every run, so the next run sees the change.

The start script creates `~/.terraform.d` and the link `credentials.tfrc.json -> /etc/stillsuit/tfc/default.tfrc.json` in every session, as its step 2, right after it sets the mode of `HOME`, see [container.md](container.md#command). On failure it prints a warning and goes on, like for the mode. The names are fixed, so stillsuit passes nothing to the script. The container start learns nothing else: as for `~/.aws`, the mount is always there and the files carry the state.

Default team, the AWS rule:

- Exactly one team means it is the default. Plain `terraform` uses it with no setup.
- Two or more mean no default. `default.tfrc.json` is `{}`, so plain `terraform` has no token for `app.terraform.io`.
- The rule follows every add and remove. A remove from two teams to one creates a default.
- Terraform in the session needs `egress` entries for `app.terraform.io:443` and the hosts of its providers, see [egress.md](egress.md#the-list).
- The agent picks a team with `TF_CLI_CONFIG_FILE=/etc/stillsuit/tfc/<org>.<team>.tfrc.json`. With that variable Terraform skips `~/.terraform.d`, so the default plays no part. stillsuit sets no env var for Terraform.

Why this layout:

- A mount at `~/.terraform.d/stillsuit` makes podman create `~/.terraform.d` as an implicit parent, owned by root, see [container.md](container.md#home-dir). Then `~/.terraform.d` is not writable, and the start script cannot create the link in it.
- A link that moves with the default needs a write into the container `HOME` on each change. The fixed link to `default.tfrc.json` gives the same result with a host-side write.
- A link that points nowhere makes Terraform print a CLI config error on every run. `{}` avoids that.

`~/.terraformrc` is left alone.

## Changes during a session

### add tfc

- The command sends the team to the session. The session reads the personal token file, runs the account check, looks up the team, mints, writes the files and answers with the expiry.
- The session reads the file from its own home dir. The env and terminal of the command play no part, like for `add ssh`.
- A team the session already has is an error with exit code 1. Nothing changes and no call is made. The error tells the developer to run `stillsuit remove tfc <org>/<team>` first.
- A failed read, check, lookup or mint changes nothing. The command exits 1.
- If a file write fails after the mint, the session runs the remove path: it deletes the team file, rewrites `default.tfrc.json` and deletes the token. The command exits 1.
- One team per command. A second value is an error with exit code 2.
- There is no budget for the whole add. At most three calls of 30 seconds stay below the wait of the command. The command waits at most 3 minutes, as for `add gitlab`, see [control.md](control.md#control-channel).
- If the stop step starts during an add, it cancels the calls. A token whose ID the session already has is deleted with the others. A token minted without a known ID lives until it expires.

### remove tfc

- The session takes the team out, deletes its file, rewrites `default.tfrc.json`, then deletes its token with the personal token in memory. It always tries the delete, whatever the result of the file writes.
- Without a value it is an error with exit code 2. There is no menu.
- A team the session does not have is an error with exit code 2. Nothing changes.
- A team from `--tfc-team` or `tfc_teams` can be removed too.
- One team per command.
- When a file cannot be written or deleted, or the token delete fails, the team stays out of the session. The command exits 1. The message names the team and the token ID and says the token stays valid until its expiry time.
- The command waits at most 3 minutes, as for `add tfc`.

### list tfc

One line per team: the team, the local expiry time and `default` for the default team. Never a token or a token ID.

```
tfc
  example-org/team-a  expires 21:40  default
```

## Output and logging

stderr, one line per team at start and per `add tfc`:

```
stillsuit: tfc team example-org/team-a valid until 21:40
```

The session log gets:

```
tfc: token minted team=example-org/team-a id=at-AbC123 description="stillsuit example-user 4182736451" expires=2026-12-20T21:40:00Z
tfc: token deleted team=example-org/team-a id=at-AbC123
tfc: token delete failed team=example-org/team-a id=at-AbC123 err=<error>
control: add tfc example-org/team-a expires=2026-12-20T21:40:00Z
control: remove tfc example-org/team-a
control: fail add tfc example-org/team-a reason=tfc-api
```

A failed change logs `reason=tfc-api`.

The log scrubber covers the session log file. It scrubs the personal token and every team token of the session from every line. Each value goes to the scrubber right after it is read or minted, before it is used. stderr and the answers of the control channel are not scrubbed. They hold no token because no code path formats a token value: the personal token goes only into the `Authorization` header, and a team token only into the JSON encoder of the files.

## Failures

Every error starts with `stillsuit: tfc:` and names the team where there is one. Flag errors follow the flag style, like `--ssh-host`: `stillsuit: --tfc-team "x": ...`.

| Case | Result |
| --- | --- |
| bad `--tfc-team` value, or a bad or missing `add tfc` or `remove tfc` value | exit 2 before any call |
| bad or duplicated `tfc_teams` entry | exit 1, config error |
| no `credentials.tfrc.json`, bad JSON or no token for `app.terraform.io` | exit 1: `no TFC login on this host. Run terraform login` |
| the personal token is rejected (401) | exit 1: `TFC rejected your login (401). Run terraform login` |
| the token in the file is a team or org token | exit 1: `the token for app.terraform.io in credentials.tfrc.json is not a user token. Run terraform login` |
| the org does not exist or is not visible (404 on the lookup) | exit 1: `organization example-org not found, or you cannot see it` |
| no team with that exact name | exit 1: `team example-org/team-a not found. Check the name and that you are a member` |
| the mint answers 403 or 404 | exit 1: `you may not create tokens for team example-org/team-a (403). You must be a member, and the team needs "Allow member token management"` |
| any other failed call or a failed file write | exit 1 with the method, path, status and TFC message |
| a failed delete on remove | the remove stays, exit 1, see [remove tfc](#remove-tfc) |
| `add tfc` of a team the session already has | exit 1, nothing changes: `team example-org/team-a is already in this session. Run stillsuit remove tfc example-org/team-a first` |
| a failed delete at exit | one line per token, the exit code does not change |

At start every case with exit 1 ends the start. The tokens minted before are deleted by the stop step.

## Not supported

Each fails loud with one clear error, or is simply not there.

- Other hosts than `app.terraform.io`, such as the EU region or Terraform Enterprise. There is no host setting.
- The personal token from `TF_TOKEN_*` or a credentials helper. Without the file the start says to run `terraform login`.
- A team or org token as the personal token. The account check refuses it.
- A team ID in place of a name. An ID does not fit the name rule, exit 2.
- Several teams in one `add tfc` or `remove tfc`, exit 2.
- `add tfc` or `remove tfc` without a value, exit 2.
- Creating teams, project-level scoping, roles enforced by stillsuit, a registry-only token.
- A check of how broad a team is. The developer picks the team.
- Automatic refresh and a configurable lifetime.
- Refresh by re-add. `add tfc` of a team the session has fails, exit 1. Remove then add costs one more command and saves the swap and its failure cases.
- Cleanup after a crash.

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| The agent can read and copy a team token. It stays valid until it is deleted, or until its expiry after a crash, a failed delete or an interrupted mint. At most 12 hours. | Same model as AWS. The server enforces the team scope. |
| A team token reaches everything the team can: its workspaces with the team's role, and the private registry of the org. A team with org permissions reaches much more. | The developer picks a narrow team. stillsuit does not check it. |
| A crash, a failed delete or Ctrl-C during a mint leaves a token in the team list until it expires, and an expired token stays there until deleted in the UI. Other members of the team can see it. | The description names it as a stillsuit token of this developer. 12 hours is short. A record store and a cleanup cost more than they save. |
| A personal token revoked or replaced on the host during the session makes the deletes at remove and exit fail. The tokens live until they expire. | An `add tfc` after `terraform login` refreshes the token in memory. A 401 retry adds code for a rare case. |
| Renewing a team token takes `remove tfc`, then `add tfc`. In between the agent has no token for the team. | Renewal is rare, at most once per 12 hours. An in-place swap adds code and failure cases. |
| A remove does not take back what already happened: runs that were queued, state that was read. | Remove narrows what comes next, as for every kind. |
| A remove from two teams to one creates a default. The agent then reaches that team without `TF_CLI_CONFIG_FILE`. | The AWS rule, see [overview.md](overview.md#accepted-risks). |
| `terraform login` or `logout` in the container replaces the link with a plain file. The default then stays off for the rest of the session. | Terraform writes a temp file in `~/.terraform.d` and renames it over the link. The read-only target is untouched. The agent only breaks its own default. |
| A reader can see a half-written file during a rewrite. A retry works. | Same as the AWS files. In-place writes keep the dir mount working. |

## Rejected ideas

| Idea | Why not |
| --- | --- |
| The personal token in the container | It reaches every workspace of the developer, often as admin. |
| A proxy that filters requests or injects the token | The server enforces the team scope. A proxy adds code for no real gain, as for GitLab. |
| The singular `/teams/<id>/authentication-token` endpoint | It replaces the team's token and breaks its other users. |
| Token records in the state dir for cleanup after a crash | The 12 hour expiry is the safety net. Records add a store, a sweep, new states and tests. GitLab needs them because its tokens live up to 48 hours. |
| Deleting leftover tokens by description at the next start | It would delete tokens of live sessions on another machine. |
| `TF_TOKEN_app_terraform_io` in the container env | The env of a running container cannot change, and every child process inherits it. |
| Team files in `~/.terraform.d` | Terraform loads every `*.tfrc` and `*.tfrc.json` at its top level and merges them, which breaks the default. |
| A mount at `~/.terraform.d/stillsuit` | podman creates `~/.terraform.d` owned by root, so it is not writable. |
| A link that moves on add and remove | It needs a write into the container `HOME`. The fixed link to `default.tfrc.json` does the same. |
| A team ID as argument | Names are readable and unique per org. The API needs the org anyway. |
| A second HTTP client for TFC | The GitLab client already has the rules. Moving it costs less than a copy. |

## Verified against Terraform and TFC

Terraform source, `internal/command/cliconfig` on `main`:

- Terraform reads only the top level of `~/.terraform.d`. `loadConfigDir` lists the dir and loads entries whose name matches `*.tfrc` or `*.tfrc.json`. A subdir is never entered. Confirmed. `credentials.tfrc.json` itself matches `*.tfrc.json`, so Terraform loads it as a CLI config too.
- `TF_CLI_CONFIG_FILE` takes a JSON file in the `credentials.tfrc.json` format. `loadConfigFile` parses with HCL 1 `hcl.Parse`, which switches to JSON when the first non-space character is `{`. The extension plays no part. With the variable set, Terraform skips `~/.terraform.d` entirely. So one file format serves the link and the variable. Confirmed.
- Terraform follows a link at `credentials.tfrc.json`: it reads with `ReadFile`, which follows links. Confirmed. A link that points nowhere still matches the name, and the failed read becomes a CLI config error printed on every run. Terraform then goes on. Confirmed.
- `terraform login` and `logout` read the file through the link, write a temp file in `~/.terraform.d` and rename it over `credentials.tfrc.json`. The rename replaces the link with a plain file. The read-only target is never written. Confirmed from source, not run.

TFC API docs:

- The description of a team token must be unique within the team. Confirmed. A session holds at most one token per team, so `stillsuit <username> <session id>` is unique.
- A length limit on the description. Not documented. Unconfirmed. A 422 shows the TFC message in the mint error.
- `filter[names]` on the team list restricts the result to teams with a matching name. Confirmed. Whether it matches without case is not documented, so stillsuit compares `name` exactly.
- Team names use only letters, digits, `-` and `_`. Confirmed. The same rule for org names is not documented. Unconfirmed.
- `GET /account/details` returns `username` and `is-service-account`. Confirmed. A 401 for a bad token is not documented. Unconfirmed, the usual answer of the API.


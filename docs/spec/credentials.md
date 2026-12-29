# Credentials

| Credential | In the container | Where the real value lives |
| --- | --- | --- |
| GitHub token | never | host memory, in the GitHub proxy |
| `gh` placeholder token | a dummy value | nowhere, it is not valid |
| GitLab host token | never | the `glab` login on the host, in host memory during the session |
| GitLab session token | yes, at most 48 hours | the session dir, read-only mount. Its id is kept in the state dir |
| AWS role credentials | yes, short-lived | the session dir, read-only mount |
| TFC personal token | never | the `terraform login` file on the host, and host memory during the session |
| TFC team token | yes, 12 hours | the session dir, read-only mount |
| Claude Code token | yes, 1 year | `~/.config/stillsuit/claude-token` on the host |
| SSH private keys | never | the host ssh-agent, behind the SSH agent filter |
| MCP OAuth tokens and client secret | never | `~/.local/state/stillsuit/mcp/<name>.json` on the host, and host memory during the session |

## GitHub

GitHub has no way to narrow your own token. Nothing GitHub enforces meets all the requirements in [overview.md](overview.md). The only universal option is a proxy on the host that holds the token and enforces an allowlist. See [github-proxy.md](github-proxy.md).

The host token is the same for every repo. The `github` section of the config decides which repos the proxy lets it reach, and whether with `read` or `write`. The current repo is no exception, a rule names it with a placeholder. `stillsuit add github` and `remove github` change the rules of a running session, see [control.md](control.md#github). See [github-proxy.md](github-proxy.md#access-rules), [current-repo.md](current-repo.md) and [cli.md](cli.md). The proxy only narrows what the token can do. It cannot grant more. With no rule, the token is read at start but never sent. A clone or fetch of a public repo goes out without it.

The container side:

- No GitHub token is inside. The `gh` wrapper removes token variables and sets a dummy `GH_TOKEN`, see [image.md](image.md#the-gh-wrapper).
- The proxy overwrites the `Authorization` header. It never swaps the dummy for the real token.
- The git identity comes from the host `user.name` and `user.email`, see [container.md](container.md).

## GitLab

GitLab enforces the scope, like AWS. At start stillsuit mints a fine-grained personal access token from the developer's host token, for the projects that the `gitlab` rules match only, placeholder rules for the current repo included. The token goes into the container as a file. git and `glab` use it for the GitLab host only. stillsuit revokes it at exit and revokes leftovers of crashed sessions at the next start. See [gitlab.md](gitlab.md).

- The host token comes from `glab`, also when `glab` keeps it in the keyring. No env var or file fallback. It stays on the host.
- The agent can read and copy the session token. It reaches the projects of the rules only, through git, REST and GraphQL, plus the developer's own profile. It lives at most 48 hours.
- The `glab` wrapper reads the token from the file on each call and passes it to `glab` only. It is not in the env of the agent, see [gitlab.md](gitlab.md#glab).
- A record in the state dir holds the token id, never the token.
- Without a `gitlab` section, `glab` is not called on the host and nothing is minted.
- The GitLab host needs an `egress` entry, see [egress.md](egress.md#the-list).

## AWS

AWS enforces the scope. The host picks an account and a permission set, and the agent gets role credentials for exactly that pair. No proxy and no request rules are needed.

Writer rules:

- For each profile, run `aws configure export-credentials --profile <name> --format process`. This works with existing SSO profiles.
- If the export fails because the SSO session is missing or expired, print a line, run `aws sso login --profile <name>` on the terminal and retry once. If the login does not help, the error carries the export stderr. The match uses fixed SSO phrases and ignores the profile name, so an unrelated error does not start a login.
- Refuse a profile whose export has no session token or no expiration, for example static IAM user keys. Nothing long-lived goes into the container. The error names the profile and never shows the export output.
- Refuse profile names with `[`, `]`, a line break or another control character, edge spaces or a leading `-`. A duplicate is written once.
- Refuse an export whose values have a line break, another control character or `[`, or an expiration that is not an RFC 3339 time. No value can add a line or a section to the files.
- The developer picks a narrow profile. stillsuit does not check how much access it gives.
- Each AWS endpoint the agent calls needs an `egress` entry, for example `sts.eu-central-1.amazonaws.com:443`, see [egress.md](egress.md#the-list).
- One stderr line per profile shows the local expiry time.
- The same rules apply to `stillsuit add aws` in a running session. There the command runs the export in its own terminal and passes the result to the session, see [control.md](control.md#aws).

Files:

- `<session>/aws/credentials` and `<session>/aws/config`, mode 0600 in a dir with mode 0700
- profile names match the host
- `credentials` holds the access key id, the secret key and the session token
- `config` holds only `region`. stillsuit reads it from the host config file, `AWS_CONFIG_FILE` or `~/.aws/config`. A leading `~/` in `AWS_CONFIG_FILE` is the home dir. The first valid value wins:
  1. the `region` of the profile
  2. the region its `source_profile` resolves to, by these same steps. A cycle ends the chain.
  3. the `sso_region` of its `sso-session` section, then its own `sso_region`, then its `granted_sso_region`
- The region must look like `eu-central-2` or `us-gov-west-1`: lowercase letters, digits and hyphens. A value that does not is treated as absent, so a host value never adds a key or a line to the session config.
- The host `AWS_REGION` and `AWS_DEFAULT_REGION` never give a region. The `[default]` section is never a fallback for another profile. The env holds the region of whatever profile the shell used last. With no region the profile section is empty.
- No SSO settings, no `~/.aws/sso/cache`, no config of other credential tools. The container never sees the SSO session, so it cannot get credentials for other accounts or permission sets.
- The files are written at session start and again on every `add aws` and `remove aws`, always in place (never by atomic rename).
- The dir is mounted read-only as `~/.aws` in every session. With no profile, both files are empty. This lets a later `add aws` reach the container. An empty read-only dir gives the agent nothing.
- Default profile: exactly one profile means it is the default, two or more mean no default. A host profile named `default` always acts as the default.
- The default is written as a `[default]` section with the credentials and region of that profile. A host profile named `default` is that section already and gets no second one. A duplicate counts once.
- With no default, the agent picks a profile with `--profile` or `AWS_PROFILE`, so it never acts on an account by default. stillsuit sets no `AWS_PROFILE`.
- The rule follows every add and remove. A remove from two profiles to one creates a default, so the agent reaches that account without `--profile`. This is an accepted risk, see [overview.md](overview.md#accepted-risks).
- The default is a file section and not `AWS_PROFILE`, because the env of a running container cannot change. `AWS_PROFILE` would keep pointing at the start profile after an add or a remove.

Known quirks:

- There is no automatic refresh. To get fresh credentials, run `stillsuit add aws <name>` again for the profile, see [control.md](control.md#aws).
- Long-running SDK processes keep credentials in memory until restart. The AWS CLI reads the file on every call.
- The agent can read and copy the credentials. They expire with the permission set session duration, 1 to 12 hours, and cannot be revoked early. `remove aws` takes the profile out of the files, not out of a copy.
- A reader can see a half-written file during a rewrite. A retry works.
- Mount test with podman: a directory mount shows in-place writes at once. An atomic rename leaves a gap or breaks a single-file mount. Hence the directory mount and the in-place write.

## SSH

The keys stay in the host ssh-agent. The container gets a filtered agent that signs logins for the configured `user@host` pairs only. The host is known by its host key from the known_hosts files that ssh uses on the host. See [ssh.md](ssh.md).

- No key is created, copied or added.
- The agent can list the public keys and their comments. It cannot read a private key.
- Use ends with the session, or earlier with `stillsuit remove ssh`. What a login does on the remote host can last longer, see [overview.md](overview.md#accepted-risks).

## MCP servers

A remote MCP server with an OAuth login gets its tokens from a login on the host. The access token, the refresh token and the client secret stay in a token file in the state dir, mode 0600. A session keeps the access token in memory and refreshes it under a file lock. The container never sees them. See [mcp.md](mcp.md).

## Claude Code token

A regular subscription login is an OAuth token. The agent could read and leak it. So the container gets a dedicated token from `claude setup-token`, created once on the host. It is passed as `CLAUDE_CODE_OAUTH_TOKEN`.

Setup:

- The token is stored in `~/.config/stillsuit/claude-token`, mode 0600, in a dir with mode 0700. Loose modes are fixed on read with a warning.
- On the first run the file is missing. stillsuit runs `claude setup-token` on the terminal. The developer approves in the browser and pastes the token. The paste is read without echo. A bad token is not stored and never shown in an error.
- The token must start with `sk-ant-oat`, be printable ASCII and be at least 20 characters.
- The file is JSON with the token and the paste time as creation date. It is written through a temp file and renamed.

Facts about the token:

| Topic | Fact |
| --- | --- |
| Scope | inference only |
| Lifetime | 1 year, no refresh |
| Revocation | per token in the claude.ai settings, UI only. Revoking one does not log out other sessions. |
| Quota | counts against the developer's subscription |
| Leak impact | inference on the developer's quota until revoked or expired |
| Terms | a developer using their own token with the unmodified binary looks fine. Team setups that route usage through one subscription need API keys and the Commercial Terms. |

Expiry:

- With less than 30 days left, or when expired, stillsuit prints a warning with the days left. An expired token is still used.
- The warning never contains the token.

Claude Code uses the token at `api.anthropic.com`, which needs an `egress` entry, see [egress.md](egress.md#the-list).

Revoke and replace: delete `~/.config/stillsuit/claude-token`, run `stillsuit` again, then revoke the old token in the claude.ai settings.

The token is an env var, so every child process of the agent inherits it. This cannot be stripped. A proxy for `api.anthropic.com` would keep it on the host, see [../roadmap.md](../roadmap.md).

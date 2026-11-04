# Credentials

| Credential | In the container | Where the real value lives |
| --- | --- | --- |
| GitHub token | never | host memory, in the GitHub proxy |
| `gh` placeholder token | a dummy value | nowhere, it is not valid |
| GitLab host token | never | the `glab` login on the host, in host memory during the session |
| GitLab session token | yes, at most 48 hours | the session dir, read-only mount. Its id is kept in the state dir |
| AWS role credentials | yes, short-lived | the session dir, read-only mount |
| Claude Code token | yes, 1 year | `~/.config/stillsuit/claude-token` on the host |
| SSH private keys | never | the host ssh-agent, behind the SSH agent filter |

## GitHub

GitHub has no way to narrow your own token. Nothing GitHub enforces meets all the requirements in [overview.md](overview.md). The only universal option is a proxy on the host that holds the token and enforces an allowlist. See [github-proxy.md](github-proxy.md).

The host token is the same for every repo. The `github` section of the config decides which repos the proxy lets it reach, and whether with `read` or `write`, see [github-proxy.md](github-proxy.md#access-rules) and [cli.md](cli.md). The proxy only narrows what the token can do. It cannot grant more. Without a `github` section, the token is read at start but never sent.

The container side:

- No GitHub token is inside. The `gh` wrapper removes token variables and sets a dummy `GH_TOKEN`, see [image.md](image.md#the-gh-wrapper).
- The proxy overwrites the `Authorization` header. It never swaps the dummy for the real token.
- The git identity comes from the host `user.name` and `user.email`, see [container.md](container.md).

## GitLab

GitLab enforces the scope, like AWS. At start stillsuit mints a fine-grained personal access token from the developer's host token, for the projects in the `gitlab` rules only. The token goes into the container as a file. git and `glab` use it for the GitLab host only. stillsuit revokes it at exit and revokes leftovers of crashed sessions at the next start. See [gitlab.md](gitlab.md).

- The host token comes from `glab`, also when `glab` keeps it in the keyring. No env var or file fallback. It stays on the host.
- The agent can read and copy the session token. It reaches the configured projects only, through git, REST and GraphQL, plus the developer's own profile. It lives at most 48 hours.
- The `glab` wrapper reads the token from the file on each call and passes it to `glab` only. It is not in the env of the agent, see [gitlab.md](gitlab.md#glab).
- A record in the state dir holds the token id, never the token.
- Without a `gitlab` section, `glab` is not called on the host and nothing is minted.

## AWS

AWS enforces the scope. The host picks an account and a permission set, and the agent gets role credentials for exactly that pair. No proxy and no request rules are needed.

Writer rules:

- For each profile, run `aws configure export-credentials --profile <name> --format process`. This works with existing SSO profiles.
- If the export fails because the SSO session is missing or expired, print a line, run `aws sso login --profile <name>` on the terminal and retry once. If the login does not help, the error carries the export stderr. The match uses fixed SSO phrases and ignores the profile name, so an unrelated error does not start a login.
- Refuse a profile whose export has no session token or no expiration, for example static IAM user keys. Nothing long-lived goes into the container. The error names the profile and never shows the export output.
- Refuse profile names with `[`, `]`, a newline, edge spaces or a leading `-`. A duplicate is written once.
- The developer picks a narrow profile. stillsuit does not check how much access it gives.
- One stderr line per profile shows the local expiry time.

Files:

- `<session>/aws/credentials` and `<session>/aws/config`, mode 0600 in a dir with mode 0700
- profile names match the host
- `credentials` holds the access key id, the secret key and the session token
- `config` holds only `region`, read from the host profile with `aws configure get region`. A profile without a host region gets an empty section.
- No SSO settings, no `~/.aws/sso/cache`, no config of other credential tools. The container never sees the SSO session, so it cannot get credentials for other accounts or permission sets.
- The files are written once at session start, in place (never by atomic rename).
- The dir is mounted read-only as `~/.aws`.
- With exactly one profile, stillsuit sets `AWS_PROFILE` to it. A duplicate counts once.
- With several profiles, stillsuit sets no `AWS_PROFILE`. The agent picks one with `--profile` or `AWS_PROFILE`, so it never acts on an account by default.
- With no profiles chosen, nothing is written or mounted.

Known quirks:

- There is no refresh. To get fresh credentials, quit and run `stillsuit --resume`.
- Long-running SDK processes keep credentials in memory until restart. The AWS CLI reads the file on every call.
- The agent can read and copy the credentials. They expire with the permission set session duration, 1 to 12 hours, and cannot be revoked early.
- Mount test with podman: a directory mount shows in-place writes at once. An atomic rename leaves a gap or breaks a single-file mount. Hence the directory mount and the in-place write.

## SSH

The keys stay in the host ssh-agent. The container gets a filtered agent that signs logins for the configured `user@host` pairs only. The host is known by its host key from the known_hosts files that ssh uses on the host. See [ssh.md](ssh.md).

- No key is created, copied or added.
- The agent can list the public keys and their comments. It cannot read a private key.
- Use ends with the session. What a login does on the remote host can last longer, see [overview.md](overview.md#accepted-risks).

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
| `--bare` | ignores the token, so stillsuit refuses it |

Expiry:

- With less than 30 days left, or when expired, stillsuit prints a warning with the days left. An expired token is still used.
- The warning never contains the token.

Revoke and replace: delete `~/.config/stillsuit/claude-token`, run `stillsuit` again, then revoke the old token in the claude.ai settings.

The token is an env var, so every child process of the agent inherits it. This cannot be stripped. A proxy for `api.anthropic.com` would keep it on the host, see [../roadmap.md](../roadmap.md).

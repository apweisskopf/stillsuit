# stillsuit

**Run Claude Code in a sandbox, with only the access you grant.**

`stillsuit` replaces the `claude` command. It starts Claude Code in a rootless podman container, in your current project:

```
stillsuit                               # start in the current dir
stillsuit add github myorg/lib read     # grant more from another terminal
stillsuit add aws dev-readonly
```

| | What the agent gets |
| --- | --- |
| Files | the project dir and the dirs you add |
| Network | blocked, except the hosts you list |
| GitHub, GitLab | the repos you list, each `read` or `write` |
| AWS, HCP Terraform (TFC) | short-lived credentials for the profiles and teams you pick |
| SSH | logins to the hosts you list |
| MCP | the servers you configure |

stillsuit limits the access itself, it does not only hide the credentials. Your GitHub login may reach every repo you have, the agent reaches only the ones you list. The one exception: it can clone and fetch any public repo, without your login.

## What it protects and what not

- The GitHub token, SSH keys, SSO session, MCP OAuth tokens, `terraform login` token and `gh` and `glab` logins stay on the host.
- Your Claude settings, hooks and plugins in `~/.claude` cannot be changed from inside the container.
- Anything the container holds can be copied: AWS role credentials, the GitLab session token, the TFC team tokens and the Claude token. The Claude token is the only long-lived one.
- AWS and TFC access is only as narrow as the profile or team you pick.
- Network access is blocked by default. The container reaches only the hosts of the services you configure, the targets on your [egress list](#egress-filter) and the stillsuit services on the host. Anything the container can read can leave to any of these hosts.
- The project dir and every `--add-dir PATH:rw` are writable. The agent can plant code that runs on the host later, for example in `.git/config`, `.git/hooks`, `.claude/settings.json`, `.mcp.json` or a `Makefile`. Review the diff before you run git, claude or make on the host.
- An allowed SSH login can change things on the remote host for good.
- Claude Code runs in auto mode. That is a second layer, not a security control.

The full threat model is in [docs/spec/overview.md](docs/spec/overview.md#threat-model).

## Why we built it

We wanted to work with the agent live, on the same checkout, without handing it our own logins.

Short-lived credentials with narrow access are the best fit for that, but someone has to prepare them for every session. stillsuit does this from the logins you already have. GitHub has no such token that you can mint from your own login, so there a proxy on the host checks every request instead.

We tried existing sandboxes first. The ones that restrict the agent directly on the host kept breaking common dev tools such as node, Go and mise. In a container, these run as on any Linux machine. We also wanted the tool that guards our credentials to be open source.

## Install

You always need:

- podman 4.9 or later, rootless. On Linux it needs pasta. Docker is not supported, nor are SELinux hosts.
- the `claude` CLI
- gh, logged in with `gh auth login`

Only if you use the feature:

- AWS: AWS CLI v2
- GitLab: glab, logged in to your GitLab host. The token needs the `api` scope and GitLab must be 19.2 or later.
- TFC: terraform, logged in with `terraform login`. The agent installs its own `terraform`.

With [mise](https://mise.jdx.dev):

```
mise use -g github:apweisskopf/stillsuit
```

Or download the binary from the [releases page](https://github.com/apweisskopf/stillsuit/releases) and put it on your `PATH`. There are binaries for Linux on amd64 and macOS on arm64.

### Build from source

In a checkout, mise installs Go and builds the binary:

```
mise install            # installs the Go version from mise.toml
mise run build          # writes bin/stillsuit
```

Copy `bin/stillsuit` somewhere on your `PATH`.

## First run

Run `stillsuit init` once, in any dir. It writes `~/.config/stillsuit/config.json` from your answers to these questions:

- GitHub access to the current repo: `read`, `write` or none. The default is `read`.
- a self-hosted GitLab host. The default is empty, for none.
- with a GitLab host, access to the current repo there: `read`, `write` or none. The default is `read`.
- network access: configured services and listed hosts, or everything, also your local network. The default is configured services and listed hosts.

The current repo is the repo of whatever dir you start stillsuit in. init never changes an existing file, edit it by hand. With the defaults the file is:

```json
{
  "egress": [
    "github.com:443",
    "api.github.com:443",
    "release-assets.githubusercontent.com:443"
  ],
  "github": [
    { "match": "@origin", "permissions": "read" }
  ]
}
```

- `egress` lists what the container reaches, next to the hosts of the services you configure. The Claude API, GitLab, SSH and TFC hosts open on their own. The three GitHub hosts are for tools that mise downloads from GitHub. Every other host needs an entry, such as package registries and the download hosts of your mise tools, see [Egress filter](#egress-filter). Behind an upstream proxy, list the proxy, for example `localhost:3128`.
- `github` gives access to the repo in the current dir. `write` also lets it push. Other remotes, like the upstream of a fork, need a rule of their own for more than clone and fetch of a public repo, such as `@remotes read`, see [Config file](#config-file). With `write` and a direct clone, `origin` is the shared repo and the agent can push to it. Branch protection on the server guards that.

Then run `stillsuit` in a project dir. On the first run it does three things:

- It creates a CA in `~/.config/stillsuit/ca`. The private key stays on the host.
- It runs `claude setup-token`. Approve in the browser, then paste the token. It is stored in `~/.config/stillsuit/claude-token`, mode 0600.
- It builds the container image. This takes a few minutes. Later runs reuse the image.

On macOS, start `podman machine` first. The machine must share your home dir, which is the default. Keep your projects under the home dir.

## Start a session

```
stillsuit [--add-dir PATH[:ro|:rw]]... [--aws-profile NAME]... [--tfc-team ORG/TEAM]... [--ssh-host USER@HOST]... [--config PATH] [--rebuild-image] [--rebuild-all] [--rebuild-mise] [-- claude args...]
```

Examples:

```
stillsuit                              # like claude, in the current dir
stillsuit -- -p "explain this repo"    # arguments after -- go to claude
stillsuit -- --resume
stillsuit --add-dir ../shared-lib      # repeatable, mounted read-only
stillsuit --add-dir ../other:rw        # mounted read-write
stillsuit --aws-profile dev-readonly   # repeatable
stillsuit --tfc-team myorg/dev         # repeatable
stillsuit --ssh-host git@example.com   # repeatable, uses your ssh-agent
stillsuit --rebuild-image              # rebuild the image, for a newer Claude Code
stillsuit --rebuild-all                # rebuild every layer, also the Debian packages
stillsuit --rebuild-mise               # wipe and refill the mise tools of this project
```

- The words `add`, `list`, `remove`, `exec`, `ps`, `prune`, `init` and `login` as the first argument are commands, see the next section. `init` is under [First run](#first-run). `prune` is under [Logs and cleanup](#logs-and-cleanup). `login` is under [MCP servers](#mcp-servers). To send one to claude as a prompt, start with `--`, for example `stillsuit -- ps`.
- Stillsuit flags go before `--`. Everything after `--` goes to `claude` unchanged. To start with a prompt, write `stillsuit -- "fix it"`.
- Any other argument before `--`, for example `stillsuit help` or `stillsuit --version`, is refused with exit code 2.
- `--rebuild` is gone. Use `--rebuild-image`.
- The project dir and `--add-dir` refuse your home dir, `~/.ssh`, `~/.aws`, `~/.claude`, `/tmp`, system dirs and the podman storage dirs.
- Two sessions can run in the same project dir.
- SSH, GitLab and TFC hosts open on their own. AWS endpoints need an `egress` entry, see [Egress filter](#egress-filter).
- `stillsuit -h` shows the usage and the version.

`stillsuit` exits with the exit code of `claude`. With SSH hosts at start, exit code 122 means the SSH relay in the container did not start. When the session stops, stillsuit removes the container, stops the proxy and the SSH filter, revokes the GitLab token, deletes the TFC team tokens and deletes the session dir. Changes made with `add` and `remove` are gone.

## Change a running session

Open another terminal and run a command. It works on one running session.

```
stillsuit ps                           # list the running sessions
stillsuit list [KIND]                  # show what the session has
stillsuit add [KIND [VALUE...]]
stillsuit remove [KIND [VALUE...]]
stillsuit exec [--root] [-- COMMAND [ARGS...]]
```

KIND is `aws`, `tfc`, `github`, `gitlab`, `ssh`, `dir` or `egress`.

```
stillsuit add tfc myorg/dev            # mints a team token
stillsuit add github myorg/app write   # new rule, goes to the front of the list
stillsuit add github --last myorg/app read
stillsuit add gitlab team/app write
stillsuit add aws dev                  # adds a profile, or refreshes one the session has
stillsuit add ssh deploy@build.example.com
stillsuit add egress db.example.com:5432   # opens one more target
stillsuit add dir ../shared-lib        # mounted read-only, without a restart, :rw for read-write
stillsuit remove aws dev
stillsuit remove dir ../shared-lib
stillsuit exec                         # a shell in the container, in the project dir
stillsuit exec -- git status           # one command, no shell
stillsuit exec --root -- apt-get install -y jq
```

- A change lasts until the session ends. Nothing is written to the config file.
- claude is not told. Tell it yourself, for example "you can now push to myorg/app". The session keeps its ID and the text of `stillsuit list` in `/etc/stillsuit/info/list.txt`, read-only, so claude can look them up. claude puts `-s ID` in the commands it suggests, so you do not have to pick the session.
- `-s ID` picks a session, with the id from `ps`. With one session, it is used. With several, a terminal gets a menu.
- In a terminal, missing values are asked for. In a script, give all values.
- `remove` does not undo what already happened. Copied AWS credentials stay valid, pushes stay done and open ssh connections stay open.
- `add dir` and `remove dir` need rootless podman and Linux 6.8 or later, on macOS in the podman machine. On macOS the dir must be under a share of the machine, by default the home dir. After `add dir`, run `/add-dir PATH` in claude, the command prints it.
- `exec` runs as you, with the same environment as claude. That includes the tokens.
- `exec --root` runs as root, with `podman exec --privileged`, for example to install packages. A root process can leave the sandbox and bypass the egress filter. The root shell reads files the agent can write, for example `~/.bashrc` and scripts in the project dir. So the agent can run code as root through it. On a Linux host, files root creates in the project dir belong to root in the container. With `--userns=keep-id` that is a subuid, so you cannot change or delete them on the host without `podman unshare`.
- `stillsuit COMMAND -h` shows the usage of one command.

Menus, `ps` columns and exit codes are in [docs/spec/control.md](docs/spec/control.md).

## Config file

`~/.config/stillsuit/config.json`. [`stillsuit init`](#first-run) creates it. Without the file a session starts with the defaults and reaches only the Claude API and the stillsuit services. `--config PATH` reads another file instead. That file must exist.

```json
{
  "egress": [
    "registry.npmjs.org:443",
    "sts.eu-central-1.amazonaws.com:443"
  ],
  "github": [
    { "match": "@origin", "permissions": "write" },
    { "match": "myorg/*", "permissions": "write" },
    { "match": "@remotes", "permissions": "read" }
  ],
  "aws_profiles": ["dev-readonly"],
  "tfc_teams": ["myorg/dev"],
  "ssh_hosts": ["deploy@build.example.com", "deploy@db.example.com:2222"],
  "gitlab": {
    "host": "gitlab.example.com",
    "rules": [
      { "match": "team/secret", "permissions": "read" },
      { "match": "team/**", "permissions": "write" }
    ]
  },
  "mcp_servers": [
    { "name": "atlassian", "url": "https://mcp.atlassian.com/v2/mcp" }
  ],
  "proxy_ca_file": "/path/to/extra-ca.pem"
}
```

| Key | Meaning |
| --- | --- |
| `github` | Ordered rules for repos. See [GitHub](#github). |
| `gitlab` | One self-hosted host and ordered rules for projects. `rules` is optional. No key means GitLab is off. |
| `aws_profiles` | AWS profiles used when no `--aws-profile` flag is given. Flags replace this list. |
| `tfc_teams` | TFC teams as `ORG/TEAM`, used when no `--tfc-team` flag is given. Flags replace this list. |
| `ssh_hosts` | SSH logins the agent may use. Flags replace this list. |
| `mcp_servers` | Remote MCP servers, each with `name` and `url`. No key means no MCP server. See [MCP servers](#mcp-servers). |
| `proxy_ca_file` | PEM file with extra CA certificates, absolute or starting with `~/`. |
| `egress` | Targets the session may reach, as `host` or `host:port`. `["*"]` opens everything. See [Egress filter](#egress-filter). |
| `auto_egress` | `false` keeps the hosts of configured services closed unless they are on the `egress` list. The default is `true`. |

## GitHub

The rules are built for git and `gh`. Writes are allowed only the way `gh` makes them.

Each rule has `match` (`owner/repo`, `*` as wildcard, case ignored) and `permissions`. The first match wins. A repo with no matching rule is denied, reads included, except clone and fetch of public repos. That holds for the repo in the current dir too, see [Current repo](#current-repo).

- `read`: clone, fetch, REST reads and GraphQL queries.
- `write`: also push, releases, and create, edit, close, reopen and comment on PRs and issues through `gh`.

These stay denied, also with `write`: merge, any delete, changes to repo settings, Actions, webhooks and branch protection, and anything not listed as allowed. `gh pr create --reviewer` or `--assignee` fails, and the PR may still be created.

What to watch out for:

- A force push or a changed workflow file in a push passes. Branch protection on the server is the real guard.
- Public repos can be cloned and fetched without a rule, so submodules and git dependencies work. Such a request goes out without your token. `gh` and push need a rule for public repos too.
- Search works only within one repo with a rule, for example `gh search issues --repo owner/repo`.
- `gh repo list`, `gh org list` and notifications are denied.
- `gh` reads on one repo work, for example `gh release list`, `gh label list`, `gh ruleset list`, `gh discussion list` and the `--json` fields. These do not:
  - project fields and the commit email fields of `gh repo view --json`
  - `gh discussion view` of a single comment
  - `gh skill install`
  - `gh release verify` and `gh release verify-asset`
  - `gh secret list` and `gh variable list` with an `--env` name that holds a `/`
- Actions run logs and artifacts work with `read`, for example `gh run view --log` and `gh run download`. Other `gh` downloads from hosts off the [GitHub host list](docs/spec/egress.md#github-hosts) fail.
- GraphQL queries are checked against a list of the fields `gh` reads. A new `gh` version can need a field the list does not have yet. The command then fails with `denied by GitHub proxy`.
- git, tools that call git, and `gh` use the proxy. A plain `curl https://api.github.com` does not and fails with an auth error.
- Any process in the container can use the proxy. The rules are the only limit for your token.
- The usual SSH remotes for github.com are rewritten to HTTPS, so they work through the proxy.
- A renamed repo must be used under its new name.
- A denied request shows `stillsuit: denied by GitHub proxy: ...` and the reason.

Details: [docs/spec/github-proxy.md](docs/spec/github-proxy.md).

## Current repo

A rule names the repos of the current dir with a placeholder as its `match`. Without a rule it gets no more than any other repo. The config to start with is in [First run](#first-run).

- `@origin` stands for the repos behind the `origin` remote, `@remotes` for the repos behind every remote. Both work in `github` and `gitlab` rules, for example `@origin read` under `gitlab.rules`.
- Add `@remotes read` to also read the other remotes, like upstream.
- `@remotes write` also gives write to upstream. For a fork, write `@origin write` then `@remotes read`, as in [Config file](#config-file).
- A placeholder rule is an ordinary rule. The first match wins, so `*/* read` in front of `@origin write` gives the origin repo `read`.
- Every start prints one line per repo of the current dir with its level and the rule that decides, or why it gets no access.
- Without `gitlab.host` in the config, GitLab support is off and the start prints a hint for each remote host other than github.com.
- The first start in a dir pins its remotes in `~/.config/stillsuit/pins.json`. A later start fails if a remote changed. Delete the entry of the dir to accept the change.

Details: [docs/spec/current-repo.md](docs/spec/current-repo.md).

## GitLab

Set the `gitlab` section and log in with `glab auth login --hostname gitlab.example.com`. If GitLab is served under a path, add it to `host`, for example `gitlab.example.com/git`, and use that same value for `--hostname`. See [docs/spec/gitlab.md](docs/spec/gitlab.md#context-root).

- Rules match the project path. `*` matches inside one segment and `**` matches any number of segments.
- `read`: clone, fetch, and reads of projects, merge requests, pipelines and jobs.
- `write`: also push, and create, edit and comment on merge requests. Issues are not covered.
- At start, stillsuit mints a token for the matching projects. Only projects you are a member of are covered. Membership through a group counts. It revokes the token at exit.
- The agent can read and copy the token. It lives 24 to 48 hours. A longer session loses GitLab access. Quit and run `stillsuit -- --resume`.
- One inactive `stillsuit-<id>` token per session, and one per change, stays in your token list.
- Projects created during the session are not covered until the next start or the next `stillsuit add gitlab`.
- A push is not checked. Protected branches and tags are the guard.

## TFC

HCP Terraform is the current name of TFC (Terraform Cloud). stillsuit uses `tfc` in flags, config and commands.

Name teams with `--tfc-team`, `tfc_teams` or `stillsuit add tfc`, as `ORG/TEAM`. Run `terraform login` on the host first. Only `app.terraform.io` works.

- At start, stillsuit mints a token for each team you name. You must be a member of the team, and its setting "Allow member token management" must be on, the default. It deletes the tokens at exit and on `remove tfc`.
- The agent can read and copy the tokens. They live 12 hours. There is no refresh. Run `stillsuit remove tfc ORG/TEAM`, then `stillsuit add tfc ORG/TEAM`.
- With one team, it is the default. With two or more, the agent picks one with `TF_CLI_CONFIG_FILE=/etc/stillsuit/tfc/ORG.TEAM.tfrc.json`.
- The token reaches what the team reaches. Pick a narrow team.
- stillsuit does not install `terraform`. The agent installs it, for example with mise.

Details: [docs/spec/tfc.md](docs/spec/tfc.md).

## AWS

Name profiles with `--aws-profile`, `aws_profiles` or `stillsuit add aws`. Profiles with static IAM user keys are refused.

- Credentials expire after the permission set duration, 1 to 12 hours. There is no automatic refresh. Run `stillsuit add aws NAME` again for a fresh set.
- With one profile, it is the default. With two or more, the agent must pass `--profile`.
- If your SSO session has expired, stillsuit runs `aws sso login` for you.
- The agent can copy the credentials. They cannot be revoked early.

## SSH

Each entry is `user@host` or `user@host:port`. The agent can sign logins for these pairs with your ssh-agent. `SSH_AUTH_SOCK` must be set.

- Use real host names. Aliases from `~/.ssh/config` do not work.
- Each host key must be in a known_hosts file that ssh uses on the host. If not, connect once on the host. The start error says so.
- `ssh -A` and `ssh -J` work. Every hop needs its own entry.
- Commit signing with SSH keys does not work.
- The [egress filter](#egress-filter) opens the port of each host on its own, except for `localhost` and similar hosts. ssh connects directly, so behind an upstream proxy that blocks direct connections it fails.
- An entry for GitHub lets ssh reach GitHub with your own key. That skips the `github` rules.

Details: [docs/spec/ssh.md](docs/spec/ssh.md).

## MCP servers

Add each server to `mcp_servers` in the config file, then log in once per server on the host:

```
stillsuit login mcp atlassian
```

- A browser opens for the login. The consent page choices decide what the agent can do. stillsuit does not filter tools.
- If the browser runs on another machine, for example over ssh, the redirect to `localhost` fails. Paste the URL of that page into the prompt.
- The token stays on the host. A proxy adds it to requests. The agent sees the server under its `name` in claude.
- A session offers every server that has a login. Servers are fixed at start. A server without a login is skipped with a warning, so log in and start a new session.
- To log in again, run the command again. Running sessions pick up the new token.
- There is no logout command. Revoke every `stillsuit` app at the provider, also those from earlier logins. Then delete `~/.local/state/stillsuit/mcp/NAME.json`.
- Only streamable HTTP servers with an OAuth login and dynamic client registration work.
- With another config file, put `--config PATH` after `login`.

Details: [docs/spec/mcp.md](docs/spec/mcp.md).

## Egress filter

The container reaches only the hosts of the services you configure, the targets on the `egress` list in the config file and the stillsuit services on the host. Everything else is blocked, also the local network and other ports on the host loopback. This makes data leaks harder, but it is not a complete guard against them.

- These open on their own: the Claude API, the GitLab host, each SSH host with its port and, with a TFC team, the HashiCorp hosts Terraform needs. SSH hosts and TFC hosts follow `add` and `remove` in a running session.
- AWS endpoints, package registries and other Terraform provider hosts need an entry.
- `"auto_egress": false` turns the automatic entries off, the Claude API included. Then list every host yourself, at least `api.anthropic.com:443` or your upstream proxy.
- git and `gh` need no entry. They go through the GitHub proxy on the host, as MCP servers go through the MCP proxy. A tool that connects to GitHub directly, such as a mise download, needs one.
- Behind an upstream proxy, the entry of the proxy is enough if everything goes through it. For a proxy on the host loopback that is `localhost:PORT`.
- `"egress": ["*"]` opens everything and runs no filter, see [the risk](docs/spec/egress.md#accepted-risks).
- An entry is a DNS name or an IPv4 address, with an optional port. A port means TCP to that port only. Without a port every port of the host is open.
- A name matches only itself, not its subdomains. Other wildcards, CIDR ranges and IPv6 are refused.
- It works for any protocol over TCP, also ssh and database clients. An unlisted name fails at once. A direct connection to a blocked address, or to a port that is not listed, hangs until the client times out.
- The mise install step reaches the same hosts. If it fails, look into the deny log for a blocked host.

Blocked targets go to the deny log, one dir per run next to the session log: `~/.local/state/stillsuit/logs/<time>-<random>-egress/`. It is kept after the session. It holds allowed connections too, not only blocked ones.

If something is blocked:

1. Find the host in `decisions.jsonl` in the deny log dir.
2. Run `stillsuit add egress HOST:PORT` in another terminal, with the port from the log.
3. Put the entry in the config file to keep it. After a failed start, for example a blocked mise download, only this step applies, because there is no running session.

`stillsuit add egress ENTRY...`, `remove egress ENTRY...` and `list egress` change the list of a running session. The config file stays as it is. A session that started with `["*"]` has no list to change. `list egress` shows all open entries, the automatic ones with their service, and where the deny log is. To close an SSH or TFC host, remove its service. The Claude API and GitLab hosts stay open for the whole session.

Details: [docs/spec/egress.md](docs/spec/egress.md).

## Claude in the container

- The image holds Claude Code, gh, glab, git, AWS CLI, python3, build tools and mise.
- With a mise config in the project dir, stillsuit installs its tools before claude starts, without any session secret. They are kept in a mise volume per project dir, so the next start finds them in place. After an image rebuild the next start installs them again. The session can add tools, but they are lost at exit.
- That install needs a complete `mise.lock` in the project for the container platform. Run `mise lock` on the host and commit the file. Without it the start ends with exit 123. The hosts it downloads from must be on the [egress list](#egress-filter).
- The `[tools]` table of your global mise config, `~/.config/mise/config.toml`, is installed too, also in a project without a mise config. Settings, env, hooks and tasks of the global config stay out, and so does a `github:apweisskopf/stillsuit` entry. Run `mise lock -g` on the host, the install needs the global `mise.lock`. A tool that only works on the host needs the `os` option in its entry. `~/.config/mise` cannot be a project dir or an added dir.
- Claude Code never updates itself. Run `stillsuit --rebuild-image`. It also refreshes gh, glab and mise. On Linux, the first start after a rebuild is slow.
- The `model` from your Claude `settings.json` is kept. The Default model follows the plan of your host login, which stillsuit reads with `claude auth status` at each start. Auto memory is off.
- Every session gets fixed instructions for the agent, as managed Claude Code memory. They describe the sandbox, the `stillsuit add` command for each kind of access and what a denial looks like. The agent also mentions likely stillsuit bugs or gaps in one line at the end of its answer. Your own `~/.claude/CLAUDE.md` and the project `CLAUDE.md` still load. The instructions are guidance, the container and filters enforce the limits.
- Plugins get an empty writable data dir that ends with the session.
- Transcripts of the project are shared with the host, so `--resume` works both ways. The agent can read earlier host sessions of the project.
- The `env` block in your `settings.json` also applies in the container. It can override variables that stillsuit sets, such as the proxy or auth variables.
- Helpers in `settings.json` that use host paths fail in the container. This covers `apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport` and `otelHeadersHelper`.
- A status line, file suggestion or hook runs in the container only if its command is a file under `~/.claude`, or `bash` or `sh` followed by such a file. stillsuit removes every other one from the container copy of `settings.json` and prints one line for each. A command such as `jq ...` is removed. A script that a kept command runs can use only tools from the image. The full rule is in [docs/spec/container.md](docs/spec/container.md#settings-copy).
- Symlinked skills, agents, commands or plugins that point outside `~/.claude` do not work in the container.
- The Claude token lives 1 year. stillsuit warns 30 days before it expires. To replace it, delete `~/.config/stillsuit/claude-token`, run `stillsuit`, then revoke the old token in the claude.ai settings. The agent can read the token.

## tmux

Shift-enter and copy inside tmux need this tmux config, tmux 3.2 or later:

```
set -g extended-keys on
set -g set-clipboard on
```

- `extended-keys on` lets tmux pass shift-enter on to claude as its own key. Without it shift-enter arrives as a plain enter.
- `set-clipboard on` lets claude copy text to the clipboard of the outer terminal.
- stillsuit passes `TERM_PROGRAM` from the host, so claude knows it runs in tmux.

## Upstream proxy

`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` are respected. They are passed into the container. If a proxy URL holds a user name and password, the agent can read them. Keep proxy credentials out of the proxy URL.

The proxy needs an [egress](#egress-filter) entry with its port, such as `localhost:3128`.

If the proxy inspects TLS, set `proxy_ca_file`. It also covers a GitLab host with a private CA.

## Logs and cleanup

- Session logs are in `~/.local/state/stillsuit/logs/`, one file per run. They are never rotated. On an error, `stillsuit` prints the path.
- Session dirs in `~/.local/state/stillsuit/sessions/` are deleted at exit. After a crash, the next run removes the leftovers and revokes old GitLab tokens.
- mise volumes stay after exit. An image build removes those of old images. `stillsuit prune` also removes those of project dirs that are gone.

## More

- [docs/spec/overview.md](docs/spec/overview.md): goals, threat model and accepted risks. The other files in [docs/spec](docs/spec) hold the exact behavior.
- [docs/architecture.md](docs/architecture.md): components and code structure.
- [docs/testing.md](docs/testing.md): build and test commands.

## License

Copyright (C) 2026 Andrea Weisskopf

stillsuit is free software under the GNU Affero General Public License, version 3 or any later version (`AGPL-3.0-or-later`). See [LICENSE](LICENSE).

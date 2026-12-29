# Overview

stillsuit runs Claude Code in a rootless podman container on a developer machine. The agent gets only the access the developer grants, for example to single GitHub repos, AWS profiles and SSH hosts.

The command is `stillsuit`. It is an almost drop-in replacement for `claude`. Run it in a project dir and it starts a container with Claude Code inside.

## Goals

- GitHub: access per repo, set in the config. `read` or `write` for each matching repo. For the rest, only clone and fetch of public repos, without the token.
- Current repo: rules name the repos behind the remotes of the current dir with the placeholders `@origin` and `@remotes`. The first matching rule decides, as for any repo. There is no implicit access. Without a rule the current repo is like any other repo, see [current-repo.md](current-repo.md).
- GitLab: git over HTTPS and `glab` for one self-hosted host, `read` or `write` per project. `write` adds push and merge request creation, edits and comments. GitLab enforces it through a fine-grained token minted per session, see [gitlab.md](gitlab.md).
- AWS: role credentials for chosen profiles
- TFC: team tokens for chosen teams, see [tfc.md](tfc.md)
- SSH: logins to configured `user@host` pairs with the keys of the host ssh-agent
- Network: blocked by default. The `egress` list opens targets by name or address, see [egress.md](egress.md).
- Claude Code: works with a regular Anthropic subscription
- Session control: change AWS profiles, TFC teams, GitHub rules, GitLab rules, SSH hosts, added dirs and the egress list of a running session from the host, and open a shell in its container, see [control.md](control.md)
- Works with and without an upstream proxy
- macOS and Linux hosts, podman only (no docker)

Requirements behind the design:

- Narrow: the agent gets only the access the task needs
- Short-lived: access ends with the session
- Not extractable: the agent cannot read or leak a long-lived credential
- Universal: works without an org admin and on repos you do not own
- Not brittle: allowlists that deny anything unknown, no filters that must catch every bad request

## How it fits together

One Go binary on the host does everything. It starts the container and serves it. [../architecture.md](../architecture.md) shows the components and flows.

The host needs podman, gh, the `claude` CLI, for AWS profiles AWS CLI v2 and, with a `gitlab` section, glab.

Details are in [cli.md](cli.md), [current-repo.md](current-repo.md), [control.md](control.md), [github-proxy.md](github-proxy.md), [egress.md](egress.md), [gitlab.md](gitlab.md), [mcp.md](mcp.md), [ssh.md](ssh.md), [credentials.md](credentials.md), [tfc.md](tfc.md), [image.md](image.md), [container.md](container.md) and [session.md](session.md).

## Threat model

The agent is untrusted. A prompt injection can make it act against the developer. The container is the boundary. Claude Code auto mode adds a second layer, but it is not a security control.

What stillsuit protects:

- The GitHub token never enters the container. The proxy on the host adds it to requests that a rule allows.
- The developer's GitLab host token stays on the host. Only a short-lived session token, scoped by GitLab to the configured projects, enters the container.
- The CA private key, the SSO session, the `terraform login` token and the `gh` and `glab` login data stay on the host.
- SSH private keys stay in the host ssh-agent. The agent filter signs only logins for allowed `user@host` pairs.
- Host files outside the mounts are not visible.
- The container and the mise install step have no network access by default. They reach only the stillsuit services on the host and the targets on the `egress` list, see [egress.md](egress.md).
- The sandbox cannot change how `claude` behaves on the host (settings, hooks, plugins, MCP servers).

What stillsuit does not protect:

- Anything the container can read can be sent out, also what it reads from the GitHub proxy and from MCP servers. It can go to every target on the `egress` list, and with the list `["*"]` to every host, see [egress.md](egress.md#accepted-risks). DNS query names can still leave the session.
- Credentials that the container holds (AWS role credentials, TFC team tokens, GitLab session token, Claude token) can be copied.
- Anything the agent writes to the project dir or to an added dir.
- Anything an allowed SSH login can do on the remote host.

Rule: nothing long-lived goes into the container, except the Claude token. Short-lived credentials that the server scopes, such as AWS role credentials and the GitLab session token, may go in.

## Requirements and status

| Requirement | GitHub | GitLab | AWS | SSH | Claude |
| --- | --- | --- | --- | --- | --- |
| Narrow | yes, with the token git, REST and GraphQL reach only the repos in the session rules. Public repos can be cloned without it. User profiles stay readable. | yes, git only, the projects of the session rules, as of the last mint | as narrow as the chosen profile | the `user@host` pairs of the session, as far as the remote account allows | inference only |
| Short-lived | yes, no credential in the container | revoked at exit, at most 48 hours after a crash or a failed revoke | until the credentials expire (1 to 12 hours) | yes, no key in the container. Changes made on the remote host can last. | no, the token lives 1 year |
| Not extractable | yes | no, readable and copyable | no, readable and copyable | yes | no, readable and copyable |
| Universal | yes | needs GitLab 19.2 or later | yes | yes, needs only the host agent and `known_hosts` | yes |
| Not brittle | yes, the proxy denies anything unknown | yes, GitLab enforces the token scopes | yes | yes, the filter denies anything unknown | yes |

## Accepted risks

These are project decisions. Do not raise them again without new facts.

| Risk | Why accepted |
| --- | --- |
| Writable project dir and added dirs. A malicious or injected agent can plant code that runs on the host later, for example in `.git/config`, `.git/hooks`, `.claude/settings*.json`, `.mcp.json` or a `Makefile`. This holds for every dir given with `:rw` to `--add-dir` or `stillsuit add dir`. | The agent must write the project to be useful. Added dirs are read-only unless given with `:rw`. Add only dirs the task needs. Review the diff before running git, claude or make on the host. A possible guard for later: snapshot those files at start and warn on change at exit. |
| Swap before mount. The project dir and added dirs are checked at start or at `add dir`, but podman or the mount helper resolves them again when it mounts them. A process on the host can swap a checked dir for a symlink to a refused dir in between, for example the agent of another session that has a parent dir mounted. | stillsuit trusts the host it runs on. The guard catches mistakes, not a hostile host. |
| A read-only added dir protects only its own tree. Inside a writable dir, the agent can change what lives around it and affects it, for example a build file in the parent or a git dir outside the read-only dir. A file hard-linked from a read-only dir into a writable dir can be written through the writable path. Read-only applies to the container only, host processes still write the dir. A host mount that appears below a read-only dir after the check at start, or after the dir was added during the session, can stay writable in the container. | Read-only is for reference material. Give it a place outside writable dirs when that matters. At start a `ro` dir with a host mount below it is refused. During a session the dir mount helper makes the mounts below a `ro` dir read-only too. See [container.md](container.md#host-mounts-below-a-ro-dir). |
| Shared transcripts. `projects/<this project>/` is mounted read-write. The agent can read every earlier host session of this project. Old transcripts may hold pasted secrets or env dumps. | Resume in both directions depends on it. |
| Readable private data. The token cannot leak, but anything it can read can be read and sent out. | A narrowly scoped token limits the damage. The `egress` list limits where it can go, but it is not a complete guard, see [egress.md](egress.md). |
| `stillsuit exec --root` runs a privileged root process in the container. It can leave the sandbox and bypass the egress filter. | A deliberate escape hatch for the developer, for example to install packages. The root shell reads files the agent can write, for example `~/.bashrc` and scripts in the project dir. So the agent can run code as root through it. See [control.md](control.md#exec). |
| Host loopback and instance metadata. A listed loopback port opens whatever listens there. The list `["*"]` opens every service on the host loopback and the metadata service, see [egress.md](egress.md#accepted-risks). | Only listed loopback ports and the stillsuit services are reachable, see [egress.md](egress.md). On Linux stillsuit maps the host loopback on purpose, see [container.md](container.md). With old pasta the container gets IPv4 only, so the host `::1` stays out of reach. The proxy tunnel itself refuses loopback targets. Binding the proxy to a non-loopback address is ruled out. |
| GitHub `write` is only as safe as the server. The proxy narrows what the host token can do. It cannot inspect a push, so a force push or a workflow file in a push passes. Branch protection on the server is the real guard for the default branch. | Pushes cannot be checked for content or for non-fast-forward. Use branch protection and give `write` only to repos where that is acceptable. |
| GitHub links into other repos. An allowed repo shows the titles and states of linked issues and pull requests in other repos, for example a parent, a sub-issue, a blocker or a cross-reference. It also shows the names and basic fields of other repos it links to: a fork's parent and source, and the head repo of a pull request, in GraphQL and in REST repo objects. Commits of other repos in the same fork network can be read by a known SHA, through git and REST. | `gh` shows linked issues and needs their titles. Bodies, comments and code of other repos stay denied. GitHub keeps one object store per fork network, so the proxy cannot tell which repo a commit came from. The SHA must be known: the fork list and cross-repo compare are denied, see [github-proxy.md](github-proxy.md#links-into-other-repos). |
| Any public GitHub repo can be cloned and fetched without a rule, also with a closed `egress` list. Such a repo can carry harmful instructions for the agent. | Submodules and git dependencies need it. The token and private repos stay out of reach, because the request goes out without the token, see [github-proxy.md](github-proxy.md#clone-and-fetch-without-a-rule). |
| A repo rename can make a cached node-id lookup stale for the rest of the session. | The cache holds Repository and PullRequest ids only. A new session starts clean. |
| GraphQL `repository(owner, name)` follows renames. An old name that a rule matches can return the renamed repo, even when no rule matches its new name. | The proxy sees only the name in the request and does not filter responses. The old name must still match a rule. |
| A session can learn whether an Issue or PullRequest node id exists. The deny texts for a node differ: an id that does not exist, an id in a repo with no rule, and an id in an allowed repo. The session never learns the repo. | The id must be known. The text names the id and never the repo, see [github-proxy.md](github-proxy.md#deny-messages). |
| GraphQL `repository(owner, name) { issue(number) }` follows transfers. An issue moved out of a repo that a rule matches can be read through the old repo and number, even when no rule matches its new repo. | Like renames. The proxy sees only the names in the request and does not filter responses. The old repo must still match a rule. |
| A `gh` or `glab` version pinned in a mise config is ignored. The wrappers always run the binary of the image. | A mise `gh` or `glab` would run without the dummy token and the GitHub proxy, or without the GitLab token. See [image.md](image.md#wrappers-and-mise). Later: run the version that mise resolves, see the [roadmap](../roadmap.md). |
| Any process in the container can use the GitHub proxy. | The rules are the limit, not the choice of `git` and `gh`. The proxy password only keeps out host processes and other containers. |
| Proxy URLs are passed into the container with their user name and password. | Proxy credentials in the URL are a user choice. |
| The Claude token is an env var, so every child process of the agent inherits it. | It cannot be stripped. Revoke and replace instead, see [credentials.md](credentials.md). |
| AWS credentials outlive the session until they expire and cannot be revoked early. | They expire with the permission set session duration. The developer picks a narrow profile. |
| The `env` block of the host Claude `settings.json` also applies in the container. It can override variables that stillsuit sets and break it. | stillsuit does not warn. The agent can change its own env anyway, so pinning gains nothing. |
| Symlinks inside `skills/`, `agents/`, `commands/` or `plugins/` that point outside `~/.claude` are dead in the container. | No warning. |
| A hook or status line file under `~/.claude` can be swapped for a link or another file between the check and the container start. | It needs write access to the host `~/.claude`, which already allows more direct harm. |
| GraphQL queries can use up the developer's GitHub rate limit. | Rare. |
| GitLab: the agent can copy the session token, which stays valid until revoked or for at most 48 hours. There is no push check, so branch deletes and tag moves are stopped only by protected branches and tags. `write` lets the agent edit and comment on any merge request in the project. The host token has full `api` scope. One inactive token per session, and one more per GitLab change, stays in the developer's token list. | See [gitlab.md](gitlab.md#accepted-risks). |
| The agent, and so a prompt injection, can read its exact grants and the host path of the deny log dir, see [control.md](control.md#list). | Most can be found by probing anyway. The host enforces every grant. |
| Session logs are mode 0600 and never rotated. | The log is on the developer's own machine. A retention rule can come later. |
| Tunnels through an upstream proxy skip the address check after DNS, because the upstream proxy resolves the name. | Tunnels go only to the two GitHub tunnel hosts on port 443, see [egress.md](egress.md#github-hosts). Loopback IP literals and `localhost` are refused before any dial. |
| Actions downloads go to any host that `api.github.com` names in the redirect. Through an upstream proxy they skip the address check after DNS too. | Only GitHub picks the host, over verified TLS. The request holds no token. IP literals and `localhost` are refused. See [github-proxy.md](github-proxy.md#actions-downloads). |
| Tunnel clients that half-close a connection may hang until the idle timeout. | Tunnel clients are TLS clients that do not half-close. |
| An added repo with its own `user.name` or `user.email` on the host commits with the identity of the project dir. | The identity is passed as env vars, which apply in every dir. One identity per session keeps it simple. |
| A remove during a session does not take back what already happened. Copied AWS credentials stay valid until they expire. A copied GitLab token stays valid until it is revoked. Clones, pushes and reads stay done. Open ssh connections stay open, and connection sharing can reuse them. A process keeps the files it holds open in a removed dir. | Remove narrows what comes next. Pick narrow profiles and rules from the start. See [control.md](control.md). |
| A dir mount helper that runs out of time is killed. It can have attached dirs just before. The session counts the add as failed and does not know these mounts. They stay visible in the container until it ends, and `remove dir` cannot detach them. | The helper has a fixed time limit so the command does not hang. The dir was checked before the mount, so nothing the guard refuses gets in. See [container.md](container.md#dirs-in-a-running-session). |
| On macOS any process of the developer on the host can replace the helper copy in the podman machine, through `podman machine ssh`, between the hash check and the run. | Such a process can do more harm directly, as with the control channel. See [container.md](container.md#where-the-helper-runs). |
| Every process of the developer's user on the host can use the control channel of a session, also code the agent planted in the project dir. | The file system is the boundary. With `--userns=keep-id` the container runs under the developer's uid, but the socket is outside every mount, so the container cannot reach it. Code that runs on the host as the developer can do more harm directly. |
| A remove from two AWS profiles to one makes the last one the default. The agent then reaches that account without `--profile`. | One profile is always the default, see [credentials.md](credentials.md#aws). The developer chose the profile for the session. |
| A project dir or added dir under `~/.local`, `~/.cache` or `~/.config` leaves that parent dir root-owned in the container. `mise install` then cannot write its dirs and the start fails with exit 123. Tools that write config under `~/.config` fail. | podman creates implicit mount parents as root and only the project dir and added dirs trigger it. Common layouts like `~/projects/x` are not affected. See [container.md](container.md#home-dir). |
| Races between two first runs. | The CA file is created with `O_EXCL`, so one start wins. The pins file is written under a lock, see [current-repo.md](current-repo.md#concurrent-starts). |
| The placeholder sets come from whatever remotes exist at the first start with no pin entry for its dir. That also covers dirs where earlier sessions ran without a pin. An agent that edited `.git/config` before that start gets what the placeholder rules give the repo it chose. Later remote changes fail the start. | There is nothing to compare against at the first start. It prints every pinned remote with its URLs. See [current-repo.md](current-repo.md#accepted-risks). |
| `@remotes write` gives write to every repo behind a remote, also upstream. | It is written by the developer. See [current-repo.md](current-repo.md#accepted-risks). |
| Root on an SSH forwarding hop can use the forwarded agent while the connection is open. | It only gets signatures for allowed `user@host` pairs. Every hop in the chain is checked, see [ssh.md](ssh.md#agent-forwarding-and-jump-hosts). |
| An allowed SSH login can make changes that outlive the session, for example a new key in the remote `authorized_keys`. | The remote account is the limit, like the server is for GitHub `write`. Allow only accounts where that is acceptable. |
| An `ssh_hosts` entry for GitHub, by name, by IP or by any name with GitHub's host key, lets ssh reach GitHub with the developer's own key. That skips the `github` rules of the GitHub proxy. | Adding it is the developer's explicit choice. stillsuit does not refuse it. |
| The container can open many SSH agent connections. Each one opens a connection to the host agent, so the host agent can reach its fd limit (256 by default for ssh-agent on macOS). The developer cannot use the agent until the session ends, also outside stillsuit. | There is no limit on concurrent connections, the same as for the GitHub proxy. A limit can come later. |
| Any process in the container can use the SSH agent filter. | The allowlist is the limit. The filter password only keeps out host processes and other containers. |
| The container can list the public keys of the host agent and their comments. | Public keys are not secret. The private keys stay in the host agent. |
| The filter trusts the known_hosts files that ssh uses on the host, the user files and the global files from the ssh config. A wrong key there is trusted too. Whoever holds a trusted CA key can make a certificate for any allowed host the CA line names. Hosts that share a host key count as one host. | stillsuit trusts the host it runs on. The host key is the identity of a host. A CA line states that the developer trusts that CA for those names, the same as in ssh. The host ssh trusts the same files. |
| An `Include` in the host ssh config can pull in a config file from a dir the container can write: the project dir, an added dir or `~/.claude/projects/<this project>/`. Every added dir counts, also a `ro` one, because a `rw` dir can lie inside it. Such a file can point `UserKnownHostsFile` or `GlobalKnownHostsFile` anywhere. | stillsuit cannot see where a config file came from. It refuses known_hosts files inside those dirs, see [ssh.md](ssh.md#known-hosts-files). An `Include` of a writable dir is the developer's own setup. |
| The CA path is stricter than the plain key path. One machine under two allowed names, with a different user on each, is denied through the CA path but allowed with its plain key in a known_hosts file. | A certificate valid for several hosts needs the user on all of them, see [ssh.md](ssh.md#host-certificates). A plain key is the identity of one machine, so its names count as one host. |
| Cert swap. When several valid certificates exist for the same host key, the container picks the one it binds. The filter cannot recompute the exchange hash, so it cannot see which certificate the server sent. A bind can then carry another certificate than the server used, which changes or shrinks its CA hosts. | It needs a certificate from a trusted CA, for the same host key, that names another allowed host. Short certificate lifetimes keep the window small. |
| Some dirs allow `go+x`: the session `claude/` dir always, and on NFS `~/.claude/projects/<this project>/`. Other users can pass through them, but cannot list them. | Nested mounts on NFS need it, see [container.md](container.md#nfs). The session dir, the state dir and a home dir at 0700 stay closed to other users. |
| `mise install` at start installs what the project config names and what the host global config names. The agent can write the project config. The config can also come from upstream content, such as a fetched branch or a cloned repo. The start install in the session can run its code at every start, before the user types anything, with the session env: the Claude token, GitHub proxy access and the GitLab token. The install step before the session runs it too, and its result lasts in the mise volume across sessions of the project dir. A binary planted there survives `git clean -fdx` and a fresh checkout in the same dir. A failed install, for example at the anonymous GitHub rate limit, ends the start. | The install runs in a container, where the agent could run it anyway. It reads no config above the project dir, only the generated `[tools]` copy of the host global config. The install step has no session secret, and only the volume of this project dir is affected. `--rebuild-mise` or a new image removes a planted binary. See [container.md](container.md#mise-install) and the other risks of the tool cache in [container.md](container.md#accepted-risks). |
| Every project dir with a mise config leaves a mise volume until prune removes it. With host global tools, every dir that a session starts in gets one, also a dir without a mise config. An image rebuild makes the next start in every project a cold install. | There is no automatic prune at a start without a build. `stillsuit prune` removes unused volumes, see [control.md](control.md#prune). |
| The `HOME` volume has no size limit, and it can stay behind when its container is removed without `-v`. | It uses disk instead of RAM. `podman volume ls --filter dangling=true` lists leftovers and `podman volume rm <id>` removes one. See [container.md](container.md#home-dir). |
| With home on NFS shared by several machines, the sweep on one machine can remove the session dir of a live session on another machine. It happens when file locks are not shared between the machines, for example with a `nolock` mount. | Sessions usually start from one machine. Sessions on the same machine see each other's locks. A guard that limits the sweep to its own machine can come later. |

## Rejected ideas

These were evaluated and dropped. Do not propose them again without new facts.

| Idea | Why not |
| --- | --- |
| CA name constraints for the GitHub hosts | The CA is regenerated often and can be rotated if it leaks. Not worth the code. |
| Credential injection that swaps placeholders anywhere in a request | The agent can send the placeholder to an echo service and read the real token back. It also does not limit what the token can do. The proxy sets the header itself and never swaps a placeholder. |
| `gh auth login --scopes` | Only classic scopes. The minimum for private repos is `repo`, which is full access, with no expiry. |
| Fine-grained personal access tokens | Manual browser creation, org admins can block them, and they cannot contribute to public repos you are not a member of. |
| GitHub App installation tokens | An org owner or the maintainers must install the App. Actions show up as the App, not as you. |
| Scoping the GitHub token per session instead of filtering reads in the proxy | There is no API to create fine-grained tokens, only a pre-filled web form. Upstream tracks this in [cli/cli#2531](https://github.com/cli/cli/issues/2531), still open and blocked on GitHub. Driving that form needs the web session cookie and sudo mode, is a terms-of-service gray zone and cannot follow rule changes during a session. App tokens are rejected above. A scoped token still reads every public repo. The proxy stays the boundary. |
| A visibility check through the API before a clone without a rule | GitHub already decides when the request has no token. A check adds calls, a cache and a gap between check and use. |
| Sending the token for public repos that no rule matches | A wrong guess about what is public would open a private repo. Without the token no mistake can. |
| A config switch for clone and fetch without a rule | The token is not involved. One behavior is simpler to explain and test. |
| `gh` reads of public repos without a rule | GitHub limits API requests without a token to a small number per hour, and GraphQL needs a token. |
| Allowing GraphQL queries by operation name or hash | `gh` builds its field lists at run time, so names and hashes change with flags and versions. |
| Filtering GraphQL or REST responses | A filter must find every piece of data from other repos in every response shape. It fails open. |
| Adding or forcing a `repo:` qualifier in search text | OR, parentheses and several `repo:` qualifiers widen the search again. The proxy checks the text as sent instead. |
| Generating the GraphQL field allowlist from GitHub's schema | The schema holds many fields that reach other repos. A hand-written table of what `gh` reads denies new fields until someone checks them. |
| Token minting tools and secret engines | None fits: no per-token scoping, CI-only, an OIDC identity needed, or a server needed. |
| Pins in the config file, implicit access to the current repo next to the rules, a `--repin` flag | See [current-repo.md](current-repo.md#rejected-ideas). |
| GitLab classic tokens, project and group tokens, impersonation tokens, a proxy that injects the GitLab token, a request-parsing GitLab proxy, GitLab issue support, `read_user` at the instance boundary | See [gitlab.md](gitlab.md#rejected-ideas). |
| A GitHub MCP server instead of the GitHub proxy | No repo scoping, no `git fetch`, and the agent would use MCP tools instead of `gh` and `git`. A user can still add one as a remote MCP server. That is an accepted risk, see [mcp.md](mcp.md#config). |
| Route all container traffic through the GitHub proxy | If the proxy breaks, everything breaks. Behind an upstream proxy it adds a second proxy to every request. |
| Bind the GitHub proxy to `0.0.0.0` or another non-loopback address | It would expose the proxy to the LAN. |
| Reach the proxy through the bridge gateway IP or `--add-host ...:host-gateway` | Both fail on podman machine. |
| Docker as a runtime | Podman is the only supported runtime. |
| Outbound network filtering in place of the SSH agent filter | The egress filter limits hosts and ports, see [egress.md](egress.md). It cannot check the user or the hosts behind a jump host. |
| Reusing OpenSSH code for the host certificate check | OpenSSH has no library and no offline host certificate check. Running `ssh` checks only during a live connection. Tests pin the parity instead, with certificates made by `ssh-keygen -s` and real `ssh` and `sshd` through the filter. |
| Passing the host ssh-agent socket into the container | The agent could sign anything with every key. podman machine cannot pass a unix socket anyway. |
| Copying `~/.ssh/config`, or host aliases in `ssh_hosts` | Entries use real host names. Nothing from the host ssh config or known_hosts files is copied except the `known_hosts` lines of allowed hosts and the `@revoked` lines. |
| Fixed OpenSSH default paths for the known_hosts files, or a parser for the ssh config in stillsuit | Fixed paths miss setups where the ssh config points elsewhere. `ssh -G` resolves the config the way ssh does, see [ssh.md](ssh.md#known-hosts-files). |
| Mount `.git/hooks`, `.git/config`, `.claude/` and `.mcp.json` read-only | Blocks the worst paths but breaks git commands that write config. |
| Refuse to start when the proxy URL holds a user name and password | Proxy credentials in the URL are a user choice. |
| Pin or blank the host settings `env` in the managed settings | No security gain, the agent can change its own env anyway. |
| A warning for dead symlinks in `~/.claude` | Dead links are rare. |
| A fixed agent git identity, or a generic dotfile copy | The host `user.name` and `user.email` are used. Nothing else is copied. |
| STS session policies and a second `sts:AssumeRole` hop | The permission set is already narrow. |
| A host credential endpoint or daemon for AWS | Rewriting the file covers refresh. |
| Mounting a single AWS file, or replacing files by atomic rename | A rename breaks a single-file mount and leaves a gap on directory mounts. Mount the dir and write in place. |
| Capturing the token from the `claude setup-token` output | It may draw a TUI and would need a pty. The developer pastes the token. |
| An OS keyring for the Claude token | Out of scope. |
| `CLAUDE_CONFIG_DIR` instead of the single-file `~/.claude.json` mount | It changes where Claude Code looks for everything else. Revisit only if the in-place fallback goes away. |
| The undocumented `CLAUDE_CODE_SANDBOXED` variable | Undocumented, so stillsuit does not use it. |
| Run without `--userns=keep-id` | Nested mounts on NFS would work, but files in the project would not belong to the developer. |
| Move the session dir to `$XDG_RUNTIME_DIR` | It needs a fallback when it is unset. podman machine on macOS shares only the home dir. Mode 0711 on the dirs stillsuit creates solves the problem with less change. |
| Make the session `claude/` dir 0711 only on NFS | One mode on every host is simpler and gets tested everywhere. The session dir and the state dir stay 0700. |
| A `stillsuit resume` command | Resume is a claude argument and stays passthrough: `stillsuit -- --resume`. |
| Login shells in the container | Debian's `/etc/profile` resets `PATH` there, which drops the mise shims and the wrapper dir. No stillsuit entry point starts one and nothing in a session needs one. See [image.md](image.md#wrappers-and-mise). |
| `mise activate` in the container | The shims are already on `PATH` and nothing in a session needs it. It puts the tool dirs before the wrapper dir, so a mise `gh` or `glab` would win over the wrappers. |
| Keeping or recycling containers between sessions | Every session starts from the image and ends with no container. |
| A control channel on a TCP port, writing session changes back to the config, a profile in the project dir, a full-screen interface | See [control.md](control.md#rejected-ideas). |
| A fixed home dir in the image, with `HOME` pointing there | It breaks the absolute paths shared with the host `~/.claude`. `HOME` stays the host home path, see [container.md](container.md#home-dir). |
| A flag to skip `mise install` at start, such as `--no-mise-install` | Left out on purpose, to see how much a blocked start disturbs. |
| A persistent volume for `/opt/mise` shared by sessions or by projects, mounted rw in the session | An agent could plant a binary there that a later session runs. The tool cache uses a volume per project dir, filled without secrets and mounted with an overlay, see [container.md](container.md#mise-tool-cache). |
| Other tool cache designs: a shared cache volume, the host mise dir, an image per project, config or tool, a plain read-only mount, a stamp inside the volume, `--rebuild` as an alias | See [container.md](container.md#rejected-ideas). |
| Other ways to pass the host global mise config: a bind mount at `~/.config/mise`, its settings, env, hooks or tasks, a full copy, mise commands that load it, the output of `mise config get -g tools` as is, a wipe of every volume on a change | See [container.md](container.md#rejected-ideas). |
| Fix the mode of the developer's dirs automatically | stillsuit never changes the mode of a dir it did not create. It prints the `chmod` command instead. |

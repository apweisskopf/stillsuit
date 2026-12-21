# Roadmap

Follow-ups that are not done. The current behavior is in [spec/overview.md](spec/overview.md).

## Follow-ups

- Pin the base image by digest.
- Pin the apt key fingerprints and verify the AWS CLI signature.
- gh downloads that redirect to storage hosts outside GitHub, such as Actions artifacts and run logs. Today the GitHub proxy tunnels only to the fixed GitHub host list, so they fail, see [spec/egress.md](spec/egress.md#github-hosts).
- An upstream g0efilter option to refuse unlisted names before it forwards them, a small change in its DNS handler. Then use it, so that DNS query names no longer leave the session, see [spec/egress.md](spec/egress.md#accepted-risks).
- Open egress for configured services automatically: the Claude API, GitLab, SSH hosts, AWS and TFC. For example with words in the `egress` list such as `<claude>` or `<github>`. Today each host is listed by hand, see [spec/egress.md](spec/egress.md#the-list). Such words are bad entries today, so adding them breaks no config.
- A proxy for `api.anthropic.com`, so the Claude token stays on the host.
- An opt-in config list of user-curated files to copy into the container, for example git config or dotfiles. This also lets symlinked skills, agents, commands and plugins work, by mounting or copying their targets.
- Install `gh`, `glab` and maybe `claude` through mise, so the wrappers run the version that mise resolves and project pins work. Today a pin is ignored, see [spec/overview.md](spec/overview.md#accepted-risks).
- Filter the options of the global mise tools, for example drop `postinstall` and `install_env`. Today the whole `[tools]` table of the host file reaches the install step, see [spec/container.md](spec/container.md#host-global-tools).
- Read the full global mise file set and merge it as mise does, `conf.d/*.toml` and `config.local.toml` included. Today only one host file is read.
- Prune mise volumes automatically at start. Today only an image build and `stillsuit prune` remove them, see [spec/image.md](spec/image.md#mise-volumes).
- An option to override refused dirs, for example to work on a dotfiles repo that holds the host global mise config, see [spec/cli.md](spec/cli.md#host-global-mise-dirs).
- Give the implicit parent dirs of a project dir or added dir under `HOME` their own anonymous volumes, owned by the developer with `U=true` and removed with `rm -v` like `HOME`. Today podman creates them as root, so a project under `~/.local` or `~/.cache` fails the start in `mise install`, see [spec/container.md](spec/container.md#home-dir).
- Reorder a runtime `add dir` of a dir that contains an added dir with the other mode, instead of refusing it: remove the inner dir, add the outer dir and add the inner dir again, as one step. Cost: an undo when the add again fails, and a short moment where the inner dir is gone in the container. See [spec/control.md](spec/control.md#add-dir).
- CLI tests that run the built binary: flags, exit codes and messages. Build it once in `TestMain`, then run it with a temp `HOME` and a fake `podman` on PATH. Today the session tests go through `internal/app`, and the CLI checks were manual.
- A fake `aws` with one profile in `TestSessionIntegration`. Today a real profile is tested only by the manual `TestRealProfile`.
- A test-only upstream proxy on the host, so the git and gh script in `TestSessionIntegration` also runs through an upstream proxy.
- A real image build in `TestSessionIntegration`. In a full run of `internal/app`, `TestGitLabGitIntegration` builds the shared image first, so the session start never builds and the check that the cleanup keeps the `stillsuit:` images has no build to check.
- The real `ssh -G` in `TestSessionIntegration/ssh`, with a test ssh config in a temp `HOME`, for example a `GlobalKnownHostsFile` with an `@cert-authority` line. Today a hook answers `ssh -G`.
- A real mise tool download in an integration test. Today `TestMiseInstallStep` and `TestMiseGlobalTools` install from a host listener.
- Integration tests for signals and the terminal: Ctrl-C during a turn, SIGTERM, SIGHUP, `kill -9` and the sweep at the next start, the `exec` terminal and the `list` menu.
- An integration test with the home dir on NFS, on Linux.
- Integration tests on macOS. The integration job runs on Linux only. Not covered: `add dir` through the podman machine, also outside the machine shares, a `ro` dir at start and through `add dir` with a machine share below it, a project dir outside `$HOME`, a stopped podman machine in the preflight, and `NO_PROXY` kept by the podman machine.
- A contributor rule on complexity, to discuss and place, for example in `AGENTS.md`. Agents tend to build code for every case instead of steering the feature. Draft:
  - Complexity is a cost. Weigh it like any other part of a feature.
  - Steer the feature, not only the code. Narrowing scope, refusing a case or changing the behavior is often better than handling everything.
  - Judge cost against value. Cost is code, tests, new states and new failure modes. Value is who needs it and what they lose without it.
  - Not supporting a case is a real design choice, not a shortcut. So is a simpler behavior that serves the common case well.
  - When a feature starts to grow complex, stop and step back before building. If the call is not clear, prepare it for the maintainer: the options, the cost of each, what users gain or lose, and a recommendation.

## Planned

Session control comes in three features. The first two are specified, see [spec/control.md](spec/control.md). The second covers GitLab rules and dirs in a running session.

- Feature 3: guided setup on first start, with the reserved command word `init`. To be discussed. A fresh config has no rules, so it could offer `@remotes read` for the repo in the current dir.

## Later

GitHub:

- REST writes for pull requests, issues and comments, so that direct API use works:
  - `gh api` and scripts that create or edit PRs, issues and comments over REST
  - review comment replies (`POST .../pulls/{n}/comments/{id}/replies`)
  - API-created branches and tags (`POST .../git/refs`, body limited to `refs/heads/` and `refs/tags/`)
- a more flexible rule model: custom permission sets and finer rules, for example per branch or per operation. The config shape already separates rules from permission sets.
- allow reads of public repos by default, for ease of use. Today a public repo needs a rule like a private one. Idea: forward reads that match no rule without the token, so GitHub itself limits them to public data. Open points:
  - it works for git and REST, not for GraphQL, which needs a token
  - unauthenticated REST is limited to 60 requests per hour and has no code search
- commands that list repos across an owner, such as `gh repo list` and `gh org list`, are denied, because the reads are not tied to a repo. Find a way to allow them that shows only repos the rules match, if users need them.
- other git hosting services, with the same pattern. GitLab git and `glab` are done, see [spec/gitlab.md](spec/gitlab.md).
- parse quotes in search text, so that quoted phrases inside groups work. Today `gh search issues --repo o/r "fix crash"` is denied, because `gh` puts the phrase in a group. Also verify how GitHub treats `'`. Today a `'` at depth zero denies the search, so `don't` fails. If GitHub reads `'` as plain text, allow it.
- git LFS, `raw.githubusercontent.com` for private repos and GitHub Enterprise hosts

GitLab:

- git LFS and more than one GitLab host
- cover projects the developer can see but is not a member of, for example `internal` projects. The session token lists projects with `membership=true`, so a rule like `**` gives no access to them, see [spec/gitlab.md](spec/gitlab.md). Open points:
  - whether a GitLab fine-grained token can be scoped to projects the user is not a member of (unverified)
  - every visible project can be thousands on a large instance
- rewrite more SSH URLs to HTTPS in the container. Git rewrites only `git@<host>:` and `ssh://git@<host>/`, see [spec/gitlab.md](spec/gitlab.md). Some instances use another SSH user or host. Clones with those SSH URLs miss the rewrite and fail, and so does `glab repo clone` with its default SSH protocol. HTTPS URLs work. stillsuit warns at start about such a remote of the current repo, see [spec/current-repo.md](spec/current-repo.md#ssh-remotes). Open points:
  - take the SSH prefix from `ssh_url_to_repo` in the project list stillsuit already fetches, and add `insteadOf` rewrites for it
  - or add a config field for the SSH user and host
- let `glab mr note` work. In glab 1.128.0 it fails with a fine-grained token error that asks for the project permission `Work Item: Create`. The write permission set does not include it, see [spec/gitlab.md](spec/gitlab.md). Comments through `glab api` on the merge request `/discussions` endpoint work today and need no extra permission. Open points:
  - check what `Work Item: Create` allows, in particular whether it would let the agent create issues, before adding it to the write set
  - or tell the agent to comment through the discussions endpoint and document that

Current repo:

- `@remote:NAME`, a placeholder for the repos behind one named remote. It would cover "origin no, other remotes read", which cannot be written today, see [spec/current-repo.md](spec/current-repo.md#accepted-risks).
- a default rule list for a missing `github` section or GitLab `rules` key, for example `@remotes read`. Today a missing section means no rules. Adding the default later is a small change.

Claude dir:

- split `CLAUDE.md` into sections for the host and for the sandbox
- a separate transcript store for the sandbox, if sharing turns out too risky
- check whether the missing host shell config (bash and zsh dotfiles) causes problems

Containment:

- snapshot `.git/config`, `.git/hooks`, `.claude/settings*.json` and `.mcp.json` at start and warn on change at exit
- a retention rule for session logs

MCP servers, see [spec/mcp.md](spec/mcp.md):

- Tool filtering in the proxy, for example an allowlist of tool names per server.
- Import remote HTTP servers from the host claude config. Its `~/.claude.json` has user, local and project scopes in an undocumented format.
- Keep the tokens in the OS keychain instead of a file.
- A logout command. Deleting the local token file is the easy part. Better is a real logout at the server: revoke the grant through the provider's revocation endpoint (RFC 7009) where one exists, then delete the file.
- Entries in `mcp_servers` without a login. Today every entry needs an OAuth login. Such a server needs no proxy, only an `egress` entry and an entry in the container claude config. The user cannot add one today, because that config is not shared with the host.

Other:

- per-project profiles: a saved set of AWS profiles, GitHub rules, SSH hosts and dirs for a project, picked at start. A profile never lives in the project dir, because the agent can write there.
- issue trackers and wikis, through a proxy or an MCP server
- GitHub roadmap check: anything announced for downscoped tokens, a fine-grained PAT API or agent tokens. Last checked in November 2026: no API to create fine-grained tokens. Watch these:
  - [cli/cli#2531](https://github.com/cli/cli/issues/2531), `gh` token create and revoke, open since 2020 and labeled `blocked` on a GitHub API
  - [community discussion #148626](https://github.com/orgs/community/discussions/148626), no programmatic PAT creation
  - [community discussion #36441](https://github.com/orgs/community/discussions/36441), fine-grained PAT feedback
  - The 2026 agent token features cover Actions and Copilot only. Nothing covers a third-party agent on a developer machine.
- check whether a GitHub-specific proxy already exists that filters git, REST and GraphQL by repo
- SELinux hosts, for example Fedora: mount labels, shared mounts need `:z` not `:Z`

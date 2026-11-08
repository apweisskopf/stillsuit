# Roadmap

Follow-ups that are not done. The current behavior is in [spec/overview.md](spec/overview.md).

## Follow-ups

- Show GitLab in the `list` and `ps` control commands. A session can hold a GitLab grant that neither shows today. The kind `gitlab` is reserved in [spec/control.md](spec/control.md).
- Show mounted dirs in `list`. The kind `dir` is reserved in [spec/control.md](spec/control.md).
- Pin the base image by digest.
- Pin the apt key fingerprints and verify the AWS CLI signature.
- Remove old `stillsuit:*` image tags after a rebuild.
- A proxy for `api.anthropic.com`, so the Claude token stays on the host.
- An opt-in config list of user-curated files to copy into the container, for example git config or dotfiles. This also lets symlinked skills, agents, commands and plugins work, by mounting or copying their targets.
- Run `mise install` at session start when the project has a `mise.toml`. Today a session does not run it, so tools pinned in the project are missing. For example the Claude Code LSP plugin needs gopls, and LSP fails with "gopls not found" until the agent runs `mise install`. The next LSP call then works, with no restart, so running it in the session is a workable manual fix. Open points:
  - every start is slower and downloads the tools again, because tools are lost at exit
  - the project file decides what gets installed, and the agent can write it
  - mise asks to trust a project config, so decide how stillsuit handles that
- Move the session `HOME` off the tmpfs. It is a tmpfs with no size (`--mount type=tmpfs,...,U=true` in `internal/container/args.go`), so podman's default of half the RAM applies. Tool caches such as the Go build and module caches land there. In practice it fills up (about 1.8G) and it uses RAM. It is a tmpfs today because `HOME` is the host home path, which the shared image cannot know. Podman would create that path root-owned, as the parent of the mounts under it. The tmpfs with `U=true` gives a home owned by the user. Nothing can chown it later, because the container runs as the user with all capabilities dropped. Options to check:
  - a fixed home dir in the image, writable like `/opt/mise`, with `HOME` pointing there and the mounts moved under it. Writes go to the container layer on disk and are removed with the container. First find out why `HOME` is the host path today, for example absolute paths that Claude Code stores
  - an anonymous volume at `HOME` with `U=true` and mode 0700. The cleanup `podman rm` needs `-v`
  - move only the caches out of `HOME` with `XDG_CACHE_HOME`, `GOCACHE` and `GOMODCACHE`. This is cheap, but every tool needs its own variable

  Test on macOS and Linux.
## Planned

Session control comes in three features. The first is done, see [spec/control.md](spec/control.md).

- Feature 2: GitLab rules and directories in a running session, with the reserved kinds `gitlab` and `dir`, for example `stillsuit add dir PATH`. Dirs are added and removed in the running container, without a restart.
- Feature 3: guided setup on first start, with the reserved command word `init`.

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
- rewrite more SSH URLs to HTTPS in the container. Git rewrites only `git@<host>:` and `ssh://git@<host>/`, see [spec/gitlab.md](spec/gitlab.md). Some instances use another SSH user or host. Clones with those SSH URLs miss the rewrite and fail, and so does `glab repo clone` with its default SSH protocol. HTTPS URLs work. Open points:
  - take the SSH prefix from `ssh_url_to_repo` in the project list stillsuit already fetches, and add `insteadOf` rewrites for it
  - or add a config field for the SSH user and host
- let `glab mr note` work. In glab 1.128.0 it fails with a fine-grained token error that asks for the project permission `Work Item: Create`. The write permission set does not include it, see [spec/gitlab.md](spec/gitlab.md). Comments through `glab api` on the merge request `/discussions` endpoint work today and need no extra permission. Open points:
  - check what `Work Item: Create` allows, in particular whether it would let the agent create issues, before adding it to the write set
  - or tell the agent to comment through the discussions endpoint and document that

Claude dir:

- split `CLAUDE.md` into sections for the host and for the sandbox
- a separate transcript store for the sandbox, if sharing turns out too risky
- check whether the missing host shell config (bash and zsh dotfiles) causes problems

Containment:

- a network allowlist. It would also close the host loopback and metadata exposure and limit what the agent can send out.
- snapshot `.git/config`, `.git/hooks`, `.claude/settings*.json` and `.mcp.json` at start and warn on change at exit
- a retention rule for session logs

Other:

- per-project profiles: a saved set of AWS profiles, GitHub rules, SSH hosts and dirs for a project, picked at start. A profile never lives in the project dir, because the agent can write there.
- read-only added dirs, for example `--add-dir PATH:ro`, for reference material the agent must not change. A read-only added dir that contains the project dir needs the nested project mount, and so the `go+x` rule on NFS, see [spec/container.md](spec/container.md#nfs).
- issue trackers and wikis, through a proxy or an MCP server
- GitHub roadmap check: anything announced for downscoped tokens, a fine-grained PAT API or agent tokens
- check whether a GitHub-specific proxy already exists that filters git, REST and GraphQL by repo
- SELinux hosts, for example Fedora: mount labels, shared mounts need `:z` not `:Z`

# Roadmap

Follow-ups that are not done. The current behavior is in [spec/overview.md](spec/overview.md).

## Follow-ups

- Pin the base image by digest.
- Pin the apt key fingerprints and verify the AWS CLI signature.
- Remove old `stillsuit:*` image tags after a rebuild.
- A proxy for `api.anthropic.com`, so the Claude token stays on the host.
- An opt-in config list of user-curated files to copy into the container, for example git config or dotfiles. This also lets symlinked skills, agents, commands and plugins work, by mounting or copying their targets.
- Make a status line script inside `~/.claude` work in the container. It needs the same path and the tools it calls in the image.

## Later

GitHub:

- writes, such as PR comments and pushes to own forks
- per-repo and per-owner rules
- for GraphQL, allow only the queries `gh` sends for PRs, issues and comments
- other git hosting services, with the same pattern
- git LFS, `raw.githubusercontent.com` for private repos and GitHub Enterprise hosts

AWS:

- inject credentials into a running session, which also covers refresh. Write the files in place, never by atomic rename.

Claude dir:

- scan `settings.json` for hook and status line scripts and mount them read-only
- split `CLAUDE.md` into sections for the host and for the sandbox
- a separate transcript store for the sandbox, if sharing turns out too risky
- hide the long auto mode intro, for example with `skipAutoPermissionPrompt` (not tried)
- check whether the missing host shell config (bash and zsh dotfiles) causes problems

Containment:

- a network allowlist. It would also close the host loopback and metadata exposure and limit what the agent can send out.
- snapshot `.git/config`, `.git/hooks`, `.claude/settings*.json` and `.mcp.json` at start and warn on change at exit
- a retention rule for session logs

Other:

- more mounts: sibling git repos, whole trees of repos
- issue trackers and wikis, through a proxy or an MCP server
- GitHub roadmap check: anything announced for downscoped tokens, a fine-grained PAT API or agent tokens
- check whether a GitHub-specific proxy already exists that filters git, REST and GraphQL by repo
- SELinux hosts, for example Fedora: mount labels, shared mounts need `:z` not `:Z`

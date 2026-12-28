# Roadmap

Ideas and follow-ups that are not done. The current behavior is in [spec/overview.md](spec/overview.md).

## Setup and sessions

- Guided setup on first start with `stillsuit init`
- Per-project profiles: a saved set of AWS profiles, rules, SSH hosts and dirs, picked at start
- Warn at exit when `.git/config`, `.git/hooks`, `.claude/settings*.json` or `.mcp.json` changed
- Delete old session logs automatically

## GitHub

- Read GitHub Actions logs and download artifacts with `gh`
- **Public** GitHub repos: clone and fetch without a rule
- A `delete` permission next to `read` and `write`, for deleting branches and tags
- `gh repo list OWNER` when a rule covers the whole owner

## Credentials

- Keep the Claude token on the host, with a proxy for `api.anthropic.com`

## Network

- Open egress for configured services automatically: Claude API, GitLab, SSH, AWS and TFC
- Stop DNS query names of blocked hosts from leaving the session, needs a g0efilter change

## MCP servers

- Tool filtering per server
- MCP logout command that revokes the token where the provider supports it

## Container

- Override for refused dirs, for example to work on a dotfiles repo

## mise

- Install `gh`, `glab`, the AWS CLI and maybe `claude` through mise, so downloads are verified and project version pins work
- Skip stillsuit itself when installing the global mise tools
- Drop risky options of global tools, such as `postinstall`
- Prune mise volumes automatically at start

## Image and supply chain

- Pin the base image by digest
- Pin the key or checksum of mise itself in the image build
- Automatic update PRs for all pinned dependencies, with Renovate or Dependabot

# Working on stillsuit

Guidelines for contributors and their coding agents.

## Writing

Everything committed is written for any reader and any contributor: code, comments, docs and commit messages.

Describe the project, not a personal setup. No host names, IP addresses, user names, company or vendor names. Say "upstream proxy".

## Rules

- Tests never contact real GitHub and never use a real token.
- mise is the single place for tools and tasks.
- An agent that develops stillsuit inside a stillsuit session runs in a Linux container. It cannot run all integration tests, and no macOS tests.
- If a change needs a macOS run and the macOS CI job on merge to `main` is not enough, ask the maintainer for a final macOS run. The same goes for Linux tests that cannot run in the container.
- If a feature needs direct access to a full Linux system, the agent asks for an ephemeral Linux VM.

## Docs

- `README.md`: the user guide. It covers every user-facing feature and changes together with the code.
- `docs/spec/`: behavior. What stillsuit should do: observable behavior, rules, accepted risks and rejected ideas. Not a copy of the code. It changes together with the code. `overview.md` first, then `cli.md`, `current-repo.md`, `control.md`, `github-proxy.md`, `gitlab.md`, `mcp.md`, `ssh.md`, `credentials.md`, `tfc.md`, `image.md`, `container.md` and `session.md`.
- `docs/architecture.md`: components, main flows, trust boundaries, code structure and import rules.
- `docs/testing.md`: build and test commands, test levels, real service checks.
- `docs/roadmap.md`: follow-ups.

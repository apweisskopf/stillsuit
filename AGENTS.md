# Working on stillsuit

Guidelines for contributors and their coding agents.

## Writing

Everything committed is written for any reader and any contributor: code, comments, docs and commit messages.

Describe the project, not a personal setup. No host names, IP addresses, user names, company or vendor names. No details of a real environment either, such as server versions, instance layout or account counts. Say what was tested, not where.

## Rules

- Tests never contact real GitHub and never use a real token.
- mise is the single place for tools and tasks.
- An agent that develops stillsuit inside a stillsuit session runs in a Linux container. It cannot run all integration tests, and no macOS tests.
- If a feature or a test needs a full Linux system, the agent asks for an ephemeral Linux VM at the start of the task. It runs the tests there itself, before it calls the work done.
- If a change needs a macOS run and the macOS CI job on merge to `main` is not enough, ask the maintainer for a final macOS run.

## Versions and releases

Semver on 0.x:

- middle number: something breaks, the user must change config, flags or habits
- last number: everything else, features included

Release text: one intro sentence, then these sections. Leave out empty ones.

```
## Breaking

## New

## Fixed
```

To release, when the maintainer asks for it:

1. Pick the version and draft the release text from the commits since the last tag.
2. Show both to the maintainer and wait for the OK.
3. Run `gh release create vX.Y.Z --target main --title vX.Y.Z --notes-file FILE`. This creates the tag and the release.
4. The tag starts `release.yml`, which builds the binaries and uploads them to the release. Check that it passes.

## Docs

- `README.md`: the user guide. It covers every user-facing feature and changes together with the code.
- `docs/spec/`: behavior. What stillsuit should do: observable behavior, rules, accepted risks and rejected ideas. Not a copy of the code. It changes together with the code. `overview.md` first, then `cli.md`, `current-repo.md`, `control.md`, `github-proxy.md`, `egress.md`, `gitlab.md`, `mcp.md`, `ssh.md`, `credentials.md`, `tfc.md`, `image.md`, `container.md` and `session.md`.
- `docs/architecture.md`: components, main flows, trust boundaries, code structure and import rules.
- `docs/testing.md`: test rules, test levels, how to run them, known gaps, dependency updates, real service checks. It does not repeat `mise.toml`, the workflows, the scripts or the test code. Reasons for a detail go in a comment next to it.
- `docs/roadmap.md`: follow-ups.

Describe each behavior in one spec file. The other specs and `docs/architecture.md` may summarize it in one sentence and link to it. Details, limits and exact messages stay in the owning file. When you change a behavior, replace longer copies you find with a link.

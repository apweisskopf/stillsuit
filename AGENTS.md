# Working on stillsuit

Guidelines for contributors and their coding agents.

## How work runs

A coordinator agent runs the work. It talks to the maintainer and hands the actual work to sub agents.

Larger changes go through these steps:

1. Spec. A sub agent describes the behavior in `docs/spec/`.
2. Spec review. A fresh sub agent checks the spec for gaps and conflicts. Open questions go to the maintainer.
3. Implement. The coordinator splits the work into packages. Each sub agent works on its own branch in its own git worktree and commits there. The coordinator squashes each package into one commit on the feature branch and removes the worktree.
4. Code review. After each merge, a fresh sub agent reviews the package against the spec.
5. Fix and check. Fixes go through the same review again.

All work happens in git worktrees under `.claude/worktrees/`, which git ignores. The main checkout stays on `main`. The coordinator creates the feature branch in its own worktree before the spec step.

Small fixes skip steps 1 and 2. They still get a review.

A feature ships as one PR: spec, code and fixes. Review fixes go into the commit of their package, so the PR has one clean commit per step.

- The coordinator keeps its own context small. Sub agents do the reading and report back briefly.
- Use a strong model for judgement calls, for example security rules, spec review and triage. A faster model is fine for the rest.
- Agents decide minor points themselves. Real decisions go to the maintainer, one question at a time, short.
- Review notes are scratch. Keep them out of git.

## Spec

`docs/spec/` describes what stillsuit should do: observable behavior, rules, accepted risks and rejected ideas. It is not a copy of the code.

- A behavior change updates the spec in the same commit.
- Reviews check the code against the spec, not against itself.
- Rejected ideas stay out. Do not propose them again.

## Writing

Everything committed is written for any reader and any contributor: code, comments, docs and commit messages.

Describe the project, not a personal setup. No host names, IP addresses, user names, company or vendor names. Say "upstream proxy".

## Rules

- Tests never contact real GitHub and never use a real token.
- mise is the single place for tools and tasks.
- Test platform-specific changes on that platform, macOS and Linux.

## Docs

- `docs/spec/`: behavior. `overview.md` first, then `cli.md`, `current-repo.md`, `control.md`, `github-proxy.md`, `gitlab.md`, `ssh.md`, `credentials.md`, `image.md`, `container.md` and `session.md`.
- `docs/architecture.md`: components, main flows, trust boundaries, code structure and import rules.
- `docs/testing.md`: build and test commands, test levels, manual checklist.
- `docs/roadmap.md`: follow-ups.

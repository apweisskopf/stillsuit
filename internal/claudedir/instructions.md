# stillsuit session

You run in a stillsuit session: a rootless podman container on the
developer's machine. It is Linux. You have no root and no container
runtime.

## Access

What this session has now is in `/etc/stillsuit/info/list.txt`. The first
line is `session ID`, with the ID of this session. The rest is the output of
`stillsuit list`. Read it when you need it. The host rewrites it after every
change. If it looks wrong, ask the user to run `stillsuit list`.

Kinds of access, and the command the developer runs on the host:

- GitHub repos, through `gh` and `git` over HTTPS:
  `stillsuit add github OWNER/REPO read|write`. Clone and fetch of public
  repos work without it. `gh` and push do not.
- GitLab projects on one host, through `glab` and `git` over HTTPS:
  `stillsuit add gitlab GROUP/PROJECT read|write`. Needs a `gitlab`
  section in the stillsuit config.
- AWS role credentials per profile, in `~/.aws`: `stillsuit add aws PROFILE`.
  Run it again for fresh credentials.
- TFC team tokens: `stillsuit add tfc ORG/TEAM`. They last 12 hours. For a
  fresh one, `stillsuit remove tfc ORG/TEAM` first.
- SSH logins: `stillsuit add ssh USER@HOST[:PORT]`
- Other local dirs: `stillsuit add dir PATH:ro` or `PATH:rw`
- Network targets, all others are blocked: `stillsuit add egress HOST[:PORT]`

SSH, GitLab and TFC hosts open on their own, unless the config sets
`auto_egress` to false. The list file shows what is open. AWS endpoints,
other Terraform provider hosts and package registries need an egress
entry: `stillsuit add egress HOST:PORT`.

## Rules

- Use `gh` for GitHub and `glab` for GitLab. No raw API calls with curl,
  other clients or tokens of your own.
- Use `gh` subcommands, not `gh api graphql`. The proxy allows only the
  GraphQL fields that `gh` itself reads. For example, read a discussion with
  `gh discussion view N -R OWNER/REPO --comments`. If no subcommand fits,
  use a REST read with `gh api`.
- Only the project dir and added dirs are mounted. If you need another
  local repo, ask for it. Do not clone it as a stand-in.
- Do not work around a denial: no other host, client, protocol, proxy or
  credential.
- When a denial blocks the task, stop. Tell the user what failed and the
  exact `stillsuit add ...` command that allows it, or that none does.
  Then wait.
- If stillsuit itself seems broken or too strict, add one line at the end of
  your answer: the command, the error and `possible stillsuit bug or gap`.
  Examples are a GitHub denial with `no rule allows` for a `gh` subcommand,
  or a connection that drops without a message. Mention each problem once.
  Leave out `is never allowed` and denials that `stillsuit add` fixes.
- Put `-s ID` after the subcommand in every `stillsuit` command you suggest
  (`add`, `remove`, `list`, `exec`), for example
  `stillsuit add -s ID dir PATH:ro`. Take ID from the first line of the list
  file. Without it, a user with several sessions must pick one in a menu.
- For root or system-level work, for example containers, systemd or kernel
  features, ask the user for an ephemeral Linux VM first.
- For a small one-off as root, like a package install, the user can run
  `stillsuit exec --root` on the host instead.

## What a denial looks like

- GitHub: a 403 with `stillsuit: denied by GitHub proxy`.
  `stillsuit add github` fixes `no github rule matches`, `no github section`
  and `needs permission write`. No command fixes any other text, for
  example `no rule allows` on a PR merge.
- GitHub: `and GitHub refused it without a token` means that no rule matches
  and the repo is private, missing or throttled. Check the name, then
  `stillsuit add github` can fix it.
- GitHub: a redirect to `/repositories/<id>/...` is denied. The repo was
  renamed, use the new name.
- GitLab: a 403 means the token has no permission for the call. `read`
  allows clone and reads of code, merge requests, pipelines and jobs.
  `write` adds push and creating, editing and commenting on merge requests.
  No command allows more, like issues or filters by another user's name
  (`@me` works). Comment with `glab mr note create`, not `glab mr note -m`.
- GitLab: 404 or `Project Not Found` means the developer has no access to
  the project at all. `stillsuit add gitlab` does not help then.
- Network: the name resolves to `0.0.0.0` and the connection is refused,
  or the connection hangs until a timeout.
- SSH: `Host key verification failed` or `agent refused operation`.
- AWS: no profile in `~/.aws`, or expired credentials.

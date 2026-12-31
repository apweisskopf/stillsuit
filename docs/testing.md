# Testing

Tests check the behavior in [spec/](spec/overview.md). This file covers the build, the test levels, what each level needs and the real service checks.

## Build and test

`mise tasks` lists all build and test tasks. `mise.toml` defines them.

Plain `go build ./...`, `go vet ./...` and `go test ./...` work too. On macOS a plain build has no embedded helper, so `add dir` and `remove dir` fail there until `mise run build-helper` has run.

Rules:

- Automated tests use a fake GitHub and a fake GitLab, never the real ones and never a real token for them. Real GitHub checks are manual only. They never run in CI or in `go test`.
- Tests that need podman, network or real credentials use the build tag `integration`.
- Do not fake a check that needs a person or special hardware (a browser approval, real AWS profiles, a Linux host). List it in [Real service checks](#real-service-checks).
- This file does not list test cases, the tests do that.

## Levels

| Level | Command | Needs |
| --- | --- | --- |
| Unit | `mise run test` | nothing |
| Integration | `mise run test-integration` | rootless podman, `git`, `gh` and `curl` on the host, network for the image build |
| e2e-check | `mise run e2e-check` | a running session in this dir |
| real-github-check | `STILLSUIT_REAL_GITHUB=1 mise run real-github-check` | no running session in this dir, a GitHub login, a Claude token file, a person to run it |

### Unit

Proves the logic of stillsuit. External programs and services are faked, only `git` is real.

Gaps:

- Unit tests check only the text of the start script. The integration test `TestSSHRelay` tests its behavior.
- The real `open` of the MCP login on macOS is not run.

### Integration

Proves what needs a real container: the image, the mounts, the network paths, the egress filter, the mise volume and whole sessions. GitHub, GitLab, MCP and SSH hosts are fakes here too. The tests do not touch the config, images or mise volumes of a real run.

Run them on the host, not in a stillsuit session. The `internal/ghproxy` tests refuse to run in a session, because `gh` would reach the real GitHub there.

Which task to run:

- Pull requests run `mise run test-integration-fast`. It skips `TestProxyCATrust`, which builds a second image.
- When a change touches the CA or proxy CA code, run the full `mise run test-integration`. CI runs it only on push to `main`, so a break shows only after the merge.
- The test images stay after a run and keep their versions of gh, Claude Code, mise and glab. Run `mise run test-clean` to get new versions or to remove old test images.
- Do not run the first run after `mise run test-clean` from two worktrees at the same time. Both create the test CAs and the image at once and can fail.

Optional variables:

- `STILLSUIT_TEST_PROXY_CA_FILE`: the absolute path of the proxy CA PEM file. Needed behind a TLS-inspecting upstream proxy. Use the same file as `proxy_ca_file` of a real run.
- `STILLSUIT_TEST_CA_DIR`: an absolute path for the test CAs, in place of the user cache dir
- `STILLSUIT_TEST_CLAUDE_TOKEN`: a token from `claude setup-token`. Without it the real Claude start test skips.
- `STILLSUIT_TEST_AWS_PROFILE`: a real profile name. Without it the real AWS test skips.
- `STILLSUIT_TEST_DUMP=1`: print the screen of the Claude start test

Gaps:

- The egress holder and bypass tests run on Linux only and need pasta. The `egress` session test also runs on macOS.
- The dir mount helper tests run on Linux only. Changing dirs in a running session needs Linux 6.8 or later.
- CI runs no integration tests on macOS.
- A real tool download by mise is not tested.
- The session tests run a shell script in place of claude, so the argv of claude is checked only in unit tests.
- On macOS, `gh` on the host ignores `SSL_CERT_FILE`, so the `gh` test against the proxy on the host skips. `TestSessionIntegration` tests `gh` in the container.

### e2e-check

Checks a real session from inside. Start `stillsuit` in the repo, then run the task from a second terminal. The inputs are in the header of `scripts/e2e-check.sh`.

### real-github-check

Checks the real `gh` and `git` against real GitHub, with a `read` and a `write` rule. It changes nothing on GitHub. Run it by hand on the host. The header of `scripts/real-github-check.sh` has the preparation, the inputs and how to read the session logs after the run.

## Dependency updates

Renovate bundles all updates into one PR, majors included. `renovate.json` has the rules. There are two ways to run it:

| | Scheduled | Manual |
| --- | --- | --- |
| Start | the `renovate` workflow, once a week | `mise run renovate` on the host, not in a stillsuit session |
| Login | the token of the workflow | your `gh` login, needs the `workflow` scope |
| Updates | Go modules, mise tools, g0efilter | the same, plus GitHub Actions |

- Renovate waits until a release is 3 days old. Bump an urgent fix by hand.
- The token of a workflow cannot change workflow files, so the scheduled run leaves out GitHub Actions.
- Each way has its own branch, so two PRs with the same updates can be open. Merge the manual one, it has more.
- The scheduled run needs the repo setting "Allow GitHub Actions to create and approve pull requests".
- `mise run renovate-preview` lists the updates for the working directory. It changes nothing.
- `mise run renovate` asks before it starts, because it changes branches and PRs. It reads `renovate.json` from `main`. Without one it stops.
- The base image has no digest and gets no updates here, see [spec/image.md](spec/image.md#tag-and-rebuild).

## Real service checks

Checks against real services that the automated tests replace with fakes. They show where the tests do not reach a real service. Nobody runs them routinely. Ask the maintainer for a check when a change touches it. Put new facts into the spec. Every check that needs the network in the session needs the hosts without an [automatic entry](spec/egress.md#automatic-entries) on the `egress` list, or `"egress": ["*"]`.

### Real Claude

- e2e-check in a real session. In a project dir run `stillsuit`, then `mise run e2e-check` from a second terminal in the same dir. For AWS set `E2E_AWS_PROFILES="<p1> <p2>"` and start `stillsuit --aws-profile <p1> --aws-profile <p2>`. Pass: no FAIL. Have a `~/.claude/settings.json` on the host, or the check that replaces it in the session is skipped.
- Claude starts with no prompts, in auto mode, with a real token. Run `stillsuit`. Pass: the first screen is the prompt box with no login, trust or permission dialog, no auto mode intro, and the mode line says auto. Also run `stillsuit -- -p "..."` and `stillsuit -- --resume`. Fail: any dialog before the prompt box.
- `--resume`, host to container. In a project dir run `claude`, say something, exit. Run `stillsuit -- --resume` and pick that session. Pass: the earlier turns show.
- `--resume`, container to host. Run `stillsuit`, say something, exit. Run `claude --resume` on the host and pick that session.
- Resume in a symlinked project dir. Make a symlink to a project dir. Run `claude` in the symlink on the host, say something, exit. Run `stillsuit -- --resume` in the symlink. Pass: the earlier turns show.
- First-run token flow. Move `~/.config/stillsuit/claude-token` away and run `stillsuit`. Approve in the browser and paste the token. Pass: the file has mode 0600 and a creation date, and the session starts with no prompt. Also check that the paste step is readable when `claude setup-token` draws a TUI (the token may scroll away or wrap over lines).
- Plugins. Put a minimal plugin into `~/.claude/plugins/` on the host. Run `stillsuit`. Pass: Claude Code starts and the plugin loads. If it fails, mount a copy or an overlay in the session dir instead.
- Shift-enter and copy in tmux. Use tmux 3.2 or later with the config from the README tmux section, start `stillsuit` in a tmux pane and run `echo $TERM_PROGRAM` in `stillsuit exec`. Pass: it prints `tmux`. In claude, shift-enter inserts a newline and does not send the prompt. Select text in claude with the mouse. Pass: the text is in the system clipboard.
- Session instructions. Run `stillsuit` and ask the agent to quote what it knows about its session. Pass: it names the `stillsuit add` commands and `/etc/stillsuit/info/list.txt`, and a `stillsuit add` it suggests carries `-s` with the ID from that file. Run `/compact`, then ask again. Pass: same answer. Also check the host `CLAUDE.md` is still loaded. Repeat on each new Claude Code version, since managed `claudeMd` content after `/compact` is not documented.
- Real Claude start test. Run `STILLSUIT_TEST_CLAUDE_TOKEN=<token from claude setup-token> go test -tags integration -run TestClaudeStartsWithoutPrompts -v ./internal/claudedir/`. Add `STILLSUIT_TEST_DUMP=1` to see the screen. Record the Claude Code version here and in [spec/container.md](spec/container.md), since the `~/.claude.json` keys are undocumented.

### Real AWS

- Expired SSO. Run `aws sso logout`, then `stillsuit --aws-profile <p>`. Pass: `aws sso login` starts once, the session starts, and `aws sts get-caller-identity --profile <p>` works. If no login starts, record the stderr text of `aws configure export-credentials`, since the matcher uses fixed phrases that the AWS CLI may change.
- `add aws` refresh seen by `aws sts` in the container without restart. Start `stillsuit` with no AWS profile. In the session, `aws sts get-caller-identity` fails. Run `stillsuit add aws <p1>` from a second terminal. Pass for each item:
  - `aws sts get-caller-identity` works in the same session, with and without `--profile <p1>`.
  - `stillsuit add aws <p1>` again prints `Refreshed aws <p1>`, `stillsuit list aws` shows the new expiry, and the call still works.
  - `stillsuit add aws <p2>`: the call without `--profile` fails, with `--profile <p2>` it works.
  - `stillsuit remove aws <p2>`: the call without `--profile` works again, with `--profile <p2>` it fails.
  - Run `aws sso logout` on the host, then `stillsuit add aws <p1>` in a terminal: `aws sso login` starts once and the add works. With `</dev/null` it exits 1 and no login starts.
  - The session log has the `add aws` and `remove aws` lines and none of the keys or tokens. Compare on the host with `grep -c`, never inside the container.
- Real AWS profile test. Run `STILLSUIT_TEST_AWS_PROFILE=<name> go test -tags integration ./internal/awscreds`. It runs `aws sts get-caller-identity` with only the written files and `HOME` pointed at an empty dir.

### Real upstream proxy

- Upstream proxy. Set `HTTPS_PROXY` to a proxy on `localhost`, then to a proxy with TLS inspection (with `proxy_ca_file`). Each time run the e2e-check and the Claude start check above, plus `curl https://example.com` in the session. Pass: all three work. For the `localhost` proxy, a failure is a FAIL. Record the error text and update [spec/container.md](spec/container.md). For the inspection proxy, `claude`, `gh`, `glab`, `git`, `curl`, `aws` and the image build must all trust the proxy CA. Also run these in the session. Each must connect without a certificate error. An HTTP error such as 403 is fine:
  - `aws sts get-caller-identity` or any other `aws` call. The AWS CLI uses `AWS_CA_BUNDLE`.
  - `node -e "fetch('https://example.com').then(r => console.log(r.status))"`, with node from `mise use node`. Node uses `NODE_EXTRA_CA_CERTS`.
  - `echo requests | uv pip compile -`, with uv from `mise use uv`. uv uses `SSL_CERT_FILE`.
  - `python3 -c "import urllib.request; print(urllib.request.urlopen('https://example.com').status)"`, with python from `mise use python`. Python uses `SSL_CERT_FILE`.
- Image build behind an upstream proxy. Remove the image (`podman rmi`), then run `stillsuit`. Pass: the build finishes. Run `stillsuit --rebuild-image`, then `stillsuit --rebuild-all`. Pass: each build finishes. In the `--rebuild-image` output, the refresh step runs again and no later step shows "Using cache". A plain `stillsuit` after that prints no build output. Also build once with a fake `HTTPS_PROXY` that has a password, for example `http://user:secret@proxy.example:3128`. Pass: `podman history --no-trunc <image>` does not show `secret`.

### Egress filter

The integration tests cover the filter and the bypass cases. No automated test covers:

- A real DNS name through the filter. List a public host. Pass: it opens, and an unlisted name fails at once.

### Real MCP server

- The Atlassian MCP server, `https://mcp.atlassian.com/v2/mcp`, with a test account. Set `mcp_servers` to `[{"name": "atlassian", "url": "https://mcp.atlassian.com/v2/mcp"}]`.
- Login: `stillsuit login mcp atlassian` opens the consent page and ends with exit 0. Pass: the token file exists with mode 0600. Try the consent choices: untick a scope and check that the agent cannot use it.
- Session: start `stillsuit`. Pass: stderr says `MCP servers: atlassian` and `/mcp` in claude lists `atlassian` as connected. A tool call, for example listing the visible resources, returns data.
- Refresh: set `expires_at` in the token file to a time in the past and start a session. Pass: the log has `mcp: refresh atlassian ok`, the file has a new `expires_at` and a tool call works. Repeat with the session open for longer than the token lifetime.
- Logged out: delete the token file and start. Pass: stderr says `has no valid login` and the session starts without the server.
- Record what differs, for example a rotated refresh token or an unexpected consent step, in the spec.

### Real SSH host

- SSH to a real host. Set one `ssh_hosts` entry for a test host you control. Pass: `ssh <user>@<host> true` works in the session, with a plain key in `~/.ssh/known_hosts` and with only an `@cert-authority` line for a host with a `HostCertificate`. If it fails, record `ssh -G <user>@<host> | grep -i knownhostsfile`, `getent passwd $(id -u)` and `ls -ln /etc/stillsuit/ssh /etc/ssh/ssh_config.d` in the session.

### Real GitLab

Against a throwaway GitLab 19.2 or later with a test user. Run on macOS and on Linux.

- `glab auth login` with the token in the config file, then with `--use-keyring`. Pass: `stillsuit` gets the host token both ways. With a locked keyring the preflight fails with one clear line.
- A session with a `read` rule and a `write` rule. Pass: clone of both works, push to the `write` project works, push to the `read` project fails with 403, a project with no rule fails.
- `glab` reads, with `-R group/project` outside a clone. Pass: reads of projects, merge requests, pipelines and jobs work on a `read` and a `write` project.
- `glab mr create`, `glab mr update` and `glab mr note create`. Pass: they work on the `write` project and get 403 on the `read` project.
- A project with no rule and a project the developer cannot reach. Pass: any `glab` call on the first gets 403, on the second 404 "Project Not Found".
- `glab mr view --comments` and `glab mr note -m`. Pass: the first works, the second gets 403.
- `--assignee @me` and `--assignee <name>`. Pass: `@me` works, a name gets 403. The same for `--reviewer`.
- Issue commands, for example `glab issue list`. Pass: 403.
- `glab mr create` without `--target-branch` on GitLab CE. Pass: a warning, and the default branch is the target.
- The token goes only to the configured host. Run `glab` against another host, for example with `GITLAB_REPO` or `-R` naming it. Pass: the session token is not sent to that host.
- A clone whose git remote points at another host. Pass: `glab` refuses. Outside a clone, `-R group/project` works.
- A host under a context root, for example `"host": "gitlab.example.com/git"`. Pass: the mint, `git ls-remote`, a push and `glab mr list -R group/project` work. The session token goes only to URLs under `https://gitlab.example.com/git/`. `git@gitlab.example.com:group/project.git` is rewritten to the HTTPS form under the root.
- `glab auth status`. Pass: it says the host is not authenticated, and other commands work.
- `glab api graphql` with a query for a project with access and one without. Pass: the first works, the second returns `null`.
- The token is not in the agent env. Pass: `env` in the session has no `GITLAB_TOKEN`, and `glab` still works.
- A call with `glab` after the revoke or the expiry. Pass: 401.
- SSH remotes `git@<host>:` and `ssh://git@<host>/` work through HTTPS.
- A private CA in `proxy_ca_file`. Pass: the mint, git and `glab` in the session trust the host.
- Exit. Pass: the token shows as revoked in the GitLab token list and the record is gone.
- `kill -9` during a session, then start again. Pass: the old token is revoked and its record gone.
- Ctrl-C during the mint, for example with a slow network. Pass: no active `stillsuit-<session id>` token is left after the next start.
- An OAuth login of `glab`, with a session longer than 2 hours. Pass: the revoke at exit succeeds after the new `glab` read, and the record is gone.

### Real TFC

Against a TFC org with a test team that allows member token management, and a test user in it.

- `terraform login` on the host. Pass: the account check passes and gives the username.
- Mint for the test team. Pass: the token shows in the team token list with the description `stillsuit <username> <session id>` and an expiry 12 hours ahead, or earlier under an org token policy.
- `TF_CLI_CONFIG_FILE=<team file> terraform plan` in a workspace of the team. Pass: it works. In a workspace the team cannot reach, it fails.
- Delete. Pass: the token is gone from the team token list. A second delete counts as deleted (404).
- A team the user is not a member of, and a team without member token management. Pass: the 403 error with the "Allow member token management" hint.
- A team or org token in `credentials.tfrc.json`. Pass: the "not a user token" error.
- Record in the spec what differs, for example a 401 text, the case of `filter[names]` or a limit on the description.

### Real GitHub

Run `scripts/real-github-check.sh` from the host on macOS and on Linux, see the level above.

- Run the script on macOS. The script has not run against real GitHub yet.
- Check that `gh api graphql --input` sets a `Content-Type`. If it does not, the proxy returns 403 because it requires `application/json`. That is a FAIL of the rule. Record the header gh sent and fix the rules.
- Capture the real queries of `gh pr view` and `gh pr list`, and of `gh issue view` and `gh repo view` if the agent needs them, for example from the session log or a local logging proxy. Add them to the rules tests (`TestCheck`). The current `gh pr view` test query is not captured from a real run, so it may differ from what gh sends.
- Check the query string and path form that real git clients send through the proxy (`git clone`). The rule denies any extra query key.
- Clone a public repo and a private repo, both without a rule. Pass: the public one works, the private one fails with `and GitHub refused it without a token`.

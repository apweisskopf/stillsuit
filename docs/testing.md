# Testing

Tests check the behavior in [spec/](spec/overview.md). This file lists the build and test commands, the test levels and the real service checks.

## Build and test

`mise.toml` lists the tools and all tasks. Run `mise tasks` to see them.

```
mise run build-helper       # cross-compiles the Linux dir mount helper into internal/dirmount/helpers/, for the macOS binary to embed
mise run build              # writes bin/stillsuit, runs build-helper first
mise run vet                # go vet, also with -tags integration, runs build-helper first
mise run lint-workflows     # zizmor --pedantic on .github/workflows
mise run test               # go test ./..., runs build-helper first
mise run test-integration   # all integration tests (needs podman)
mise run test-integration-fast  # the same without TestProxyCATrust
mise run test-clean         # removes the test images, the test CAs and the Go test cache of the user
mise run e2e-check          # runs scripts/e2e-check.sh in the live session of this dir
STILLSUIT_REAL_GITHUB=1 mise run real-github-check  # manual, starts its own sessions, contacts real GitHub
```

Plain `go build ./...`, `go vet ./...` and `go test ./...` work too. On macOS a plain build has no embedded helper, so `add dir` and `remove dir` fail there until `mise run build-helper` has run.

The e2e-check script runs inside a session. Start `stillsuit` in the repo, then run the task from a second terminal. `scripts/in-session.sh` finds the session container and runs the script there. The real-github-check script starts its own sessions, see below.

Rules:

- Automated tests use a fake GitHub on the host. Real GitHub checks are manual only. They never run in CI or in `go test`.
- Tests that need podman, network or real credentials use the build tag `integration`.
- Do not fake a check that needs a person or special hardware (a browser approval, real AWS profiles, a Linux host). List it in [Real service checks](#real-service-checks).
- This file does not list test cases, the tests do that.

## Levels

| Level | Command | Needs |
| --- | --- | --- |
| Unit | `mise run test` | nothing |
| Integration | `mise run test-integration` | podman, `git`, `gh` and `curl` on the host, network for the image build |
| e2e-check | `mise run e2e-check` | a running session in this dir |
| real-github-check | `STILLSUIT_REAL_GITHUB=1 mise run real-github-check` | no running session in this dir, a GitHub login, a Claude token file, a person to run it |

### Unit

`go test ./...`. No podman, no network, no real credentials. It proves the logic of stillsuit: parsing, rules, start and stop order, and the calls it makes to other programs and services.

Externals are faked:

- a fake `podman`, `aws`, `gh`, `glab` or `ssh` on `PATH`, or an unexported hook
- fake servers in the test for GitHub, GitLab, TFC, MCP and OAuth
- temp homes, generated keys and injected clocks

`git` is the real one, isolated from the config of the user. Gaps:

- The start script runs only in the image and hardcodes paths there. Unit tests check only its text. The integration test `TestSSHRelay` in `internal/image` tests its behavior.
- The real `open` of the MCP login on macOS is not run.

For GitLab see [GitLab tests](#gitlab-tests).

### Integration

This level proves what needs a real container: the image, the mounts, the network paths, the egress filter, the mise volume and whole sessions with git, `gh`, SSH and MCP. GitHub, GitLab and MCP are fakes here too. SSH tests use local sshd containers and a fake host agent. A hook answers `ssh -G`, the real one never runs.

`mise run test-integration` runs `go test -p 1 -timeout 30m -tags integration` on the packages that have a `_test.go` file with the `integration` build tag. It fails if it finds none. Needs podman. It builds the image, so it needs network access for the base image and the package repos. Behind a TLS-inspecting upstream proxy, export `STILLSUIT_TEST_PROXY_CA_FILE` with the absolute path of the PEM file, the same file as `proxy_ca_file` of a real run. The tests never read the config file of the user. Packages run one at a time. On a cold cache the first package builds the full image, so the default `go test` timeout of 10 minutes per package is too short. The task sets 30 minutes. The tests build the image as `stillsuit-test:<hash>` and run the session start with the image cleanup off, see [spec/image.md](spec/image.md#old-images). So they never replace or remove an image of a real run.

Tests never touch a real mise volume or a real lock or stamp file. Their volumes use the prefix `stillsuit-test-mise-` and the label `stillsuit-test.mise.project`, and their lock and stamp files live in a state dir of the test. Prune in tests sees only these volumes, and its stale rule looks at `stillsuit-test:` images. See [spec/container.md](spec/container.md#mise-volume).

All packages share one test image, see `image.TestImage`:

- It has the proxy CA from `STILLSUIT_TEST_PROXY_CA_FILE`. Without the var it has none.
- The test CAs live in `stillsuit-test/ca` in the user cache dir, or in the dir that `STILLSUIT_TEST_CA_DIR` sets. That dir must be an absolute path. It holds the stillsuit CA of all test images and a fixed test proxy CA. So every package and every later run gets the same tag. The first package that needs the image builds it.
- `TestProxyCATrust` builds a second image with the test proxy CA, plus the proxy CA from `STILLSUIT_TEST_PROXY_CA_FILE` if set. The CAs are fixed, so the next run reuses this image too. Pull requests run `test-integration-fast`, which skips this test because it builds a second image. Push to `main` runs it, so a break in it shows only after the merge. When a change touches the CA or proxy CA code, run the full `mise run test-integration`.
- The tag is a hash of the embedded files and the CAs. A change to the Containerfile or another image file gives a new tag and a new build.
- The images stay after the run. Nothing in the tests removes them, so a run never removes an image another run in another checkout still uses. Old test images stay until `mise run test-clean`.
- Test builds pass a fixed refresh value, so the refresh layer comes from the layer cache like the others. gh, Claude Code, mise and glab keep the versions of the first build. For new versions, run `mise run test-clean` before the run. The next run then builds the images from scratch, the refresh layer too. The task leaves the `stillsuit` images of a real run and all other images alone. It also runs `go clean -testcache`, which clears the Go test cache of the user for all projects.
- Do not run the first run after `mise run test-clean` from two worktrees at the same time. Both create the test CAs at once and can fail, and both can build the same tag, which leaves a `<none>` image behind.
- With a warm layer cache nothing is built.

No test sends a request or a token to the real GitHub. The GitHub side is a fake (`internal/ghproxy/fakegithub`): a TLS server on the host that serves a local bare repo and the API routes the tests need, and records every request. At the end of a test it checks that the proxy log and the fake agree on the allowed requests, that every request carried the fake token except clones and fetches logged with `token=none`, and that no write got through a read config.

Run the integration tests on the host. The `internal/ghproxy` integration tests refuse to run inside a stillsuit session: with `STILLSUIT_GITHUB_PROXY` set, the package fails before any test runs and says to run them on the host.

In a session the `gh` wrapper sets `HTTPS_PROXY` to the session proxy, which holds the real token, so `gh` would skip the test proxy and reach the real GitHub. The unit test `TestSessionGuard` checks the guard.

It needs rootless podman. `TestSessionIntegration` fails without it. Some tests need more and skip otherwise:

- The egress holder and bypass tests run on Linux only and need pasta. The `egress` session test also runs on macOS.
- The dir mount helper tests run on Linux only. Changing dirs in a running session needs Linux 6.8 or later.
- Tests that need a real token or profile need the variables below.

Gaps:

- A real tool download by mise is not tested.
- The session tests run a shell script in place of claude, so the argv of claude is checked only in unit tests.
- On macOS, `gh` on the host ignores `SSL_CERT_FILE`, so the `gh` test against the proxy on the host skips. `TestSessionIntegration` tests `gh` in the container.

Optional variables:

- `STILLSUIT_TEST_CLAUDE_TOKEN`: a token from `claude setup-token`
- `STILLSUIT_TEST_AWS_PROFILE`: a real profile name
- `STILLSUIT_TEST_DUMP=1`: print the screen of the Claude start test

### GitLab tests

No test contacts a real GitLab or uses a real token.

The spec pins every GitLab call and the credential helper to port 443. Unit tests run the fake GitLab on a random port and use a test-only dial override that sends the configured host to it. The host name stays the same, so SNI and the certificate check run as in a real call. Integration tests run the fake git server in a test container on the podman network of the session container, with the configured host name as network alias, listening on 443. This is the same setup as the sshd test containers.

### e2e-check

`scripts/e2e-check.sh` is a POSIX sh script that runs inside a session. `scripts/in-session.sh` finds the session container by its label and workdir. Set `STILLSUIT_CONTAINER` to pick a container by name or id. Variables that start with `E2E_`, `REAL_GH_` or `STILLSUIT_REAL_GITHUB` are passed in. Asking the agent to run `sh scripts/e2e-check.sh` works too.

It checks a real session from inside: no GitHub token or SSO data, the AWS files and profiles, the file protections and the Claude settings. It prints one PASS, FAIL or SKIP line per check and exits 1 on any FAIL. The only input is `E2E_AWS_PROFILES` (space separated, optional). The script does not contact GitHub.

### real-github-check

`scripts/real-github-check.sh` checks the real `gh` and `git` read path against real GitHub, and which writes the `read` and `write` rules let through. The developer runs it by hand from the project dir:

```
STILLSUIT_REAL_GITHUB=1 mise run real-github-check
```

It refuses to run without `STILLSUIT_REAL_GITHUB=1` and prints a warning that it contacts real GitHub. The mise task builds `bin/stillsuit` first and uses it. Run `stillsuit` once by hand in this dir before, so the Claude token file and the image exist and the dir is pinned.

Inputs:

- `REAL_GH_REPO`, optional. Default: the owner/repo of the origin remote (https, scp-style ssh and `ssh://` URLs). Exit 2 if there is no GitHub origin.
- `REAL_GH_PR`, optional. Default: the newest PR in any state. If there is none, the `gh pr view` case is skipped.
- `STILLSUIT_BIN`, optional. Default: `stillsuit` on `PATH`. The mise task sets it to `bin/stillsuit`.

The script runs from the host, not inside a session. It writes a temporary config with one rule for `REAL_GH_REPO` and no other rule, and starts a session for each mode with `stillsuit --config <temp file>`. It runs `stillsuit` under `script`, so claude gets a terminal, waits for the container, runs the cases of that mode in it through `scripts/in-session.sh`, and then ends the session with a hangup. The checkout gets no access beyond that rule. The start checks the pin of the project dir like any start. The read cases run with the `read` rule and again with the `write` rule.

The read cases must succeed. The write cases, and reads that reach past the repo, must be allowed or denied as the rules say. No write case changes anything on GitHub, even if the proxy lets it through. The cases are in the script.

The script prints one PASS, FAIL or SKIP line per case and exits 1 on any FAIL.

After the run, read the two session logs, the newest files in `~/.local/state/stillsuit/logs`:

- each read case that must succeed has `allow` lines and no `deny` line
- each case that must be denied has a `deny` line. `git push --dry-run` with the `write` rule is allowed and has none.
- a `deny` for a read case that must succeed is a rule bug. Fix the rules and add the captured query to the rules tests.

## CI

`.github/workflows/pr.yml` runs on every pull request and every push to `main`:

- `check`: vet, unit tests and build. On Linux for pull requests, on Linux and macOS for push to `main`. macOS minutes count 10x against the Actions quota.
- `lint workflows`: zizmor
- `integration`, on Linux: `mise run test-integration-fast` for pull requests, `mise run test-integration` for push to `main`. The fast task skips `TestProxyCATrust`, see [Integration](#integration).

The integration job:

- runs on a pinned runner label, `ubuntu-26.04`, not `ubuntu-latest`
- uses the podman of the runner image. Go and the other tools come through mise, like in the other jobs.
- has read-only repo permissions, no secret and no token. The tests use the fake GitHub and the fake GitLab. Tests that need a `STILLSUIT_TEST_*` variable skip.
- runs `podman info` as a smoke step before the tests, so a broken podman fails early with a clear message.
- sets `timeout-minutes: 60`. On a cold runner the tests build one full image for pull requests and two for push to `main`, see [Integration](#integration).

If the first run fails on the runner, add these steps before the tests, each only when needed:

- `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`, when AppArmor blocks the user namespace of rootless podman
- `sudo apt-get install -y passt`, when pasta is missing

The home dir on the runner:

- The integration tests use the real `os.UserHomeDir()`. On the runner `~/.claude` and `~/.config/stillsuit` do not exist.
- This needs no setup. The `internal/claudedir` tests build a fake home under the real one. The `internal/app` tests write their config to a temp dir and never read the config of the user, and the start creates `~/.claude/projects/<project>/memory` itself. With no host `settings.json`, the settings copy check is skipped.
- The runner is thrown away after the job, so what the tests leave in the home dir does not matter.

All Linux jobs run on `ubuntu-26.04`, also `check` and `lint workflows`. So CI uses one Linux image.

macOS is not covered by the integration job.

## Real service checks

Checks against real services that the automated tests replace with fakes. They show where the tests do not reach a real service. Nobody runs them routinely. Ask the maintainer for a check when a change touches it. Put new facts into the spec. Every check that needs the network in the session needs the hosts on the `egress` list, or `"egress": ["*"]`.

### Real Claude

- e2e-check in a real session. In a project dir run `stillsuit`, then `mise run e2e-check` from a second terminal in the same dir. For AWS set `E2E_AWS_PROFILES="<p1> <p2>"` and start `stillsuit --aws-profile <p1> --aws-profile <p2>`. Pass: no FAIL. Have a `~/.claude/settings.json` on the host, or the check that replaces it in the session is skipped.
- Claude starts with no prompts, in auto mode, with a real token. Run `stillsuit`. Pass: the first screen is the prompt box with no login, trust or permission dialog, no auto mode intro, and the mode line says auto. Also run `stillsuit -- -p "..."` and `stillsuit -- --resume`. Fail: any dialog before the prompt box.
- `--resume`, host to container. In a project dir run `claude`, say something, exit. Run `stillsuit -- --resume` and pick that session. Pass: the earlier turns show.
- `--resume`, container to host. Run `stillsuit`, say something, exit. Run `claude --resume` on the host and pick that session.
- Resume in a symlinked project dir. Make a symlink to a project dir. Run `claude` in the symlink on the host, say something, exit. Run `stillsuit -- --resume` in the symlink. Pass: the earlier turns show.
- First-run token flow. Move `~/.config/stillsuit/claude-token` away and run `stillsuit`. Approve in the browser and paste the token. Pass: the file has mode 0600 and a creation date, and the session starts with no prompt. Also check that the paste step is readable when `claude setup-token` draws a TUI (the token may scroll away or wrap over lines).
- Plugins. Put a minimal plugin into `~/.claude/plugins/` on the host. Run `stillsuit`. Pass: Claude Code starts and the plugin loads. If it fails, mount a copy or an overlay in the session dir instead.
- Shift-enter and copy in tmux. Use tmux 3.2 or later with the config from the README tmux section, start `stillsuit` in a tmux pane and run `echo $TERM_PROGRAM` in `stillsuit exec`. Pass: it prints `tmux`. In claude, shift-enter inserts a newline and does not send the prompt. Select text in claude with the mouse. Pass: the text is in the system clipboard.
- Session instructions. Run `stillsuit` and ask the agent to quote what it knows about its session. Pass: it names the `stillsuit add` commands and `/etc/stillsuit/info/list.txt`. Run `/compact`, then ask again. Pass: same answer. Also check the host `CLAUDE.md` is still loaded. Repeat on each new Claude Code version, since managed `claudeMd` content after `/compact` is not documented.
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

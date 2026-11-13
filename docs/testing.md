# Testing

Tests check the behavior in [spec/](spec/overview.md). This file lists the build and test commands, the test levels and the manual checklist.

## Build and test

`mise.toml` lists the tools and all tasks. Run `mise tasks` to see them.

```
mise run build-helper       # cross-compiles the Linux dir mount helper into internal/dirmount/helpers/, for the macOS binary to embed
mise run build              # writes bin/stillsuit, runs build-helper first
mise run vet                # go vet, also with -tags integration, runs build-helper first
mise run lint-workflows     # zizmor --pedantic on .github/workflows
mise run test               # go test ./..., runs build-helper first
mise run test-integration   # go test -p 1 -timeout 30m -tags integration ./... (needs podman)
mise run test-clean         # removes the test images, the test CAs and the Go test cache of the user
mise run e2e-check          # runs scripts/e2e-check.sh in the live session of this dir
STILLSUIT_REAL_GITHUB=1 mise run real-github-check  # manual, starts its own sessions, contacts real GitHub
```

Plain `go build ./...`, `go vet ./...` and `go test ./...` work too. On macOS a plain build has no embedded helper, so `add dir` and `remove dir` fail there until `mise run build-helper` has run.

The e2e-check script runs inside a session. Start `stillsuit` in the repo, then run the task from a second terminal. `scripts/in-session.sh` finds the session container and runs the script there. The real-github-check script starts its own sessions, see below.

Rules:

- Automated tests use a fake GitHub on the host. Real GitHub checks are manual only. They never run in CI or in `go test`.
- Tests that need podman, network or real credentials use the build tag `integration`.
- Do not fake a check that needs a person or special hardware (a browser approval, real AWS profiles, a Linux host). List it in the checklist below.

## Levels

| Level | Command | Needs |
| --- | --- | --- |
| Unit | `mise run test` | nothing |
| Integration | `mise run test-integration` | podman, network for the image build |
| e2e-check | `mise run e2e-check` | a running session in this dir |
| real-github-check | `STILLSUIT_REAL_GITHUB=1 mise run real-github-check` | no running session in this dir, a GitHub login, a Claude token file, a person to run it |
| Linux VM | the unit and integration commands on a Linux host | rootless podman with pasta |

### Unit

`go test ./...`. No podman, no network, no real credentials. External commands are replaced by fakes: a fake `podman`, `aws`, `gh` or `glab` on `PATH`, or an unexported hook. Covered areas:

- flag parsing (a bare word as first argument refused, also after stillsuit flags, flags and their values and anything after a bare `--` passed on), config loading, the project dir guard, added dir resolution and overlaps, the on-disk spelling of paths on a case-insensitive filesystem, preflight with the SSH host agent and known_hosts checks, the known_hosts files from a fake `ssh -G` (several files per value, a path split at a space, `none`, both values `none`, output without `userknownhostsfile`, output without `globalknownhostsfile`, a leading `~/` in a global file, a relative user path and a relative global path, a path inside the project dir or an added dir also through a symlink, a path inside the Claude project dir, the exact list of writable dirs, a path that is not a regular file and `/dev/null`, a missing user file with a usable global file, a missing global file, an unreadable file, which skips when run as root, keys from several files for one entry, a key in several files counted once, a path named by two entries read once, a file read only for another entry giving no keys, `@revoked` keys from the file of one entry applied to another, a failing and a hanging `ssh -G`, no `ssh` on `PATH`, the symlink walk (dangling links, chains, `..`, loops, a writable dir that does not exist yet), parallel `ssh -G` runs, the real runner's timeout and WaitDelay, the error line with `(missing)` marks), the start and stop order with failing steps, the current repo in the start (the pin check before the preflight and before any side effect, a changed remote or a failing pin write that ends the start with exit 1 and leaves no session dir, the pin write and its lines before the default grant lines, git missing or failing that gives a warning on stderr and in the log and no grant, grants for the proxy and the mint made from the one read of the remotes with levels, `no` left out, escaped remote names and a config rule that suppresses only the line, ignored remotes in the log without user and password, GitLab remotes only with a `gitlab` section, the real check against a temp repo with isolated git: first start, second start, a changed remote, all levels `no`, no git), the SSH steps in every session with `required` or `optional`, the agent check only with SSH hosts, signal exit codes
- CA creation, modes and leaf certificates
- GitHub rules (table tests with allowed and denied cases, GraphQL strictness) and the proxy (fake upstream). The gh fixtures in `internal/ghproxy/rules/testdata/gh/`: the GraphQL and REST requests that `gh` sends for common pr, issue, repo and search commands, rebuilt from the `gh` source of the version named in each file. Each passes with a `read` rule on its repo, or `write` for a mutation, and is denied for a repo outside the rules. Fields that reach other repos, added to these requests, are denied. The default grant: a matching rule wins also when it grants less, `read` and `write` like a rule, `no` like no remote, the repo without case, account-level reads and GraphQL queries with a default alone, the mutation pre-check and a node lookup to a default `write` repo, the deny text with the remote, `cfg=default` and `cfg=none`, an added rule that lowers a default
- the live GitHub rules, with the proxy and the fake upstream: a request on an open connection after `add github` and after `remove github`, the first rule in a session with no section that opens the account-level reads, a new rule at the front and at the end with `--last`, a rule with the same match replaced without case, a remove that takes every rule with the match also from the config, an unknown or bad match that changes nothing, deny messages and `cfg=<n>` with the numbers of the new list, the `github rules` log line after each change, the `fail` lines, removing the last rule that denies all except the default grants, default grants kept after every rule is removed, an added rule that lowers a default grant and its remove that brings the default back, the default grants copied at start, a long allowed request that runs to its end after a remove, a change after the session stopped that changes nothing, and the counts for `ps`, the default grants in the list result and the `N+D` count: a default only, rules plus a default, a rule that lowers a default, every level `no`, and the remove result of the last rule with and without a default
- the stop step and the sweep call `podman rm -f -v`. The image cleanup against a stub `podman`: old tags removed, the new tag kept, the replaced image of a rebuild removed by id, an image in use kept without a warning, another failure as a warning that does not fail the start, images of other names untouched. The start runs the cleanup only after a build, not when the tag existed. `image.Ensure` alone removes nothing. A start with the cleanup step injected off removes nothing
- the host side of `mise install`: the host sees a mise config for each file name in the list, not for a config in a parent dir or only in an added dir. Exit 123 is reported as a `mise install` failure only when the host saw a config. Without one, 123 passes through with no message. An exit above 128 is reported as a signal, not as a mise failure
- the host global mise files, with fake host dirs and a fake host env, never the real `~/.config/mise`: the host mise dir by each lookup rule, also when it does not exist, empty and relative values as unset, the order `config.toml`, `mise.toml`, `config.local.toml`, the lockfile name `mise.lock` or `mise.local.lock`, a symlinked host file read from its target with its lockfile next to the symlink, a symlinked lockfile copied from its target, a chain followed to the end, a broken symlink as missing, a loop that exits 1 and names the path at start and at `add dir`, no host file, no or an empty `[tools]` table without output, an unreadable file, a parse error and a `tools` key that is not a table with one warning that names the file and the line and holds no secret-like string from the broken line, the written `[tools]` table parsed back to the same tools (lists in order, table entries with options, a multi-line string, a quoted key), the lockfile copy only in `mise-install/` with the same bytes, an unreadable lockfile that exits 1, no files without global tools, a write failure that names the file, the modes 0700 and 0600, and the refused dirs: the host mise dir and the symlink target dirs as project dir, `--add-dir` and `add dir`, equal, inside and around, with no refused dir for a broken symlink or a link in the middle of a chain
- the mise volume step of the start, with a fake for the volume podman calls, a fake install step and the lock and stamp files in a temp dir: the step between the image check and the AWS files, the install args, the session by image ID with the volume, a new volume filled without a wipe, each wipe reason with its line, a current stamp without a wipe, a volume in use (warning, no install step, stamp unchanged, and exit 1 with `--rebuild-mise`), each exit code row (123, a mise code above 128, 125 and 127, a podman that does not start, the volume create, the volume remove of the wipe, the lock), the stamp written only after a successful install, Ctrl-C while waiting for the lock and during the install step (130, the install container removed), the lock released once the container runs and when `podman run` returns first, a failed later step that removes the install container, no volume, lock or install step without a mise config and without global tools (also after a warning for the host file), `--rebuild-mise` without one, and the volume prune after a build only, whose failure is a warning. With global tools, with fake host dirs under a fake home: a project dir without a mise config that gets the volume, the lock, the install step and the session mount, the install and session args with the read-only global dir and `MISE_CONFIG_DIR` and none without global tools, the files at the install step with the lockfile copy only in `mise-install/`, the hint line for `mise lock`, `mise lock -g` and both, `--rebuild-mise` with global tools only that wipes and refills, a change of the global tools that does not wipe, the warning on stderr and in the log, the log line with the file and the tool names and no values, the exit 123 message of the start install with global tools and no project config, an unreadable host lockfile that exits 1, and a text check that the start script runs `mise install` when `/etc/stillsuit/mise/config.toml` exists
- `stillsuit prune` in `cmd/stillsuit` with a fake for the podman calls: a volume whose project dir is gone removed with its stderr line, nothing on stdout, nothing to remove (exit 0, no output), a volume in use kept with its line, podman not usable and a failed removal (exit 1), Ctrl-C (130), each bad argument or flag (exit 2 with the usage), `-h`
- the start script runs only in the image. It hardcodes `/usr/bin/python3`, the relay path and `/tmp/stillsuit-ssh`. So the unit tests check only its text, and its behavior is tested in `TestSSHRelay`, see [Integration](#integration)
- the generated `podman run` and `podman build` args, the `HOME` volume mount with `U=true`, `MISE_TRUSTED_CONFIG_PATHS`, the SSH start script with `required` or `optional` in front of claude, exit code 122 reported as an SSH relay failure only with `required`, the mount order with added dirs, the `--add-dir` args for claude, the proxy env rewrite, the image tag
- the Claude dir mounts, project dir name, `claude.json` and managed settings
- the Claude token file and the AWS credential files, including refusal of long-lived profiles, empty files with no profile, no `AWS_PROFILE`, and the `[default]` section for 0, 1 and 2 profiles and a profile named `default`
- the AWS region: the order, with each profile in the `source_profile` chain resolved by the same steps and a cycle, the parser cases (comments, `[profile default]`, a header without `]`, duplicate keys, `:`), a leading `~/` in `AWS_CONFIG_FILE`, refused region values and the host env that never counts
- session dir, lock and sweep, the lock probe of a session dir
- the `aws` kind, with a stub `aws` on `PATH` and a real control channel: a refresh that replaces the section, the default after every add and remove (one to two, two to one, a profile named `default`), refused values (a line break, a control character or `[` in any value, a bad name, a missing key, token or expiry) that change nothing, a failed write of the second file that puts the first back, a stop before the write, a partial export failure that sends nothing, a bad name with exit 2 before any export, `aws` not on `PATH`, `aws sso login` only with a terminal, the `add aws` menu with `(refresh)`, `remove` of a profile the session lacks, `list aws` with `expired`, the region and `default`, names quoted in the log, and the log, `list` and stderr scanned for secrets
- the control channel, with a fake kind: the modes of the session dir, the socket and `session.json`, a wrong owner or mode refused by the command, a symlink in place of the socket, a denied peer through an injected uid check with its log line, requests one after another, the timeout that counts the wait for the turn, Ctrl-C while waiting, a version mismatch with its `fail` line, a stop during a request that finishes or undoes the change and then answers `ending`, an idle connection that does not hold up the stop, a record with no listener (starting) and with `stopping` (ending), a free lock with and without a socket file (not running), an over-long socket path (no control channel and a warning), no socket after the stop, `exec` only while the container runs, the session list newest first, and the record and control steps in the start and stop order
- the session commands in `cmd/stillsuit`, with a fake kind on a real control channel and a stub `podman` on `PATH`:
  - the grammar as a table: a reserved word only as the first argument, `-s` and `--session` with the `=` form, `--last` only with `add github` and `add gitlab` anywhere on the line, a bare `--` only for `exec` and nothing parsed after it, `init` (not available yet), an unknown kind, startup flags as unknown flags, `-h` before and after a bad flag
  - every exit code row: root, no running session, `-s` with none, an unknown id, a session that is not running, starting, ending, of another version or without a control channel, several sessions without a terminal, a value the session does not have, a failed `exec`, Ctrl-C before the send (130) and after it (130 with the unknown-result note)
  - session choice: an exact id over a prefix, an ambiguous prefix that lists the sessions, one session used and named on stderr
  - prompts with scripted stdin: one, none and several choices, a bad entry asked again, empty input and end of input (exit 1), Ctrl-C (cancel of the context), the kind menu (five kinds), the `remove` menu across kinds, and the same commands without a terminal (exit 2, also with one choice)
  - `ps`: the columns, newest first, `~` for the home dir, `-` for a kind without a count, every state (`no answer`, `other version`, `starting`, `ending`, `no control`) without widening the columns, the sessions asked in parallel, no running session, a dead session left out
  - `list` with `none` and the kind filter
  - `add github`, `remove github` and `list github` with a fake github kind: the values and `--last` anywhere on the line, a missing match or permission set without a terminal (exit 2, nothing sent), the match prompt and the permission menu, a bad match or permission set (exit 2), the remove menu of the rules, the list with its numbers and sources, `none` and `no github section`, default lines with `-` in place of the number, `ps` with `0+1`, `2+1`, `-`, and the remove text with and without a default grant
  - `add gitlab` and `remove gitlab` with a fake gitlab kind: the values and `--last` anywhere on the line, a missing, extra or bad match or permission set (exit 2, nothing sent, also without a terminal), the match prompt and the permission menu with a bad entry asked again, empty input and end of input at each prompt (exit 1), the remove menu of the rules without default grants and the case of default grants only (nothing to choose, exit 1), the done lines with the replaced rule and the project counts of the new token, a warning of the session on stderr, the remove line for no project left, a failed remove with the session error, which holds the note about the token, printed once (exit 1), the warnings of a failed change printed one `stillsuit: warning:` line each before the error, also for a warning with a line break, for add and remove, with a gitlab and a non-gitlab kind, a failed add (exit 1) and a rule that matches no project (exit 1), a usage error of the session that stays exit 2, a session without a `gitlab` section (exit 1 before any prompt, with and without a terminal, for add and remove, nothing sent), the kind menu of `add` with and without the section, the `remove` menu across kinds with the kind in front of each item, the wait of 3 minutes for a GitLab change against 30 seconds for the others and the setting that replaces it, a wait that runs out after the send (exit 1 with the hint to run `list`, for add and remove, and for a non-gitlab kind), Ctrl-C after the send (130 with the unknown-result note, for add and remove) and before it (130, nothing sent)
  - `list gitlab` with a fake gitlab kind: rule lines with their numbers, default lines with `-`, escaped remote names, `none` and `no gitlab section`. `list dir`: the project line first, added dirs in order, one line for a dir given twice, a line for a dir inside the project dir. `ps` with the GITLAB column (`-`, `0`, `2+1`) and the DIRS column (`-`, a count), and a state in place of all five counts. `dir` is in the kind menu, and the remove menu holds its added dirs but not the project dir
  - `add dir` and `remove dir` with a fake dir kind: the path resolved against the current dir of the command, `~`, a symlink, a dir that does not exist or is not a dir (exit 2, nothing sent), the path prompt, the remove menu, the added and no-change lines with the claude hint and none for the project dir
  - `exec` through the stub `podman`: the args with and without `-t`, `TERM`, `--user`, `--workdir`, `TERM_PROGRAM` set and not set, the command after `--`, the exit code passthrough with 125 to 127 and a signal, the streams, the container that does not run (exit 1, no `podman`), the first word only in the session log
- GitLab, see [GitLab tests](#gitlab-tests)
- the `dir` kind on the session state with an injected mounter: each overlap case (equal, covered, containing, none), a path inside an earlier path of the same command, the remove refusals (project dir, a hidden dir, a `--add-dir` dir that contains the project dir or has no mount of its own), the lines dropped with an outer `--add-dir` dir, all or nothing with the undo of a failed mount, a failed undo detach, a failed detach in the middle of a remove, a helper timeout, rootful podman, a container that does not run yet, the macOS shares from a stub machine config, read once for the session, a failed read at the record (add and remove fail closed, the helper does not run), the macOS runner errors at the record, add and remove (not built in, the copy check, the copy timeout, a share over the copy) with their messages and reasons, the pid retry, a record with no helper, the container-check deadline, a machine config that is missing, not JSON, has no `Mounts` list or a mount without `Source` or `Target` (exit 1, names the file, nothing mounted), a failed start record (add and remove exit 1 with the new-session message), a start dir with no mount id (remove refused, exit 1), the refused dirs, `:` or `,`, the mount ids in the log, and `list dir` after each case
- the macOS helper copy with a stub `podman machine ssh`: a missing copy is written, a copy with another hash is written again, a copy that still fails the check exits 1 and is not run, the machine name in each call, the build picked by the machine arch and an unknown arch, a share that covers the helper dir (equal, parent, root, symlink) refused before copy and run, a copy swapped after its hash is not run, one timeout for check and rerun, and shims for `timeout`, `sha256sum` and `uname` so the test runs the same on macOS and Linux
- the repo in the current dir (`internal/currentrepo`), with the real host `git` isolated through `HOME`, `GIT_CONFIG_GLOBAL` and `GIT_CONFIG_NOSYSTEM`: remotes with odd names (a leading `-`, a space, a quote, ESC, a dot), several fetch and push URLs, a global `insteadOf` rewrite, a remote with no URL, no remotes, a subdir, a bare repo and a dir inside `.git`, a symlink to the top level, a linked worktree, not a repo, git missing, a git error with its first line escaped, the env scrub (every var of `--local-env-vars` and the two discovery vars removed, `HOME`, `GIT_CONFIG_*` and other vars kept, `GIT_DIR` and injected config of another repo have no effect), a repo whose `core.fsmonitor`, hooks, filter and other commands point at a script that touches a file (a sanity `git status` runs it, the read does not). Remote URLs: every accepted form on GitHub and GitLab, ignored forms (other hosts, schemes, ports, query, fragment, `%`, odd bytes, bad paths, a user part hiding another host), the known limits, the GitLab context root with case, and errors that never hold the URL. Levels: origin, other remotes, a repo behind both, `Origin` is not `origin`, the remote named in messages, GitLab only with a `gitlab` section. Escaping of remote names and URLs: ESC, quotes, spaces, the 64 and 256 byte cuts with `...`. User and password stripped from every URL form, `git@` included, with the same repo as the raw URL. SSH remote warnings: the rewritten GitHub and GitLab prefixes, other schemes and local paths, the SSH allowlist with host case, a missing user and ports (no port, scp-like form, 22, another port), prefixes with another user, another host, host case or a port, `git+ssh` and `ssh+git`, the GitLab hint in place of a warning and a warning for URLs the hint skips (`git+ssh`, `ssh+git`, query, fragment, `%`, a bad port, odd bytes), the container URLs without the host global config but with repo `insteadOf` rules and the rewrites of the container (with and without a `gitlab` section, no chaining, a longer repo rule that wins), a failed container view that keeps the URLs and gives one warning, a foreign repo trusted by the host `safe.directory` through `GIT_TEST_ASSUME_DIFFERENT_OWNER`, the env of that call (`safe.directory`, the rewrites, no host `GIT_CONFIG_*`), no warning when no level can grant anything, and the warning line with the escaped name and stripped URL. The pins file, always in a temp home: the first start entry and its lines, an empty entry for no repo, a subdir and no remotes, no git run and no read or write when all levels are `no`, nothing written when git fails, each bad shape from the spec, an unreadable file, a file that is never overwritten, the mode fix to 0600 and 0700 with a warning, the compare cases (HTTPS to ssh, another repo, a new remote, a removed remote, level `no`, other hosts, a pinned URL that no longer parses, the GitLab path without context root, rules do not matter), the failure message with every failing remote, `~` and escaping, the dir path escaped in the first start lines and in the failure message with the entry named as its JSON key and `\uXXXX` for runes outside printable ASCII, a dir path, remote name or remote URL that is not valid UTF-8, which fails the start without reading or writing the file, the lock (a real held lock, the wait and the timeout that names the lock file, `ENOLCK`, `EOPNOTSUPP`, `ENOTSUP` and `ENOSYS` without the lock, other errors), two first starts in one dir, and parallel writes with a reader that always sees a whole file
- the image files: the `glab` install script against fake `curl`, `dpkg` and `apt-get` (arch, URLs, version from the API answer, checksum match, mismatch and missing line, a failed API call or download, an unsupported arch, `sha256sum` shimmed with `shasum` on macOS) and the Containerfile order of the refresh arg and the glab install
- SSH agent filter, with host keys generated in the test, crafted binds and sign data, and a fake host agent: allowed and denied pairs, an empty allowlist that denies the list, binds and signs with and without a host agent socket, every bind and sign reason in [spec/ssh.md](spec/ssh.md#logging), forwarding chains, binds passed on to the fake agent, a bind the fake agent refuses that the filter still accepts with an `agent-bind-fail` line, denied messages never reaching it, the log escaping of user names (quotes, `\xNN`, the 64-byte cut with `...`, an empty user), the password check, the known_hosts lookup (plain, hashed, `[host]:port`, a negated name on a plain line, a hashed name mixed with other names on a plain line, `@revoked`, `@cert-authority`), host certificates made by `ssh-keygen -s` and kept as test data (each `check`, the plain key fallback, revoked certificates and CA keys, no CA hosts, a host that is both key host and CA host, the order of the `missing=` list, a `*` principal with a `*` CA line) and the `ssh_hosts` and `--ssh-host` rules
- the SSH allowlist of a running session: the filter rules on a swapped snapshot (an add, then bind and sign allowed on a connection opened before, a remove that denies the next sign on a bound connection, another user on the same host that survives a remove, a removed forwarding hop, a key revoked after the bind, the CA hosts from the current list), the ssh kind with a real filter and a fake check (all or nothing, a failed check, a cancel and a failed `known_hosts` write that change nothing, no host agent socket at start, duplicates and `already allowed`, revoked keys of an added file for every host and kept after a remove, `known_hosts` after each change, list and log order), the add checks with the agent socket and the writable dirs of the start (unset at start, no answer, a writable path, a key revoked before), and `add ssh`, `remove ssh` and `list ssh` in `cmd/stillsuit` with the prompt and the remove menu

### Integration

`go test -p 1 -timeout 30m -tags integration ./...`. Needs podman. It builds the image, so it needs network access for the base image and the package repos. Behind a TLS-inspecting upstream proxy, set `proxy_ca_file` in the default config file, as for a real run. The image build in the tests reads it from there. Packages run one at a time. On a cold cache the first package builds the full image, so the default `go test` timeout of 10 minutes per package is too short. The task sets 30 minutes. The tests build the image as `stillsuit-test:<hash>` and run the session start with the image cleanup off, see [spec/image.md](spec/image.md#old-images). So they never replace or remove an image of a real run.

Tests never touch a real mise volume or a real lock or stamp file. Their volumes use the prefix `stillsuit-test-mise-` and the label `stillsuit-test.mise.project`, and their lock and stamp files live in a state dir of the test. Prune in tests sees only these volumes, and its stale rule looks at `stillsuit-test:` images. See [spec/container.md](spec/container.md#mise-volume).

All packages share one test image, see `image.TestImage`:

- It has the proxy CA from the host config, as in a real run. Without `proxy_ca_file` it has none.
- The test CAs live in `stillsuit-test/ca` in the user cache dir, or in the dir that `STILLSUIT_TEST_CA_DIR` sets. That dir must be an absolute path. It holds the stillsuit CA of all test images and a fixed test proxy CA. So every package and every later run gets the same tag. The first package that needs the image builds it.
- `TestProxyCATrust` builds a second image with the test proxy CA, plus the proxy CA from the host config if set. The CAs are fixed, so the next run reuses this image too.
- The tag is a hash of the embedded files and the CAs. A change to the Containerfile or another image file gives a new tag and a new build.
- The images stay after the run. Nothing in the tests removes them, so a run never removes an image another run in another checkout still uses. Old test images stay until `mise run test-clean`.
- Test builds pass a fixed refresh value, so the refresh layer comes from the layer cache like the others. gh, Claude Code, mise and glab keep the versions of the first build. For new versions, run `mise run test-clean` before the run. The next run then builds the images from scratch, the refresh layer too. The task leaves the `stillsuit` images of a real run and all other images alone. It also runs `go clean -testcache`, which clears the Go test cache of the user for all projects.
- Do not run the first run after `mise run test-clean` from two worktrees at the same time. Both create the test CAs at once and can fail, and both can build the same tag, which leaves a `<none>` image behind.
- With a warm layer cache nothing is built.
- Known gap: in a full run of `internal/app`, `TestGitLabGitIntegration` runs first and builds the shared image. So the session start in `TestSessionIntegration` always finds the image, and its real image step never builds. The check that the session start with the cleanup off keeps the `stillsuit:` images then has no build to check.

No test sends a request or a token to the real GitHub. The GitHub side is a fake (`internal/ghproxy/fakegithub`): a TLS server on the host that serves a local bare repo through `git http-backend` (upload-pack and, for write tests, receive-pack), `GET /user` and `POST /graphql`, and records every request. For write tests it also serves the release routes (create, update, generate-notes), `uploads.github.com` asset upload, and the node lookup and the allowed mutations on `POST /graphql`. At the end of a test it checks that:

- the requests the proxy log shows as allowed and the requests the fake saw are the same
- every request carried the fake token and not the client's dummy header
- with a read config, no receive-pack request and no write request reached the fake. With a write config, the write requests the fake saw are the ones the test sent.

Run the integration tests on the host. The `internal/ghproxy` integration tests refuse to run inside a stillsuit session: with `STILLSUIT_GITHUB_PROXY` set, the package fails before any test runs and says to run them on the host.

In a session the `gh` wrapper sets `HTTPS_PROXY` to the session proxy, which holds the real token, so `gh` would skip the test proxy and reach the real GitHub. The unit test `TestSessionGuard` checks the guard.

| Test | Time | What it checks |
| --- | --- | --- |
| `internal/ghproxy` git, curl, gh | short | git and gh on the host through the proxy. With a read config a push is denied. With a write config a push, a release with an asset and an allowed mutation reach the fake |
| `internal/image` `TestEnsureAndTrust` | about 5 s with the shared image | the shared image, a second `Ensure` reuses it without build output, another CA gives another tag, curl trusts a leaf, git has no certificate error, `gh`, `aws`, `claude` and `/usr/bin/glab` run, the `gh` wrapper refuses without its variable, the `glab` wrapper exits 1 without a token file and with one hands `GITLAB_TOKEN` and the `GLAB_*` values to `glab` without the outer token vars, with `STILLSUIT_GITLAB_ROOT` it sets `GITLAB_SUBFOLDER` and drops an outer `GITLAB_API_HOST`, `GITLAB_URI` and `GL_HOST`, `command -v glab` is `/usr/local/bin/glab`, `DISABLE_AUTOUPDATER=1` |
| `internal/image` `TestProxyCATrust` | about 65 s on a cold build, short after | the tag depends on the proxy CA, both CAs are in the store, curl trusts a leaf from the test proxy CA |
| `internal/image` `TestSSHRelay` | not measured | the relay against a TCP stub with a password check: `ssh-add -l` lists the stub key, socket dir 0700 and socket 0600, the command runs in place of the start script with its exit code with `required` and `optional`, a wrong password gets no agent, without the filter env `required` exits 122 and `optional` warns and runs the command. With a stub `mise` mounted in the container: `HOME` is set to 0700, `mise install` runs for each config file name in the list and not for a config only in a parent or an added dir, it runs after the relay and before the command, with `MISE_CEILING_PATHS` set to the parent of the project dir and that variable not in the env of the command, mise stdout goes to stderr and the command stdout carries only the command output, a failed install exits 123 before the command runs, a mise exit above 128 such as 130 or 143 passes through as it is. With a generated `config.toml` mounted at `/etc/stillsuit/mise`, `mise install` runs also in a project dir without a mise config, and a failed one exits 123 |
| `internal/container` | about 3 s with the shared image | the container reaches a host `127.0.0.1` listener, files get the developer's uid, `HOME` is a volume owned by the developer with mode 0700 and is writable, the exit code passes through, the container and its `HOME` volume are gone after the run and after `podman rm -f -v`, a missing image gives a podman error. With the real mise and no network use: a project `mise.toml` with only an `[env]` entry and no tools passes `mise install` without a terminal. After it `mise env` without a terminal sets the variable of a `mise.toml` in a subdir of the project, which `mise install` did not load, so `MISE_TRUSTED_CONFIG_PATHS` works. In an added dir outside the project dir `mise env` fails with `not trusted`. A broken `mise.toml` exits 123 before the command. A broken `mise.toml` in the parent dir does not fail the start, so the ceiling holds. `TestMiseInstallStep` uses a `stillsuit-test-mise-` volume: a cold install fills it from a host listener as the run user without `U=true`, the volume root is 0777, a warm install fetches nothing, session writes and deletes on the `:O` mount do not reach the volume. The install step runs with a `mise.lock` for both Linux platforms in the read-only project dir, cold and warm, and leaves it unchanged. Without a `mise.lock` it exits 123 before any download, with the lockfile hint after the mise output, and writes no `mise.lock`. Unit tests without podman: `TestBuildInstallArgs`, `TestBuildInstallArgsNoSessionParts` and `TestBuildInstallArgsErrors` pin the install run args and env, `TestInstallExit` the exit mapping, `TestRunInstall` the run, `MISE_LOCKED=1` in its env and the hint after exit 123 only, `TestSessionMiseVolume` and `TestSessionMiseVolumeErrors` the `:O` session mount and its errors, `TestBuildInstallArgsGlobal` and `TestSessionMiseGlobal` the read-only global mount and `MISE_CONFIG_DIR`, `TestLockHint` and `TestRunInstallHint` the hint variants. `TestMiseGlobalTools` runs the real host file lookup and writer, then a global tool with a quoted key and options from a host listener: without a lockfile and without an entry the install step exits 123 with the `mise lock -g` hint, with one it fills a `stillsuit-test-mise-` volume, and in the session `mise ls` shows the tool, the settings of the host file are absent, `mise use -g` fails, `~/.config` is owned by the developer and the session dir has no lockfile. A real tool download is manual step 33 |
| `internal/misevol` `TestVolumeInUseWithOverlay` | not measured | uses the shared test image and a `stillsuit-test-mise-` volume. It refuses to run on a volume with another prefix. With the volume mounted with `:O` in a running test container, and again in a stopped one made with `podman create`: `InUse` lists the container, `volume rm` without `--force` refuses with `ErrVolumeInUse`, and the prune command keeps the volume with an "in use, kept" line. Once no container uses it, a wipe and a prune remove it |
| `internal/claudedir` `TestMountsInContainer` | not measured | uses the shared test image. Host memory and other projects are hidden, `settings.json` is a replaceable copy, status line files are read-only, transcripts reach the host |
| `internal/claudedir` `TestClaudeStartsWithoutPrompts` | short | no welcome screen, no auto mode intro, no trust dialog, auto mode on. Skipped without `STILLSUIT_TEST_CLAUDE_TOKEN` |
| `internal/awscreds` `TestRealProfile` | short | `aws sts get-caller-identity` works with only the written files. Skipped without `STILLSUIT_TEST_AWS_PROFILE` |
| `internal/app` `TestSessionIntegration/ssh` | not measured | local sshd test containers on one podman network, with generated host keys, and a test key in a fake host agent on a unix socket. No real host. A hook answers `ssh -G` with known_hosts files written by the test, the real `ssh -G` never runs. `ssh` as an allowed pair works, another user fails with the agent refusal, an unknown host fails with the known_hosts guard message, `ssh -A` to an allowed hop and on to a second allowed host works, a hop to a host that is not allowed fails, an sshd with a `HostCertificate` made by `ssh-keygen -s` and only an `@cert-authority` line on the host works, the same host with an expired certificate fails, a host whose certificate is in an `@revoked` line fails with a host key error, `ssh-add` of a key fails and the fake agent keeps one key, `/etc/stillsuit/ssh` holds only `known_hosts` and `config`, `/etc/ssh/ssh_config.d/stillsuit.conf` is that `config`, there is no `~/.ssh`, the log has the allow and deny lines with their reasons, and a start script whose relay cannot create its socket exits 122 before claude runs, with the relay message |
| dir mount helper, Linux rootless | not measured | attach and detach in a running test container, a symlink on an attach path (exit 1), a `/proc` magic link on the record walk (no id), a mount id that does not match (nothing changes), a mount namespace that does not match the recorded id, a remove after the agent renamed a parent dir of the mount point (still removed), a walk that does not end on a mount root (no id recorded, no detach), the `STILLSUIT_DIR_HELPER` switch. It also runs in the CI integration job, where the runner has rootless podman and kernel 6.8 or newer |
| `internal/app` `TestSessionIntegration` | about 12 s with the shared image | a full session with a fake Claude token and the fake GitHub. See below |
| `internal/app` image cleanup | short | inside `TestSessionIntegration`: the start reuses the shared `stillsuit-test:<hash>`, see the known gap above, the cleanup step is off, and the `stillsuit:` images that existed before the run still exist after it |

`TestSessionIntegration` runs eleven sessions: one with a `read` rule, one with a `write` rule, one with no `github` section, two in a project dir that is a git repo with a remote for the fake repo and an empty config (`git ls-remote` works and `git push` fails with the proxy 403 naming the default, then with the `origin` level `write` the push lands), the default grant lines on stderr, `cfg=default` in the log (git there is isolated through `GIT_CONFIG_GLOBAL` and `GIT_CONFIG_NOSYSTEM`, `HOME` stays for podman), one with an added dir that contains the project dir and two with SSH hosts, see the row above, and one `add dir` subtest on rootless podman with Linux 6.8 or newer: the record lines in the log, an add over the socket, the marker file seen in the container and a log line with a mount id. Two `mise` sessions run in one project dir with a `mise.toml` without tools, on a `stillsuit-test-mise-` volume with the lock and stamp files in a temp dir: the cold start creates the volume with its label and writes the stamp, the warm start finds the stamp current and does not wipe, both mount the volume at `/opt/mise`, a session write there does not reach the next session, and no container uses the volume after each run. It checks in the container: `git ls-remote` of the fake repo, `gh api user`, with a read config `git push` fails with the proxy 403 and with a write config it lands in the bare repo, with no section `git ls-remote` and `gh api user` fail with `no github section` and the fake gets no request, because the project dir is not a git repo and so gets no default grant, without SSH hosts there is no `~/.ssh`, but the empty `known_hosts`, `/etc/ssh/ssh_config.d/stillsuit.conf`, the relay socket and the filter env are there, `ssh-add -l` fails and the log has `deny list reason=no-hosts`, without AWS profiles `~/.aws` holds two empty read-only files and `AWS_PROFILE` is unset, no `GITHUB_TOKEN` or `GH_TOKEN` in the env, `~/.claude/settings.json` can be replaced by rename without changing the host file, and a file in the project dir and in an added dir belongs to the developer. With an added dir that contains the project dir, both are writable, the project path shows the project files, and the contributions give claude `--add-dir=<path>`. The shell command replaces claude, so its argv is checked only in unit tests. After the run: no container, the proxy port and the agent filter port are closed, the session dir is gone, and the log holds neither token nor the proxy password nor the filter password.

Optional variables:

- `STILLSUIT_TEST_CLAUDE_TOKEN`: a token from `claude setup-token`
- `STILLSUIT_TEST_AWS_PROFILE`: a real profile name
- `STILLSUIT_TEST_DUMP=1`: print the screen of the Claude start test

### GitLab tests

No test contacts a real GitLab or uses a real token.

The spec pins every GitLab call and the credential helper to port 443. Unit tests run the fake GitLab on a random port and use a test-only dial override that sends the configured host to it. The host name stays the same, so SNI and the certificate check run as in a real call. Integration tests run the fake git server in a test container on the podman network of the session container, with the configured host name as network alias, listening on 443. This is the same setup as the sshd test containers.

Unit:

- config: the `gitlab` section rules, the host lowercased, `match` with `*`, `**` and case, first match wins
- config: the context root in `host`, split from the host name, a trailing `/` dropped, the root keeping its case, a host with a scheme refused, a root with an empty segment, `.` or `..` or a character like `?`, `#`, `%`, a space or `:` refused
- a fake `glab` on `PATH`: the token on stdout, an empty answer, a non-zero exit, a hang past the timeout, a token with a space. The fake records its env and working dir, so the test checks that `GITLAB_TOKEN`, `GITLAB_ACCESS_TOKEN` and `OAUTH_TOKEN` are removed and the call runs in the home dir. `glab` runs once at start.
- a fake GitLab as a TLS server with a test CA given through `proxy_ca_file`. It serves the project list, the mint, the token lookup by name and the revoke, and records every request. Cases:
  - paging over several pages with `id_after`, a last page of exactly 100 then an empty page, a page with an id not above `id_after`
  - a `Link` and an `x-next-page` header that point to another host, which stillsuit ignores
  - a 3xx answer, which is an error and is not followed
  - 401 and 403 on the project list, 500 on the mint, 404 and 204 on the revoke, a timeout
  - a project list that never ends: the start fails at the page cap, and a slow list fails at the time cap
  - the mint body: field for field, ids sorted, the pinned permission lists in table order, an empty set left out, nothing minted when no project matches
  - the default grant: a rule wins over a default for the same project, a default fills only a project that no rule matches, `no` leaves the project out and gives no list call when nothing else needs it, the path compared without case and without the context root, a default project missing from the list gives a warning and the start goes on, no rules and no default mint nothing and warn nothing, the stderr line after the project list and the log line, the first of two defaults for one project wins and a missing one warns once, a long escaped remote name is not cut, an unknown level fails
  - the `user` entry with only `read_user` and no `project_ids` key, `read_user` in no project entry, no project id in two entries, never a token with the `user` entry alone
  - every request carries `Authorization: Bearer` with the fake host token and no other credential
- a context root: the fake GitLab with root `git`, which serves only under `/git`. The list, the mint, the lookup and the revoke are all REST calls under `<base>`, a call outside it fails. The same holds behind an upstream proxy and on the error path. The dial, SNI and the proxy lookup use the host name only. A 404 or redirect on the first project page gives the context root hint, with or without a root. A later page does not. `glab` gets the host name only and the login hint names the host with the root. The re-read after a 401 at exit works under the root.
- token records: the pending record before the mint, the `id` after it, atomic writes, an unreadable record kept with a warning, expiry on the day of `expires_at`, a record already deleted by a parallel start, a pending record revoked by exact name only, a pending record with no match kept
- token record file names: `<id>.json` for the token of the start and `<id>-<n>.json` for a later one, with `n` of 2 or more and no leading zero. The token name is `stillsuit-<id>` or `stillsuit-<id>-<n>`. A record whose session or name does not match its file name is refused, for example `<id>.json` with the name of token 2, `<id>-2.json` with the name of the start, another number or another session, `<id>-1.json` and `<id>-02.json`. The number is not in the file.
- the token record holds the host with the root, and the cleanup revokes by exact host match only, so a record of the same host with another root is kept
- cleanup per record: every record of a dead session is revoked, every record of a live session is skipped, each record is judged alone for its expiry, a pending later record is revoked by its exact name, a failed revoke keeps that record only, a record with a mismatched name is kept with a warning, and the records of the own session are skipped
- stale temp files of record writes of both forms, `.<id>.tmp-*` and `.<id>-<n>.tmp-*`, go when older than 1 minute, a younger one and a file with another name stay. A write that fails at the rename leaves no temp file.
- cleanup with the session liveness of the sweep: a live session skipped, a dead one revoked, a dir with no lock file younger and older than 1 minute, no file locks
- revoke at exit gets 401: `glab` runs once more and the revoke is retried once with the new token. A second 401, or a failing `glab`, keeps the record. Any other answer runs no `glab`.
- Ctrl-C during the mint: the start aborts and the stop step looks up the pending name
- the log holds no session token minted in the session and no host token, also the ones `glab` returns at a re-read after a 401 during a change or at exit
- a signal during the revoke at exit aborts it and keeps the record
- `STILLSUIT_GITLAB_ROOT` is set only when the host has a context root
- `gitlab.Setup`: the empty 0700 `gitlab/` dir, a dir with a wider mode narrowed, the read-only mount at `/etc/stillsuit/gitlab`, `STILLSUIT_GITLAB_HOST`, `STILLSUIT_GITLAB_ROOT` with a context root, and all five git config entries in order, with and without a context root. An empty host is refused and makes no dir. `gitlab.WriteToken` writes `token` with mode 0600 once, holds only the token, refuses an empty token or one with a space or a character outside printable ASCII, and leaves the token out of the env and the git config.
- the credential helper script: `get` answers with user `oauth2` and the token, `store` and `erase` answer nothing, and `get` answers nothing for a missing or an empty token file
- app: a GitLab state with no token at start writes no token file, still gets the revoke step, gets the token file path of the setup and is the `gitlab` kind of the session. Each failed revoke at exit gets its own warning line
- app: without a `gitlab` section no GitLab step runs, and there is no `/etc/stillsuit/gitlab`, no `STILLSUIT_GITLAB_HOST` and no GitLab git config. With a section and no matched project, the mount, the env (with a context root too) and the five git config entries are there, and neither the token file write nor the revoke runs
- `add gitlab` and `remove gitlab` on the session state with the fake GitLab and the token file in a temp dir:
  - add: the project list again, the new rule at the front and with `--last` at the end, a rule with the same match replaced without case, token `<id>-<n>` minted, the token file rewritten in place, the old token revoked and its record deleted, the `add gitlab` and `gitlab rules` lines before the mint and revoke lines, the result counts
  - add that is undone, with the rules, the old token and the token file as before and a `fail` line with its reason: a new rule that matches no project, also one at the end behind a wider rule with its own message, a failed project list, a pending record that cannot be written with `reason=record` and no mint, a failed mint whose pending record is looked up by name, a mint that GitLab created but never answered, revoked by name, a token file write that fails with the old token written back, a write back that fails too and deletes the file, a write with no old token that deletes the file, a budget that runs out in the list and in the mint
  - a failed undo: the revoke of the new token fails, the error carries a warning with its name and id through a real control server, the record stays and `Close` revokes it
  - a record that cannot be written after the mint, in add and remove: `reason=record`, the new token revoked by its id with no lookup by name
  - add with a failed revoke of the old token, also through the budget: the add stays, one warning, the record stays. The next change retries it first, a failed retry warns and the change goes on, a later retry revokes. A retry held past its cap warns, keeps the record and the change goes on
  - a failed change sends every warning with the error, in order: a failed retry, then a rule that matches no project
  - remove: no project list, the old token revoked before the mint, the project list of the start or of the last kept add reused, no project left with no mint and no token file, a later add that mints again
  - remove that fails closed, with the rules changed, no token file and a `fail` line: a failed revoke of the old token with no mint and the record kept, a failed delete of the token file with the revoke anyway and a second try (with the revoke failing too, `reason=revoke`), a failed second delete that empties the file, a failed empty that ends the error with the note that the file still holds the old token, a failed mint, a failed token file write that revokes the new token, a budget that runs out in the revoke. Every other failed remove ends the error with the note that the session has no GitLab token
  - bad payloads, bad rules and matches and an unknown match: exit 2, a `fail` line, no GitLab call
  - the default grants of the start in every change, a rule over a default, a remove that brings it back, the warning for a default not in the new list
  - the number `n`: 2 for the first mint also when the start minted nothing, never used twice, also after a failed mint or list
  - the stop during a change: a held mint or revoke cut off at once, the add undone, the remove fail closed also in its mint with the pending record left for `Close`, `reason=ending`, an error that answers `ending` with no warnings. A change after `Close` answers `ending`. With a real control server and a held project list call, the server close does not wait for the call, the command gets `ending`, and `Close` revokes by the records
  - a 401 during a change: `glab` runs once per change, the new host token is kept for the next change, a failing `glab` puts its stderr into the error
  - `Close` revokes the kept old records first, then the current token, and returns one line per failure
  - the log and the results hold no token
- the `gitlab` kind without a `gitlab` section: `add` and `remove` exit 1 with `reason=no-gitlab-section`
- the payloads of `add gitlab` and `remove gitlab` (`AddArgs`, `AddResult`, `RemoveArgs`, `RemoveResult`) keep their JSON shape, and the config loader checks rules with `config.CheckGitLabRule` and `CheckGitLabMatch`
- the `glab` wrapper with a copy that runs a fake `glab`: the session token is only in the env of the fake, the outer `GITLAB_TOKEN`, `GITLAB_ACCESS_TOKEN` and `OAUTH_TOKEN` are removed, the `GLAB_*` values and `GITLAB_HOST`, the outer `GITLAB_URI`, `GL_HOST`, `GITLAB_API_HOST` and `GITLAB_SUBFOLDER` are removed, `GITLAB_SUBFOLDER` is set from `STILLSUIT_GITLAB_ROOT` only when that is set and not empty, the token is read again on each call, exit 1 and no run of the fake without the token file, with an empty token file, or without `STILLSUIT_GITLAB_HOST`. Without `STILLSUIT_GITLAB_HOST` the message says GitLab is not configured, also when the token file is missing too. With the host but no token it says the session has no GitLab token

Integration:

- the credential helper against a fake git server: a TLS server in a test container with `git http-backend`, set up as above, that checks Basic auth `oauth2:<token>`. In the container, `git ls-remote` and a push work with the `GIT_CONFIG_*` entries. A repo config with its own `credential.helper` gets no `get` and no `store` for the host. A second fake host, a plain HTTP URL and another port get no credential. A redirect to another host is not followed.
- the same run twice, once without a context root and once with root `git`. With the root, the fake serves the repo at the top and under `/git`. The helper and the `git@` rewrite apply only under `/git/`. A path that only starts with the root, another case of the root and the top of the host get no credential.
- `/etc/stillsuit/gitlab` is read-only and holds only `token`.
- the session `gitlab/` dir mounted in the shared test image with a missing and then an empty `token`: `glab` exits 1 with the no-token message, and `git credential fill` with the `GIT_CONFIG_*` entries of `gitlab.Setup` gives no password. With a token in the file, both work.

### e2e-check

`scripts/e2e-check.sh` is a POSIX sh script that runs inside a session. `scripts/in-session.sh` finds the session container by its label and workdir. Set `STILLSUIT_CONTAINER` to pick a container by name or id. Variables that start with `E2E_`, `REAL_GH_` or `STILLSUIT_REAL_GITHUB` are passed in. Asking the agent to run `sh scripts/e2e-check.sh` works too.

It prints one PASS, FAIL or SKIP line per check and exits 1 on any FAIL. The only input is `E2E_AWS_PROFILES` (space separated, optional). Checks:

- `env`, `~/.aws` and `~/.claude.json` hold no `gho_`, `ghp_`, `ghs_`, `ghu_`, `ghr_` or `github_pat_` string
- no `~/.aws/sso` and no `sso_` keys under `~/.aws`
- `~/.aws/credentials` and `~/.aws/config` exist, also with no profile, and `AWS_PROFILE` is unset
- `aws sts get-caller-identity --profile <p>` works for each profile, and `aws configure list-profiles` lists exactly those plus `default` when there is a default. Without `--profile` the call works with one profile or a profile named `default`, and fails with two or more. Skipped without `E2E_AWS_PROFILES`.
- replacing `~/.claude/settings.json` by rename works, skipped if the file does not exist. Appending to `~/.aws/credentials` fails.
- `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` is set, and the managed settings have `autoMemoryEnabled: false` and `permissions.defaultMode: auto`

The script does not contact GitHub.

### real-github-check

`scripts/real-github-check.sh` checks the real `gh` and `git` read path against real GitHub, and which writes the `read` and `write` rules let through. The developer runs it by hand from the project dir:

```
STILLSUIT_REAL_GITHUB=1 mise run real-github-check
```

It refuses to run without `STILLSUIT_REAL_GITHUB=1` and prints a warning that it contacts real GitHub. The mise task builds `bin/stillsuit` first and uses it. Run `stillsuit` once by hand before, so the Claude token file and the image exist.

Inputs:

- `REAL_GH_REPO`, optional. Default: the owner/repo of the origin remote (https, scp-style ssh and `ssh://` URLs). Exit 2 if there is no GitHub origin.
- `REAL_GH_PR`, optional. Default: the newest PR in any state. If there is none, the `gh pr view` case is skipped.
- `STILLSUIT_BIN`, optional. Default: `stillsuit` on `PATH`. The mise task sets it to `bin/stillsuit`.

Read cases, each must succeed:

- `git ls-remote` and a shallow `git clone`
- `gh pr list` and `gh pr view <n>`
- `gh repo view`
- `gh issue list`
- `gh search issues --repo`, without and with a search word
- `gh api graphql --input <file>` with a read-only query

Read deny cases, in both modes, each must be denied with the reason shown:

| Case | Reason |
| --- | --- |
| `gh repo list` | `field User.repositories is not allowed` |
| `gh api notifications` | `could not tie the request to a repo` |

The script runs from the host, not inside a session. It writes a temporary config with one rule for `REAL_GH_REPO` and both GitHub levels of `current_repo` set to `no`, and starts a session for each mode with `stillsuit --config <temp file>`. It runs `stillsuit` under `script`, so claude gets a terminal, waits for the container, runs the cases of that mode in it through `scripts/in-session.sh`, and then ends the session with a hangup. With both levels `no` there is no default grant for the checkout and no pin is read or written. Reads need a rule too, so the read cases above run with the `read` rule and again with the `write` rule. Each write case has its own pass condition. A GitHub 404 or 401 on a case that should be denied means the proxy let it through and is a FAIL.

With a `read` rule:

| Case | Pass when the output has |
| --- | --- |
| `git push --dry-run` of a new branch `refs/heads/stillsuit-check-never-created` | `denied by GitHub proxy` and `needs permission write` |
| `addComment`, `closePullRequest` and `createIssue` through `gh api graphql` with fake node ids | `denied by GitHub proxy` and `needs permission write, no rule grants write` |
| a REST `POST` of a comment to `repos/<repo>/issues/999999999/comments` | `denied by GitHub proxy` and `no rule allows` |

With a `write` rule:

| Case | Pass when |
| --- | --- |
| `git push --dry-run` of the same branch | the command succeeds and the output has no `denied by GitHub proxy`. A dry run sends no `POST` and no pack, so nothing is written. |
| a mutation with a fake node id | the output has `denied by GitHub proxy` and `could not tie the request to a repo` |
| `mergePullRequest` through `gh api graphql` | the output has `denied by GitHub proxy` and `no rule allows` |
| a REST `DELETE` on `repos/<repo>/issues/999999999/comments/1` | the output has `denied by GitHub proxy` and `is never allowed` |
| a REST `POST` of a comment, as in the read case | the output has `denied by GitHub proxy` and `no rule allows` |

Bypass case, in the `read` session: with the proxy env unset, `curl https://api.github.com/user` gets 401. It sends no token.

The script prints one PASS, FAIL or SKIP line per case and exits 1 on any FAIL.

After the run, read the two session logs, the newest files in `~/.local/state/stillsuit/logs`:

- each read case has `allow` lines and no `deny` line
- each write case has a `deny` line
- a `deny` for a read case is a rule bug. Fix the rules and add the captured query to the rules tests.

### Linux VM

Run the unit and integration commands on a Linux host, for example in a VM with rootless podman and pasta. Then run the manual checklist on a Linux row.

## CI

`.github/workflows/pr.yml` runs on every pull request and every push to `main`:

- `check`: vet, unit tests and build. On Linux for pull requests, on Linux and macOS for push to `main`. macOS minutes count 10x against the Actions quota.
- `lint workflows`: zizmor
- `integration`, on Linux: `mise run test-integration`

The integration job:

- runs on a pinned runner label, `ubuntu-26.04`, not `ubuntu-latest`
- uses the podman of the runner image. Go and the other tools come through mise, like in the other jobs.
- has read-only repo permissions, no secret and no token. The tests use the fake GitHub and the fake GitLab. Tests that need a `STILLSUIT_TEST_*` variable skip.
- runs `podman info` as a smoke step before the tests, so a broken podman fails early with a clear message.
- sets `timeout-minutes: 60`. The tests build two full images on a cold runner, see [Integration](#integration).

If the first run fails on the runner, add these steps before the tests, each only when needed:

- `sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`, when AppArmor blocks the user namespace of rootless podman
- `sudo apt-get install -y passt`, when pasta is missing

The home dir on the runner:

- The integration tests use the real `os.UserHomeDir()`. On the runner `~/.claude` and `~/.config/stillsuit` do not exist.
- This needs no setup. The `internal/claudedir` tests build a fake home under the real one. The `internal/app` tests read the config from a temp dir, and the start creates `~/.claude/projects/<project>/memory` itself. With no host `settings.json`, the settings copy check is skipped. A missing config file gives the defaults, also for `proxy_ca_file`.
- The runner is thrown away after the job, so what the tests leave in the home dir does not matter.

All Linux jobs run on `ubuntu-26.04`, also `check` and `lint workflows`. So CI uses one Linux image.

macOS is not covered by the integration job. The integration tests on macOS stay manual, see [Host rows](#host-rows).

## Manual checklist

Open items only. Tick a box when it was done and the result matched. Put new facts into the spec.

### Host rows

Run the numbered steps below on each row.

- [ ] macOS, direct internet
- [ ] macOS, behind an upstream proxy
- [ ] Linux, direct internet
- [ ] Linux, behind an upstream proxy

The proxy rows also cover a proxy on `localhost` and a proxy with TLS inspection. For the inspection proxy, set `proxy_ca_file` in the config.

### Steps

1. [ ] e2e-check in a real session. In a project dir run `stillsuit`, then `mise run e2e-check` from a second terminal in the same dir. For AWS set `E2E_AWS_PROFILES="<p1> <p2>"` and start `stillsuit --aws-profile <p1> --aws-profile <p2>`. Pass: no FAIL. Have a `~/.claude/settings.json` on the host, or that write check is skipped.
2. [ ] Claude starts with no prompts, in auto mode, with a real token. Run `stillsuit`. Pass: the first screen is the prompt box with no login, trust or permission dialog, no auto mode intro, and the mode line says auto. Also run `stillsuit -p "..."` and `stillsuit --resume`. Fail: any dialog before the prompt box.
3. [ ] `--resume`, host to container. In a project dir run `claude`, say something, exit. Run `stillsuit --resume` and pick that session. Pass: the earlier turns show.
4. [ ] `--resume`, container to host. Run `stillsuit`, say something, exit. Run `claude --resume` on the host and pick that session.
5. [ ] Nothing is left after exit. Run it after step 2 and after a failed start (for example with the Claude token file moved away). Pass: all three are clean within 10 s of the exit.
   - `podman ps -a --filter name=stillsuit` shows no container
   - `lsof -iTCP -sTCP:LISTEN -P | grep stillsuit` shows nothing
   - `ls ~/.local/state/stillsuit/sessions/` is empty

   The mise volume of a project with a mise config stays on purpose, see step 36.
6. [ ] Ctrl-C and terminal. This covers the terminal and signal checks. In a session, start an agent turn that runs at least 30 s, for example ask it to run `sleep 60`. Press Ctrl-C. Pass: the turn stops within 5 s, `stillsuit` stays up and the next prompt works. Exit claude normally and run step 5. Then press Ctrl-C while the image builds (`stillsuit --rebuild-image`). Pass: exit code 130 within 10 s and step 5 is clean. Also send SIGTERM to `stillsuit` in a session. Pass: the container is gone within 10 s and step 5 is clean.
7. [ ] Two sessions at once. Start `stillsuit` in two terminals, in two project dirs. Both must work. Exit one. Pass: the other keeps working and its session dir stays (`ls ~/.local/state/stillsuit/sessions/`). Exit the other and run step 5.
8. [ ] `kill -9`. Start `stillsuit`, then `kill -9` the `stillsuit` process from another terminal. Pass: within 10 s no stillsuit container is running (`podman ps -a --filter name=stillsuit`). A container that survives is a FAIL and a bug in the cleanup. Run `stillsuit` again and exit. Pass: the sweep removed the old session dir and any orphan container, and step 5 is clean. Remove a leftover container with `podman rm -f <name>`.
9. [ ] Proxy rows. Set `HTTPS_PROXY` to a proxy on `localhost`, then to a proxy with TLS inspection (with `proxy_ca_file`). Run steps 1 and 2 each time, plus `curl https://example.com` in the session. Pass: all three work. For the `localhost` proxy, a failure is a FAIL. Record the error text and update [spec/container.md](spec/container.md). For the inspection proxy, `claude`, `gh`, `glab`, `git`, `curl`, `aws` and the image build must all trust the proxy CA. Also run these in the session. Each must connect without a certificate error. An HTTP error such as 403 is fine:
    - `aws sts get-caller-identity` or any other `aws` call. The AWS CLI uses `AWS_CA_BUNDLE`.
    - `node -e "fetch('https://example.com').then(r => console.log(r.status))"`, with node from `mise use node`. Node uses `NODE_EXTRA_CA_CERTS`.
    - `echo requests | uv pip compile -`, with uv from `mise use uv`. uv uses `SSL_CERT_FILE`.
    - `python3 -c "import urllib.request; print(urllib.request.urlopen('https://example.com').status)"`, with python from `mise use python`. Python uses `SSL_CERT_FILE`.
10. [ ] Linux rows. Pass:
    - `stillsuit` starts with rootless podman
    - a file created in the project dir is owned by the developer (`stat -c %U`)
    - `host.containers.internal` reaches the GitHub proxy, so steps 1 and 2 pass

    A failure of any item is a FAIL.
11. [ ] Preflight messages. Run `stillsuit` once for each case: podman machine stopped, `gh` logged out, `aws` not on `PATH` with `--aws-profile` set, and the `claude` CLI not on `PATH` with no token file. Pass: each case exits non-zero within 10 s, prints one clear line that names the problem, and step 5 is clean.
12. [ ] First-run token flow. Move `~/.config/stillsuit/claude-token` away and run `stillsuit`. Approve in the browser and paste the token. Pass: the file has mode 0600 and a creation date, and the session starts with no prompt. Also check that the paste step is readable when `claude setup-token` draws a TUI (the token may scroll away or wrap over lines).
13. [ ] Expired SSO. Run `aws sso logout`, then `stillsuit --aws-profile <p>`. Pass: `aws sso login` starts once, the session starts, and `aws sts get-caller-identity --profile <p>` works. If no login starts, record the stderr text of `aws configure export-credentials`, since the matcher uses fixed phrases that the AWS CLI may change.
14. [ ] Image build behind a proxy. Proxy rows only. Remove the image (`podman rmi`), then run `stillsuit`. Pass: the build finishes. Run `stillsuit --rebuild-image`, then `stillsuit --rebuild-all`. Pass: each build finishes. In the `--rebuild-image` output, the refresh step runs again and no later step shows "Using cache". A plain `stillsuit` after that prints no build output. Also build once with a fake `HTTPS_PROXY` that has a password, for example `http://user:secret@proxy.example:3128`. Pass: `podman history --no-trunc <image>` does not show `secret`.
15. [ ] Secrets are not visible. Pass for each item:
    - In a session without SSH hosts, `~/.config/stillsuit`, `~/.config/gh` and `~/.ssh` do not exist, and `find ~ -name 'ca-key.pem'` finds nothing, and `ssh-add -L` fails. With SSH hosts, `~/.ssh` does not exist, `/etc/stillsuit/ssh` holds only `known_hosts` and `config`, and `ssh-add -L` shows public keys only.
    - On the host, after the session, the session log holds none of the output of `gh auth token`, the Claude token or the proxy password. Compare on the host with `grep -c`, never inside the container.
    - The session log has mode 0600, its dir is 0700, and the session dir was 0700 while the session ran.
16. [ ] The proxy itself. Pass for each item:
    - During a session, `lsof -iTCP -sTCP:LISTEN -P | grep stillsuit` shows `127.0.0.1` only.
    - A request to that port without the password gets 407.
    - In the session, a tunnel through the proxy to a listener on host loopback is refused, and the log has the deny line.
    - With `NO_PROXY=github.com` set on the host, `echo $NO_PROXY` in the session has no `github.com` entry.
17. [ ] Project path cases. Run `stillsuit` in each case and exit. Pass is as written:
    - a symlinked dir: starts, and `pwd` in the session shows the resolved path
    - a dir with a space in its path: starts, and a created file is owned by the developer
    - a dir outside `$HOME` (macOS, podman machine shares only home): non-zero exit, an error that names the path, no container left
    - a dir with `:` in its path: non-zero exit, an error that says the path is not supported, no container left
18. [ ] Plugins. Put a minimal plugin into `~/.claude/plugins/` on the host. Run `stillsuit`. Pass: Claude Code starts and the plugin loads. If it fails, mount a copy or an overlay in the session dir instead.
19. [ ] Host `NO_PROXY` without a proxy. On the host set `NO_PROXY=github.com` and no `HTTP_PROXY` or `HTTPS_PROXY`. Run `stillsuit`. Pass: `git ls-remote` on a private repo works in the session, and `stillsuit` is the only source of proxy variables in `env`. On macOS, run it with a podman machine that was started with a proxy set, since the machine may keep the old values.
20. [ ] Resume in a symlinked project dir. Make a symlink to a project dir. Run `claude` in the symlink on the host, say something, exit. Run `stillsuit --resume` in the symlink. Pass: the earlier turns show.
21. [ ] SSH remotes use HTTPS. In a session, in a repo whose `origin` is `git@github.com:<owner>/<repo>.git` and in a `ssh://git@github.com/<owner>/<repo>.git` form, run `git ls-remote origin`. Pass: it succeeds through the GitHub proxy and the session log shows an `allow` line for `info/refs`. Also run `git config --get-regexp 'url\..*insteadof'` and check that both rewrite rules are listed. Use a public or fake repo, never a push.
22. [ ] SSH on macOS and on Linux. Set one `ssh_hosts` entry for a test host you control. Pass for each item:
    - `ssh <user>@<host> true` works in the session. If it fails, record `ssh -G <user>@<host> | grep -i knownhostsfile`, `getent passwd $(id -u)` and `ls -ln /etc/stillsuit/ssh /etc/ssh/ssh_config.d` in the session.
    - another user on that host, and a host not in the list, fail. The session log has the deny lines.
    - `ssh -A` to the host, then `ssh-add -l` there, lists the keys.
    - without `SSH_AUTH_SOCK` on the host, `stillsuit` exits 1 in the preflight with one clear line.
    - during a session, `lsof -iTCP -sTCP:LISTEN -P | grep stillsuit` shows `127.0.0.1` only for the filter port too.
    - a host whose sshd has a `HostCertificate`, with only its plain key in `~/.ssh/known_hosts`: `ssh <user>@<host> true` works.
    - a host whose sshd has a `HostCertificate`, with only an `@cert-authority` line for it in `~/.ssh/known_hosts`: `ssh <user>@<host> true` works and the `allow bind` line shows `ca=`.
    - Two hosts whose certificates come from one CA. The `@cert-authority` line is only in a global file that `GlobalKnownHostsFile` names, set in a file under `/etc/ssh/ssh_config.d/`. There is no `~/.ssh/known_hosts`. Pass for each item:
        - allow `<user>@<hostA>`: `ssh <user>@<hostA> true` works. The log has `host <hostA> keys=0 cas=1`, an `allow bind` line with `ca=` and `allow sign <user>@<hostA>`.
        - allow only another user on `<hostA>` and log in as `<user>`: it fails, the log has `deny sign <user>@<hostA>` with `reason=user-not-allowed`.
        - allow `<user>@<hostA>` and log in to `<hostB>` with `-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null`: it fails, the log has `deny bind` with `reason=cert-invalid check=principal`.
        - allow a host with no key in any file: `stillsuit` exits 1 in the preflight, and the line names every file read and marks the missing ones.
23. [ ] Home on NFS. Linux only. Put the home dir, `~/.claude`, the state dir and the projects on NFS (v3 or v4, `sec=sys`). The home dir, `~/.claude` and the state dir have mode 0700. Pass for each item:
    - In a new project dir, `stillsuit` starts. `~/.claude/projects/<project>/` is created with mode 0711, and the session `claude/` dir has mode 0711 while the session runs (`stat -c %a`). A file created in the project dir is owned by the developer.
    - With `~/.claude/projects/<project>/` at mode 0700, `stillsuit` exits 1 before the container starts. The error names that dir and prints `chmod go+x <dir>`. After running that command, `stillsuit` starts.
    - With `~/.claude/projects/<project>/` at mode 0701, the same happens. The group bits count, so the error again names the dir and prints `chmod go+x <dir>`. After the `chmod go+x`, `stillsuit` starts.
    - With `~/projects/group` at mode 0700, run `stillsuit --add-dir ~/projects/group` in `~/projects/group/repo`. Pass: it starts, `pwd` shows the repo, and files in both dirs can be written.
    - After each run, step 5 is clean and stillsuit printed no `cleanup:` error.

24. [ ] Control socket gone after exit. Run `stillsuit` and check that `control.sock` and `session.json` exist in the session dir. Exit claude normally. Pass: the session dir is gone, so no `control.sock` is left. Repeat with Ctrl-C while the image builds (`stillsuit --rebuild-image`) and with SIGHUP to `stillsuit` in a session (`kill -HUP <pid>`). Pass: no `control.sock` is left and step 5 is clean.
25. [ ] Control channel unreachable from the container. In a session, run `find / -name control.sock -o -name session.json 2>/dev/null` and `ls ~/.local/state/stillsuit` in the container. Pass: nothing found, and the state dir does not exist in the container.
26. [ ] `exec` shell. Start `stillsuit` in a project dir and run `stillsuit exec` from a second terminal in any dir. Pass: `pwd` shows the project dir, `id` shows the uid and gid of the developer, `echo $TERM` and `echo $TERM_PROGRAM` are the values of the second terminal (`TERM_PROGRAM` only if it is set there), files created in the project dir are owned by the developer, and Ctrl-C and arrow keys work in the shell. Run `stillsuit exec -- ls -la` and `echo hi | stillsuit exec -- cat`. Pass: the output is right, and the exit code of `stillsuit exec -- sh -c 'exit 3'` is 3.
27. [ ] `exec` ends with the session. Open `stillsuit exec`, then end claude in the first terminal. Pass: the shell ends too and `stillsuit` in the first terminal exits without waiting. The exit code of `exec` is the one `podman` returns. Run `stillsuit exec` right after the first terminal started, before the container runs. Pass: exit code 1 and the message says that the container does not run.
28. [ ] Session menu on a terminal. Start two sessions in different dirs. Run `stillsuit ps`, then `stillsuit list`. Pass: `ps` shows both newest first, `list` shows a numbered menu with the same lines, Enter alone ends it with exit code 1 and Ctrl-C with 130. `stillsuit list -s <id prefix>` works with a prefix that fits one session, and `stillsuit list </dev/null` exits with 2 and says to use `-s`.

29. [ ] `add github` without a restart. Start `stillsuit` without a `github` section and with both GitHub levels of `current_repo` set to `no`. Run `gh repo view <o/r>` in the container, it is denied. Run `stillsuit add github <o/r> read` from a second terminal. Pass for each item:
    - `gh repo view <o/r>` works in the same session. The log has `control: add github` and `control: github rules`.
    - `stillsuit remove github <o/r>`, then `gh repo view <o/r>` is denied again with `no github rule matches`.

30. [ ] `add aws` refresh seen by `aws sts` in the container without restart. Start `stillsuit` with no AWS profile. In the session, `aws sts get-caller-identity` fails. Run `stillsuit add aws <p1>` from a second terminal. Pass for each item:
    - `aws sts get-caller-identity` works in the same session, with and without `--profile <p1>`.
    - `stillsuit add aws <p1>` again prints `Refreshed aws <p1>`, `stillsuit list aws` shows the new expiry, and the call still works.
    - `stillsuit add aws <p2>`: the call without `--profile` fails, with `--profile <p2>` it works.
    - `stillsuit remove aws <p2>`: the call without `--profile` works again, with `--profile <p2>` it fails.
    - Run `aws sso logout` on the host, then `stillsuit add aws <p1>` in a terminal: `aws sso login` starts once and the add works. With `</dev/null` it exits 1 and no login starts.
    - The session log has the `add aws` and `remove aws` lines and none of the keys or tokens. Compare on the host with `grep -c`, never inside the container.

31. [ ] `add ssh` in a session started without hosts. Use a test host you control with its key in `~/.ssh/known_hosts` on the host. Start `stillsuit` with no `ssh_hosts` and no `--ssh-host`. In the container, `ssh-add -l` fails. From a second terminal run `stillsuit add ssh <user>@<host>`. Pass for each item:
    - the command prints `Added ssh <user>@<host> keys=<n> cas=<m>` and exits 0. The log has the `host` line and `control: add ssh <user>@<host>`. `/etc/stillsuit/ssh/known_hosts` in the container has the host line.
    - in the container, without a restart, `ssh-add -l` lists the keys and `ssh <user>@<host> true` works.
    - `stillsuit add ssh <user>@<host>` again says it is already allowed. `stillsuit list ssh` shows the entry with `added`.
    - `stillsuit remove ssh <user>@<host>`, then `ssh <user>@<host> true` in the container fails with a host key error, and with `-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null` it fails with `Permission denied (publickey)`, because the filter denies the key list once no entry is left. The log has `control: remove ssh <user>@<host>`.
    - `stillsuit add ssh <user>@unknown.invalid` exits 1 with the same line as the preflight, and `list ssh` shows `none`.
    - start a session with `SSH_AUTH_SOCK` unset on the host. `stillsuit add ssh <user>@<host>` exits 1 and says that `SSH_AUTH_SOCK` was unset when the session started.
32. [ ] `HOME` volume. In a project without a mise config, note the output of `podman volume ls -q`. Start `stillsuit`. Pass for each item:
    - in the container, `stat -c '%a %u' "$HOME"` shows `700` and the developer's uid. `mkdir -p ~/x/y && touch ~/x/y/f` works.
    - `stat -f -c %T "$HOME"` in the container does not show `tmpfs`.
    - after exit, `podman volume ls -q` shows the same volumes as before.
    - after a `kill -9` of `stillsuit` and the next start, the sweep removed the old container and `podman volume ls -q` shows no extra volume.
33. [ ] `mise install` at start. In a project with a `mise.toml` that pins a small tool and a `mise.lock` from `mise lock`, run `stillsuit`. Pass: the output of the mise install step shows before claude starts, and the tool runs in the session without a further install. Break the `mise.toml`, for example with an unknown tool. Pass: the start ends with exit code 123 and a message that the mise install step failed, with the mise exit code. Restore the `mise.toml` and move `mise.lock` away. Pass: the start ends with exit code 123, and the line after the mise output says to run `mise lock` on the host. A project without a mise config starts with no mise output and no mise volume.
34. [ ] Shift-enter and copy in tmux. Use tmux 3.2 or later with the config from the README tmux section, start `stillsuit` in a tmux pane and run `echo $TERM_PROGRAM` in `stillsuit exec`. Pass: it prints `tmux`. In claude, shift-enter inserts a newline and does not send the prompt. Select text in claude with the mouse. Pass: the text is in the system clipboard.

35. [ ] `add dir` and `remove dir` without a restart. Run on Linux and on macOS with a rootless podman machine. Start `stillsuit` in a project dir. From a second terminal run `stillsuit add dir <dir>`. Pass for each item:
    - the command prints the added line and the claude hint. In the container, without a restart, the dir is there and a file created in it is owned by the developer on the host. claude sees it after `/add-dir`.
    - `stillsuit add dir <dir>` again exits 0 with the no-change line. `stillsuit list dir` shows the dir once with `added`.
    - `stillsuit remove dir <dir>`: the dir is empty in the container, and the host dir is unchanged. The log has the `add dir` and `remove dir` lines with the same mount id.
    - on macOS, a dir outside the machine shares exits 1 and says that the podman machine does not share it.
    - with a rootful podman machine on macOS, `add dir` exits 1 and says to start a new session with `--add-dir`.
    - Linux with the home dir on NFS, as in step 23: `add dir` of a dir under 0700 parent dirs works.
    - a host mount made after the pause process of podman started, for example a new mount under the home dir: `add dir` of a dir on it works, and the files of that mount show in the container.
    - after exit, step 5 is clean.

36. [ ] mise tool cache. Run on Linux and on macOS. Use a project with a `mise.toml` that pins a tool, for example gopls, and a `mise.lock` from `mise lock`. Pass for each item:
    - the first start fills the volume. `podman volume ls --filter label=stillsuit.mise.project` shows `stillsuit-mise-<hex>` with the project dir as label value, and `~/.local/state/stillsuit/mise/` has its `.stamp` and `.lock` files.
    - a second start downloads nothing. The install step and the start install finish in about a second, and the tool runs in the session.
    - in the session, `mise use` of another tool works. After exit and a new start, that tool is gone. The volume on the host does not have it.
    - `stillsuit --rebuild-mise` prints the refill line and installs again. With a session of the same project dir running, it exits 1 and names the container of that session. A plain start next to the running session prints the in-use warning and starts.
    - two starts in the same project dir with a cold volume: the second prints the wait line, waits for the first and then finds the tools in place.
    - Ctrl-C during the install step exits 130. No install container is left, and the next start refills the volume.
    - `stillsuit --rebuild-image`, then a start in this project: the start refills the volume. A start in a second project dir with a mise config refills its own volume too.
    - `stillsuit --rebuild` exits 2 and names the three new flags. `stillsuit --rebuild-mise` in a project without a mise config prints that there is no mise config and starts.
    - global tools, on Linux and on macOS. Put a tool, a setting, an env entry and a hook in `~/.config/mise/config.toml` and run `mise lock -g`. Start in a project without a mise config. Pass: the project gets a volume, the tool runs in the session, and the setting, env entry and hook are not there. `~/.config` in the session belongs to the developer, `mise use -g` fails, and a plain `mise use` and `mise install` of a new tool work.
    - global tools without the global `mise.lock`: the start exits 123 and the hint names `mise lock -g`. After `mise lock -g` the start works. A changed global tool version and `mise lock -g` make the next start install the new version without a wipe. With all global tools removed, nothing is mounted at `/etc/stillsuit/mise`.
    - a broken `~/.config/mise/config.toml`: the start prints a warning with the file and the line, and goes on without global tools. `~/.config/mise` as project dir or added dir exits 2, and so does a dir that `config.toml` links into.
    - delete or move a second project dir that has a volume, then run `stillsuit prune`. Pass: it prints that volume with its project dir and removes it, with its stamp and lock files. A volume of a running session stays. A second run prints nothing and exits 0.
    - Linux only: `stillsuit --add-dir "$(podman info --format '{{.Store.GraphRoot}}')"` exits 2 with the refused-dir message. So does `stillsuit add dir` of that dir in a running session. The same for `{{.Store.VolumePath}}`.

### Single checks

- [ ] Real Claude start test. Run `STILLSUIT_TEST_CLAUDE_TOKEN=<token from claude setup-token> go test -tags integration -run TestClaudeStartsWithoutPrompts -v ./internal/claudedir/`. Add `STILLSUIT_TEST_DUMP=1` to see the screen. Record the Claude Code version here and in [spec/container.md](spec/container.md), since the `~/.claude.json` keys are undocumented.
- [ ] Real AWS profile test. Run `STILLSUIT_TEST_AWS_PROFILE=<name> go test -tags integration ./internal/awscreds`. It runs `aws sts get-caller-identity` with only the written files and `HOME` pointed at an empty dir.
- [ ] Linux first start. Measure the first container start after an image rebuild. Podman chowns the image for `keep-id`. Record the time in [spec/container.md](spec/container.md).

### Real GitLab

Against a throwaway GitLab 19.2 or later with a test user. Run on macOS and on Linux.

- [ ] `glab auth login` with the token in the config file, then with `--use-keyring`. Pass: `stillsuit` gets the host token both ways. With a locked keyring the preflight fails with one clear line.
- [ ] A session with a `read` rule and a `write` rule. Pass: clone of both works, push to the `write` project works, push to the `read` project fails with 403, a project with no rule fails.
- [ ] `glab` reads, with `-R group/project` outside a clone. Pass: reads of projects, merge requests, pipelines and jobs work on a `read` and a `write` project.
- [ ] `glab mr create`, `glab mr update` and `glab mr note create`. Pass: they work on the `write` project and get 403 on the `read` project.
- [ ] A project with no rule and a project the developer cannot reach. Pass: any `glab` call on the first gets 403, on the second 404 "Project Not Found".
- [ ] `glab mr view --comments` and `glab mr note -m`. Pass: the first works, the second gets 403.
- [ ] `--assignee @me` and `--assignee <name>`. Pass: `@me` works, a name gets 403. The same for `--reviewer`.
- [ ] Issue commands, for example `glab issue list`. Pass: 403.
- [ ] `glab mr create` without `--target-branch` on GitLab CE. Pass: a warning, and the default branch is the target.
- [ ] The token goes only to the configured host. Run `glab` against another host, for example with `GITLAB_REPO` or `-R` naming it. Pass: the session token is not sent to that host.
- [ ] A clone whose git remote points at another host. Pass: `glab` refuses. Outside a clone, `-R group/project` works.
- [ ] A host under a context root, for example `"host": "gitlab.example.com/git"`. Pass: the mint, `git ls-remote`, a push and `glab mr list -R group/project` work. The session token goes only to URLs under `https://gitlab.example.com/git/`. `git@gitlab.example.com:group/project.git` is rewritten to the HTTPS form under the root.
- [ ] `glab auth status`. Pass: it says the host is not authenticated, and other commands work.
- [ ] `glab api graphql` with a query for a project with access and one without. Pass: the first works, the second returns `null`.
- [ ] The token is not in the agent env. Pass: `env` in the session has no `GITLAB_TOKEN`, and `glab` still works.
- [ ] A call with `glab` after the revoke or the expiry. Pass: 401.
- [ ] SSH remotes `git@<host>:` and `ssh://git@<host>/` work through HTTPS.
- [ ] A private CA in `proxy_ca_file`. Pass: the mint, git and `glab` in the session trust the host.
- [ ] Exit. Pass: the token shows as revoked in the GitLab token list and the record is gone.
- [ ] `kill -9` during a session, then start again. Pass: the old token is revoked and its record gone.
- [ ] Ctrl-C during the mint, for example with a slow network. Pass: no active `stillsuit-<session id>` token is left after the next start.
- [ ] An OAuth login of `glab`, with a session longer than 2 hours. Pass: the revoke at exit succeeds after the new `glab` read, and the record is gone.

### Real GitHub

Run `scripts/real-github-check.sh` from the host on macOS and on Linux, see the level above.

- [ ] Run the script on macOS. The script has not run against real GitHub yet.
- [ ] Check that `gh api graphql --input` sets a `Content-Type`. If it does not, the proxy returns 403 because it requires `application/json`. That is a FAIL of the rule. Record the header gh sent and fix the rules.
- [ ] Capture the real queries of `gh pr view` and `gh pr list`, and of `gh issue view` and `gh repo view` if the agent needs them, for example from the session log or a local logging proxy. Add them to the rules tests (`TestCheck`). The current `gh pr view` test query is not captured from a real run, so it may differ from what gh sends.
- [ ] Check the query string and path form that real git clients send through the proxy (`git clone`). The rule denies any extra query key.

## Test gaps

Known gaps in the automated tests:

- `TestSessionIntegration` has no fake `aws` with one profile. A real profile test exists only as the manual `TestRealProfile`.
- The git and gh script in `TestSessionIntegration` runs without an upstream proxy. A test-only upstream proxy on the host would cover that path.
- The image build behind an inspecting proxy cannot be shown by an automated test. The CA is in the store before the first download, and the store check shows it is there.

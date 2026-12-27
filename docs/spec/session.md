# Session

A session is one container run. Its scope comes from the config and the flags at start. While it runs, the developer can change its AWS profiles, GitHub rules, GitLab rules, SSH hosts, added dirs and egress list from the host, see [control.md](control.md). Changes end with the session. When `claude` exits, everything stillsuit set up is removed.

## Start

Steps run in this order. The cheap checks come first, so a missing login fails before the slow image build.

1. Refuse to run as root.
2. Find the host mise dir, the host global mise file and its lockfile, with symlinks resolved, see [container.md](container.md#host-global-tools). A symlink loop, or a target that cannot be resolved for another reason, ends the start with exit 1. Check the project dir and the added dirs, see [cli.md](cli.md#refused-dirs). The host mise dir and the symlink target dirs of the global files are refused dirs.
3. Open the session log.
4. Preflight, see [cli.md](cli.md). Read the remotes of the current repo and compare them with `pins.json`, see [current-repo.md](current-repo.md#pins). The rules play no part. This check runs first, and a pin error ends the start alone, before the other preflight checks. Check that the project dir and the added dirs are not a podman storage dir, do not contain one and do not lie inside one, see [cli.md](cli.md#refused-dirs). Check that no `ro` added dir has a mount below it: a host mount on Linux, a share of the podman machine on macOS, see [container.md](container.md#host-mounts-below-a-ro-dir). Check `proxy_ca_file`. With a `gitlab` section, read the GitLab host token from `glab`. With SSH hosts, check the host agent and look up the host keys, see [ssh.md](ssh.md). Check that podman is rootless and at least version 4.9, and that the `egress` list has an entry, see [egress.md](egress.md#start).
5. Print the warning of a git error, see [current-repo.md](current-repo.md#the-repo). On the first start in the dir, write its entry to `pins.json` and print the pinned remotes, in every config. Print one start line per GitHub repo of the current repo, with its level and the deciding rule or why it gets no access, and, without a `gitlab` section, the GitLab hint. See [current-repo.md](current-repo.md#output). Print the SSH remote warnings, see [current-repo.md](current-repo.md#ssh-remotes).
6. Remove containers and session dirs left by crashed runs (sweep, below).
7. Create the session dir and write the session record `session.json`, see [control.md](control.md#session-record). Check that the project, added dir and home paths can be mounted.
8. Get the GitHub token. With a `gitlab` section, using the host token from the preflight: revoke the tokens of dead sessions, mint the session token and write it to `gitlab/token` in the session dir, see [gitlab.md](gitlab.md). The `gitlab/` dir is created also when nothing is minted. The GitLab start lines of the current repo are printed after the project list. Then create `tfc/` in the session dir, also with no team. For each TFC team, read the personal token, run the account check, mint a team token and write its files, see [tfc.md](tfc.md#mint). A failed mint ends the start. One line per team goes to stderr. Then get the Claude token. The first run creates the Claude token, see [credentials.md](credentials.md). Then read the login of each configured MCP server and refresh an access token that is about to expire. A server without a valid login is skipped with a line on stderr, see [mcp.md](mcp.md#session-start).
9. Load or create the CA, then make sure the image exists and note its full image ID, see [image.md](image.md). After a build, remove the old images that no container uses, then the mise volumes with a stale stamp, see [image.md](image.md#old-images). Then open the listeners of the GitHub proxy, the SSH agent filter and, with an offered MCP server, the MCP proxy, in every session. Unless egress is open, write the policy, start the egress filter holder and wait until it is ready, see [egress.md](egress.md#start).
10. Read the host global mise file and its lockfile, see [container.md](container.md#host-global-tools). A file that cannot be used gives a warning on stderr and in the log, and counts as no global tools. With global tools, write the generated `mise/` and `mise-install/` dirs into the session dir. Then, with a mise config in the project dir or with global tools: take the mise volume lock, create the volume if it is missing, check if a container uses it, check the stamp, wipe the volume if needed, run the install step and write the stamp, see [container.md](container.md#mise-tool-cache). Unless egress is open, the install step joins the holder. The lock stays held.
11. Write the AWS files, empty with no profile, and the credentials for each profile.
12. With at least one offered MCP server, start the MCP proxy on its listener from step 9, see [mcp.md](mcp.md#session-start). Then prepare the Claude dir, see [container.md](container.md).
13. Start the GitHub proxy on its listener from step 9, see [github-proxy.md](github-proxy.md).
14. Write the session `ssh/` dir and start the SSH agent filter on its listener from step 9, also with no SSH host, see [ssh.md](ssh.md).
15. Write the grants mirror `info/list.txt`, where a failed write ends the start with exit 1, see [control.md](control.md#list). Start the control channel, see [control.md](control.md#control-channel).
16. Merge the mounts and env of all parts. Two mounts at the same path, or one env var with two values, is an error. On Linux and NFS, check that each nested mount can reach its target, see [container.md](container.md#nfs).
17. Start the container, by the image ID from step 9. Unless egress is open, it joins the holder.
18. Once the container runs, release the mise volume lock of step 10. If `podman run` returns before the container is seen running, the lock is released then. Run the dir mount helper once. It records the mount namespace of the container and the mount ids of the start dirs, see [container.md](container.md#record-at-start). A failure goes to the session log and does not end the start.
19. Wait for the container to end.

## Stop

Runs when `claude` exits, on a signal, and after a failed start. In this order:

1. Mark the session as ending: always create the empty file `stopping`. Then close the listener of the control channel if there is one, see [control.md](control.md#control-channel). A change that is still running is finished or undone first. For a GitLab change the stop cancels its HTTP calls, so it does not hold up the exit. An `add gitlab` is then undone. A `remove gitlab` fails closed and deletes the token file. Step 4 revokes every token that was minted or may have been minted, by its record. Later requests fail.
2. Remove the session container with its `HOME` volume (`podman rm -f -v --ignore`), see [container.md](container.md#home-dir). It is registered before the container starts, so a container that podman left behind after an error is removed too. This also ends every `exec` process.
3. Stop the SSH agent filter, the GitHub proxy and the MCP proxy. Each closes its listener and all open connections. After that, remove the container of the mise install step, release the mise volume lock and remove the egress filter holder, in this order. The install container is registered like the session container, and a Ctrl-C or failed start during the install step leaves it for this point. It is removed by name with `podman rm -f -v`, see [container.md](container.md#install-step). The mise volume stays. The holder goes last, because podman refuses to remove it while a container uses its namespace.
4. Delete every TFC team token of the session, see [tfc.md](tfc.md#delete). A failed delete prints one line and the token stays valid until it expires. Then revoke every GitLab token of the session that has a token record, also a pending one. Normally that is the current token. A failed revoke keeps the token record for the next start, see [gitlab.md](gitlab.md#revoke-at-exit).
5. Delete the session dir. The lock is released before the lock file is deleted, see [Session dir](#session-dir):
   1. Delete everything in the dir except `.lock` and `stopping`, while the lock is held.
   2. Delete `stopping`, still while the lock is held. It goes last, so a command that finds the lock held sees an ending session, not a starting one.
   3. Release the lock.
   4. Delete `.lock` and the dir. A file or dir that is already gone counts as deleted.
6. Close the log file. The log is kept.

A failing step undoes only what was set up before it. A failing cleanup step does not stop the others. Its error is printed.

Guarantee: after exit there is no container, also no install step container and no egress filter holder, no `HOME` volume, no listening proxy, agent filter or control channel, no change made during the session, no active GitLab session token unless its revoke failed, no TFC team token unless its delete failed, and no session dir. The mise volume of the project dir and its stamp stay on purpose. This is checked by hand, see [../testing.md](../testing.md).

One exception on NFS: another stillsuit process can have `.lock` open in the short gap between steps 5.3 and 5.4. This can be a session start or the lock probe of any command, such as `ps` or `add`. Deleting `.lock` then leaves a hidden `.nfs` file, and the dir stays behind. The `.nfs` file goes away when the other process closes the file. A later sweep then removes the dir by the rule for a dir with no lock file.

## Signals

- Before the container starts, Ctrl-C (SIGINT) aborts the start, cleans up and exits 130.
- SIGTERM and SIGHUP end the session before and after the container started. The exit code is 128 plus the signal number. After the container exits, a second signal ends the process even while cleanup runs.
- While the container runs, stillsuit ignores SIGINT. With a terminal, podman puts it in raw mode and Ctrl-C reaches claude as a key press. Without a terminal, podman gets the signal and forwards it.
- SIGHUP is passed on to podman.
- A signal during the GitLab revoke in the stop step aborts the revoke and keeps the token record. The next start revokes, see [gitlab.md](gitlab.md#revoke-at-exit).
- The second-signal rule also covers the undo or the failed remove of a running GitLab change in stop step 1. The token records of the session stay, and the next start revokes them.
- On SIGTERM stillsuit signals podman. If podman does not stop within 10 seconds, it is killed. The container is removed in the stop step.

## Session dir

- `~/.local/state/stillsuit/sessions/<random>`, mode 0700. The `<random>` part is the session id. It names the container label and the GitLab token. The state dir is mode 0700 too. The `claude/` dir inside is mode 0711, see [container.md](container.md#nfs).
- It is under the home dir, not the system temp dir, because podman machine on macOS does not share the temp dir.
- It holds the generated files: the `aws/` dir, the `egress/` dir with the policy file (not with open egress), the GitLab `gitlab/` dir, the `ssh/` dir, the `mise/` and `mise-install/` dirs (only with global tools, see [container.md](container.md#host-global-tools)), `claude.json`, the managed settings, the `claude/` base dir and the empty `claude-memory/` dir.
- It also holds `session.json` and the control socket `control.sock`, see [control.md](control.md). Neither is mounted. The session dir itself is never mounted, only the entries listed in [container.md](container.md#mounts).
- Deleted at exit.
- A lock (`flock` on `.lock` in the dir) is held for the whole session. A dead process frees it, which marks the session as dead.
- After a new session takes the lock, it checks that `.lock` is still the file it locked: the file at that path has the same inode, and the locked file has a link count above 0. Otherwise a sweep or a stop deleted `.lock` in between. The new session then gives up that dir and creates a new one.
- Whoever deletes a session dir, the session itself or the sweep, releases the lock before it deletes `.lock`. On NFS, deleting a file that is still open leaves a hidden `.nfs` file behind, and then the dir cannot be removed.

Releasing the lock first is safe:

- When the session releases it, the container is gone and the control channel, the proxy and the agent filter are stopped. Nothing in the dir is still in use.
- A sweep that finds the lock free in this gap deletes the same dir. Both want it gone, and neither fails on a file that is already gone.
- A new session that locks `.lock` in this gap fails the check above and moves to a new dir. It never runs on a deleted lock file.

If deleting some files fails, or another process still has `.lock` open on NFS, the dir stays behind. It has no lock file then, so a sweep removes it once it is older than 1 minute.

## Sweep

At every start, before the new session exists:

1. Remove containers that carry the label `stillsuit.session=<id>` where the session of that id is dead. This includes containers of the mise install step, which carry the session label too. Their `HOME` volume goes with them (`podman rm -f -v`). The mise volume is not anonymous and stays. Egress filter holders, known by the role label `stillsuit.role=egress-filter`, go last, after the containers that join them.
2. Remove session dirs that are dead, in the same order as the stop step: everything except `.lock` while the sweep holds the lock, with `stopping` last, then release the lock, then delete `.lock` and the dir.

A session is dead when its dir is gone, its lock is free, or the dir has no lock file and is older than 1 minute. A live session in another project is never touched, because its lock is held. Sweep errors are only logged. On systems without file locks the sweep does nothing.

If a run crashes (for example `kill -9`), the next run removes the leftover dir and container with its volume. The GitLab token of a crashed session is revoked later in the start, from its token record, see [gitlab.md](gitlab.md#cleanup). The sweep itself does not call GitLab.

## Logs

- `~/.local/state/stillsuit/logs/<time>-<random>.log`, mode 0600, in a dir with mode 0700. One file per run.
- It is outside the session dir, so it survives the cleanup.
- Unless egress is open, the deny log dir `<time>-<random>-egress/` sits next to it and is kept too, see [egress.md](egress.md#logging).
- On an error stillsuit prints the log path.
- It holds the session steps, the start lines, ignored remotes and placeholder sets of the current repo (see [current-repo.md](current-repo.md#output) and [current-repo.md](current-repo.md#placeholders)), the GitLab token id, name and projects (see [gitlab.md](gitlab.md#logging)), the GitHub proxy decisions (see [github-proxy.md](github-proxy.md)), the SSH agent filter decisions (see [ssh.md](ssh.md#logging)), the AWS profile names with expiry times, the TFC team names, token ids, descriptions and expiry times (see [tfc.md](tfc.md#output-and-logging)), the changes made through the control channel (see [control.md](control.md#logging)), the MCP lines (see [mcp.md](mcp.md#logging)), the Claude dir notes, the mise volume steps (see [container.md](container.md#refill)), the egress list and the ready line of the filter (see [egress.md](egress.md#logging)), the global tools line and the warning for a host global mise file that cannot be used (see [container.md](container.md#host-global-tools)), and the container start and exit.
- It never holds a token, a TFC token, the proxy password, the agent filter password, SSH sign data, AWS secrets, an MCP token, the MCP client secret or the MCP session key.
- Logs are not rotated.

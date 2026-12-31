# Container

The container runs `claude` from the [image](image.md) with the project dir and the added dirs mounted. Every run starts from the image. Nothing survives except the mounted host dirs. Dirs can be added and removed while it runs, see [Dirs in a running session](#dirs-in-a-running-session).

## Run settings

| Setting | Value | Why |
| --- | --- | --- |
| `--rm`, `--init` | always | no leftover container or `HOME` volume, signals reach claude and zombies are reaped |
| `--userns=keep-id` and `--user UID:GID` | host user | files in the project belong to the developer. Without `--user` the image default (root) wins |
| `--cap-drop=ALL` | always | no capabilities |
| `--security-opt=no-new-privileges` | always | no privilege gain. The image has no sudo and no podman socket is mounted |
| `--http-proxy=false` | always | stillsuit sets the proxy env itself, podman must not copy the host values |
| `--name stillsuit-<random>` | always | stillsuit removes the container by name |
| `--label stillsuit.session=<id>` | always | the sweep finds containers of dead sessions |
| `-i` | always | |
| `-t` | only if stdin and stdout are both terminals | with a pipe the output would get CRLF and escapes |
| `--workdir <project>` | the resolved project path | |
| `--network container:<holder>` | always, except with [open egress](egress.md#what-it-does), in place of the network args of [Linux](#linux) | the container gets the network of the egress filter, see [Network](#network) |
| image | the full image ID from the image check at start, not the tag | the mise install step and the session run the same image, see [Install step](#install-step) |

Claude Code runs in auto mode. It does not prompt, but a classifier blocks risky actions. The container is the boundary. Auto mode is a second layer.

## Home dir

`HOME` is the host home path. The path is the same inside, because Claude Code keys project history on it and git worktrees use absolute paths.

The path does not exist in the image. `HOME` is an empty anonymous volume, owned by the developer, and the mounts below sit on top of it. So there is no `.gitconfig`, no shell dotfile and no host config in `HOME`. Other dirs that podman would create as implicit parents of a mount (for example `~/.cache` for a mount at `~/.cache/x`) would be root-owned. Direct children of `HOME` that are mount points are fine. A project dir or added dir under `~/.local` or `~/.cache` makes that dir unwritable for the developer. Then `mise install` cannot create its data, state or cache dir. This holds for the start install and for the [install step](#install-step), which mounts the project dir under an empty `HOME` volume too. The start fails with exit 123, see [mise install](#mise-install). Layouts like `~/projects/x` or `~/src/x` are not affected.

The volume:

- podman creates it at start from `--mount type=volume,destination=<home>,U=true`. With no source, the volume is anonymous.
- `U=true` makes the developer its owner. Nothing could chown it later, because the container runs as the developer with all capabilities dropped.
- It is mode 0700. podman has no mode option for a volume and creates it with mode 0755. The start script sets 0700 before anything else runs, see [Command](#command).
- Writes to `HOME` go to disk, not to RAM. Tool caches such as the Go build and module caches land there. On Linux the disk is the podman volume dir of the developer. On macOS it is the disk of the podman machine.
- It has no size limit.
- It lives as long as the container. `--rm` removes it with the container when the container exits. The stop step and the sweep remove the container with `podman rm -f -v`, so the volume goes too, see [session.md](session.md#stop).

Accepted risks:

- A volume can stay behind when its container is removed without `-v`, for example by hand after a crash. podman cannot label an anonymous volume, so stillsuit does not look for it. `podman volume ls --filter dangling=true` lists the volumes that no container uses. `podman volume rm <id>` removes one.
- A session can fill the disk, on macOS the disk of the podman machine.

## Command

The container runs the start script `/usr/local/bin/stillsuit-ssh-start` in front of `claude` in every session. In this order it:

1. sets `HOME` to mode 0700, see [Home dir](#home-dir)
2. creates `~/.terraform.d` and the link `credentials.tfrc.json -> /etc/stillsuit/tfc/default.tfrc.json`, see [tfc.md](tfc.md#in-the-container). On failure it prints a warning and goes on
3. starts the SSH relay and waits up to 5 seconds for its socket, see [image.md](image.md#the-ssh-relay)
4. runs `mise install` when the project dir has a mise config or there are global tools, see [mise install](#mise-install)
5. runs `claude` and the args in its place. `claude` gets the claude args, see [cli.md](cli.md)

With no SSH host the relay still starts, so a later `add ssh` works. stillsuit passes `required` as the first argument when the session has SSH hosts at start, and `optional` when it has none. When the relay does not start, the script exits 122 with `required`, before claude runs. With `optional` it prints a warning and goes on.

If the mode of `HOME` cannot be set, the script prints a warning and goes on.

## mise install

The start script runs `mise install` before claude when the project dir has a mise config or the session has global tools. So tools pinned in the project, and the global tools of the host, are there from the first prompt. For example the Claude Code LSP plugin needs gopls.

Before the session starts, a separate install step fills a mise volume for the project dir, see [mise tool cache](#mise-tool-cache). With a current volume the start install has nothing to do. It still runs, with the same rules as below.

- The project dir has a mise config when it holds one of these files: `mise.toml`, `mise.local.toml`, `.mise.toml`, `.mise.local.toml`, `mise/config.toml`, `.mise/config.toml`, `.config/mise.toml`, `.config/mise/config.toml`, `.config/mise/mise.toml` or `.tool-versions`.
- Only the project dir is checked, not its parents and not the added dirs. A project with only other mise files, such as `conf.d` fragments, gets no install.
- Global tools are there when `/etc/stillsuit/mise/config.toml` exists, see [Host global tools](#host-global-tools). Then it runs also without a project mise config.
- Without a mise config and without global tools nothing runs and nothing is printed.
- It runs in the project dir in both cases, in the foreground, as `mise install >&2`. Its output goes to the terminal on stderr. stdout stays for claude.
- It runs after the SSH relay started and before claude.
- It runs with `MISE_CEILING_PATHS` set to the parent of the project dir. So mise reads no config above the project dir. The variable is set for this command only, not in the session env.
- If it fails, the script exits 123 and claude does not run. stillsuit prints that `mise install` failed, see [cli.md](cli.md#exit-codes).
- If mise exits with a code above 128, the script exits with that code instead of 123. Such a code means mise ended on a signal, for example Ctrl-C or SIGTERM during the install.
- There is no flag to skip it.

Trust:

- mise loads a project config that can run code only when the config is trusted. Without a terminal it fails instead of asking.
- stillsuit sets `MISE_TRUSTED_CONFIG_PATHS` to the resolved project dir. mise then trusts the config files at or below it without asking.
- Every dir at or below the project dir is trusted. This includes added dirs inside the project dir and git worktrees under `.claude/worktrees/`.
- Other added dirs are not in the list.
- `mise install` also trusts every config it loads, also configs in parent dirs. The ceiling above keeps the start install to the project dir. So an added dir that contains the project dir stays untrusted.
- This grants nothing new. The agent can run `mise install` and trust any config itself.

Costs, accepted for now:

- Tools that the session installs itself, for example with `mise use`, are lost when the container ends. The tools of the project config last in the mise volume. A cold volume, for example after an image build, downloads them again.
- mise connects directly and has anonymous GitHub rate limits, see [image.md](image.md#contents). A start that hits the limit fails.
- The project config decides what is installed, and the agent can write it. The install runs in the container, like anything the agent runs.
- The project config can also come from upstream content, such as a fetched branch or a cloned repo. It can run code at every start, before the user types anything. In the start install that code has the session env: the Claude token, access through the GitHub proxy and the GitLab token. It still runs inside the container.
- More risks of the tool cache are in [Accepted risks](#accepted-risks).

## mise tool cache

Each project dir with a mise config or host global tools gets its own named volume for `/opt/mise`. A separate install step fills it before the session starts, without any session secret. The session sees the volume through a podman overlay, so nothing it writes there survives. A warm start then finds every tool in place.

### mise volume

- Name: `stillsuit-mise-<12 hex>`. The hex is the start of a sha256 over the resolved project dir, the same path that `MISE_TRUSTED_CONFIG_PATHS` gets.
- One volume per project dir. Volumes are never shared across project dirs. Two worktrees of one repo are two project dirs and get two volumes.
- Label `stillsuit.mise.project=<resolved project dir>`. It is set at creation. Prune uses it to find the volumes and their project dirs.
- stillsuit creates the volume at start, with `podman volume create`, when the project dir has a mise config or there are global tools, and the volume does not exist. The stamp does not change.
- The stop step and the sweep remove containers with `podman rm -f -v`. `-v` removes anonymous volumes only, so the mise volume stays.
- The image dir `/opt/mise` is empty, root-owned and mode 0777. On the first mount of a new, empty named volume, podman copies the image dir into the volume. It also gives the volume root the owner and mode of the image dir, so the run user can write it in the install step. The install step does not pass `nocopy`. A wipe creates a new volume, so this holds after a wipe too.

The stamp:

- The volume carries a stamp: the ID of the image it was filled under. The image ID is the full podman image ID of the image the session runs. It changes on every build, also when the tag stays.
- The stamp is a host file, `~/.local/state/stillsuit/mise/<volume name>.stamp`, next to the lock. Only stillsuit writes it. It is readable without a container, also on macOS.
- A stamp inside the volume would be forgeable by the install step. A volume label cannot change after creation, so it cannot say "filled successfully".
- A stamp is stale when no existing image with a `stillsuit:` tag has its ID. A missing stamp counts as stale. This needs no config, so the prune command can use it too.
- Drift between stamp and volume is harmless. A volume removed by hand comes back empty with no stamp and is filled again.

Without a mise config in the project dir, by the file list and the rule of [mise install](#mise-install), and without global tools:

- no volume is created, no lock is taken and no install step runs
- nothing is mounted at `/opt/mise`. The session gets the empty image dir
- an existing volume of this project dir is not touched. Prune removes it later by its rules, see [image.md](image.md#old-images) and [control.md](control.md#prune)

Tests never touch real volumes or real lock and stamp files:

- Test volumes use the prefix `stillsuit-test-mise-` and the label `stillsuit-test.mise.project`, like the `stillsuit-test:` images. Prune in tests sees only these. The stale rule there looks at `stillsuit-test:` images.
- Tests use their own state dir for lock and stamp files.

### Install step

At every start with a mise config or global tools, a separate container runs `mise install` into the volume. Then it exits. With a current volume and no config change it has nothing to do and takes a fraction of a second.

It runs after the image check and the cleanup of old images and volumes. The AWS files do not exist yet. The listeners of the GitHub proxy and the SSH agent filter are open, but they do not serve yet. See [session.md](session.md#start) step 10.

Container:

- the image ID checked at start, not the tag. The session container uses the same ID
- the same run settings as the session: `--rm`, `--init`, `--userns=keep-id`, `--user UID:GID`, `--cap-drop=ALL`, `--security-opt=no-new-privileges`, `--http-proxy=false`, the session label and a random `stillsuit-` name. So the sweep removes a container left by a crashed start
- no stdin and no `-t`. Its stdout and stderr both go to the stderr of stillsuit, as the start install does
- the same network settings as the session, so an upstream proxy on the host loopback works, see [Network](#network). It joins the egress filter holder like the session and reaches the same targets. See [egress.md](egress.md#start) for a failed install
- `--workdir` is the resolved project dir
- it runs `mise install` directly, not the start script

The install container is registered for removal before it runs, like the session container. On Ctrl-C or a failed start during the install step, the stop step removes it by name with `podman rm -f -v`, see [session.md](session.md#stop).

Mounts:

| Host | Container | Mode |
| --- | --- | --- |
| empty anonymous volume, `U=true`, removed with the container | `HOME`, the host home path | rw |
| the project dir, symlinks resolved | same path | ro |
| the mise volume | `/opt/mise` | rw |
| session `mise-install/`, only with global tools, see [Host global tools](#host-global-tools) | `/etc/stillsuit/mise` | ro |

Nothing else is mounted. The host mise dir and the host files are never mounted, only the generated copy. No added dirs, no `~/.claude`, no session dir files, no AWS, GitLab or SSH files.

The project dir stays ro. So the install step runs mise in locked mode, `MISE_LOCKED=1`:

- mise installs the versions and URLs from `mise.lock` and never writes the lockfile. By default mise writes it after every install, which fails in the ro dir.
- A project with a mise config needs a complete `mise.lock` that covers the container platform, `linux-x64` or `linux-arm64`. mise reads `mise.lock` next to the config, also next to `.mise.toml`. `mise lock` on the host writes it, by default for a set of common platforms that includes both Linux ones.
- Global tools need entries in the host lockfile for the container platform, see [Host global tools](#host-global-tools). `mise lock -g` on the host writes it. Global tools get the same checksum check as project tools.
- Without a lockfile, or with a tool or the platform missing from it, mise fails. The start ends with exit 123 and starts no session, as for any failed install step. A config without tools needs no lockfile.
- stillsuit has no host check for the lockfile. mise finds the lockfile by its own rules, and only mise can tell if it is complete.

The start install in the session is not locked. There the project dir is rw, and mise may write `mise.lock` as on the host.

Env:

- `HOME`, the host home path
- `MISE_TRUSTED_CONFIG_PATHS`, the resolved project dir
- `MISE_CEILING_PATHS`, the parent of the project dir
- `MISE_LOCKED=1`, see above
- `MISE_CONFIG_DIR`, `/etc/stillsuit/mise`, only with global tools
- the upstream proxy variables, by the same rules as the session, see [Upstream proxy env](#upstream-proxy-env)
- the image env, such as `MISE_DATA_DIR` and `PATH`

No session secret reaches it. No Claude token, no GitHub proxy URL or password, no GitLab token, no SSH agent filter address or password, no git config. The GitHub proxy and the SSH agent filter do not serve yet at this point.

The trust and ceiling rules are the same as for the start install. Implicit parent dirs under `HOME` are root-owned here too. So a project dir under `~/.local` or `~/.cache` fails the install step, as it fails the start install, see [Home dir](#home-dir).

### Lock

stillsuit holds a host lock per volume while it works on the volume. Two cold installs into one volume at once can leave a tool half installed, and mise then counts it as installed.

- File: `~/.local/state/stillsuit/mise/<volume name>.lock`, `flock`, in a dir with mode 0700.
- It is taken before the in-use check and the stamp check. It is held through the wipe, the install step and the stamp write, until the session container runs.
- "Runs" means: the check of [session.md](session.md#start) step 18 sees the container running (`podman container inspect`, `State.Running`). If `podman run` of step 17 returns first, the lock is released then.
- Holding it until then means a second start always sees the first session container when it checks if the volume is in use.
- A start in another project dir uses another lock and never waits.
- If the lock is held, stillsuit prints one line on stderr that it waits for another start of this project to fill the mise volume. It waits without a time limit. Ctrl-C ends the start with 130, as any Ctrl-C during the start.
- If the lock file cannot be created or opened, or the lock call fails, the start ends with exit 1. This also covers file systems without locks. The message names the lock file.
- A failure to create the volume is exit 1 too. The message names the volume and shows the podman stderr.
- After a start takes the lock, it checks that the file at the path is still the file it locked, as for the session lock in [session.md](session.md#session-dir). Prune may have deleted it. The start then locks the new file.

### Refill

Under the lock, in this order:

1. Check if a container uses the volume, with `podman ps -a --filter volume=<name>`. Any container counts, running or stopped. Mostly it is a running session of the same project dir. podman cannot remove a volume that a container uses, also a stopped one, and changing the lower dir of a live overlay is undefined.
   - Plain start: skip all steps below. Print a warning on stderr that a container uses the volume, with its name, and start on the volume as it is. The stamp stays unchanged. The start install in the session fills gaps in its overlay.
   - `--rebuild-mise`: exit 1. The message says that a container uses the volume and names it. It asks to end that session or remove the container. Stopping it does not help.
2. Read the stamp. If it differs from the image ID of this start, or is missing, or `--rebuild-mise` is given, wipe the volume: remove it with `podman volume rm` and create it again with its label. stillsuit prints one line on stderr that the mise volume is filled again, and why. A volume created at this start is empty already. It is not wiped and gets no such line. With `--rebuild-mise` it gets one line on stderr instead, that the volume is new and filled for the first time.
3. Delete the stamp.
4. Run the install step.
5. If it succeeds, write the image ID as the stamp.

So any failed or interrupted install leaves no stamp, and the next start wipes and refills the volume. An image rebuild from any project invalidates every project's volume. Each volume is refilled at the next start in its project dir, not before.

Failures:

| Case | Exit | Message |
| --- | --- | --- |
| `mise install` in the install step exits with 1 to 128, except 125 to 127 | 123 | says that the mise install step failed, with the mise exit code. One hint line after the mise output says that a complete `mise.lock` is needed for the container platform and names the lock command that fits, see [Host global tools](#host-global-tools). No session starts. This includes a global tool without a lockfile entry |
| mise in the install step exits above 128 | that code | as above. Such a code means a signal, for example Ctrl-C |
| `podman run` of the install step exits 125, 126 or 127 | that code | a podman error, see [cli.md](cli.md#exit-codes) |
| the lock cannot be taken, or the volume cannot be created or removed for the wipe | 1 | names the lock file or the volume, with the podman stderr |
| `--rebuild-mise` while a container uses the volume, running or stopped | 1 | says that a container uses the volume and names it. It asks to end that session or remove the container |
| Ctrl-C while waiting for the lock or during the install step | 130 | as any Ctrl-C during the start |

- A failure from Refill step 3 on leaves the stamp missing. The next start wipes and refills. An earlier failure leaves the stamp as it was.
- The message of a failed install step is distinct from the message of a failed start install in the session. Both use 123. The message of the start install shows also when the project has no mise config but global tools.
- On every error the session log path is printed, as for every start error.
- The session log gets one line each for: the in-use check result, the stamp check result, a wipe, the install step exit code and the stamp write. It also gets the global tools line, see [Host global tools](#host-global-tools).

### Session mount

The session mounts the volume at `/opt/mise` with podman's overlay option `:O`.

- Reads see the volume. Writes go to a throwaway upper layer that ends with the container.
- `mise install`, `mise use` and new tools work in the session. Nothing of it survives. The next session sees the volume as the install step left it.
- A plain read-only mount does not work. Every writing mise command fails, also `mise install` with nothing to do, because it always reshims.
- If podman rejects `:O`, the start fails with the podman error. There is no fallback to a rw mount or to no volume.
- With global tools, the session also mounts session `mise/` at `/etc/stillsuit/mise`, ro, and gets `MISE_CONFIG_DIR`, see [Host global tools](#host-global-tools).

### Host global tools

stillsuit takes only the `[tools]` table of the host global mise config file. No settings, env, hooks, tasks or any other table of it is passed on. The entry of stillsuit itself is left out. The options of each tool entry pass as written.

stillsuit reads the host file itself, with a TOML library. It runs no mise on the host, so the host needs no mise for the global tools.

The host file:

- With `MISE_GLOBAL_CONFIG_FILE` set on the host, that file.
- Otherwise the first of `config.toml`, `mise.toml` and `config.local.toml` that exists in the host mise dir. This is the file `mise config get -g` reads.
- The host mise dir is the dir of `MISE_GLOBAL_CONFIG_FILE` if set. Else `MISE_CONFIG_DIR` if set, else `$XDG_CONFIG_HOME/mise` if `XDG_CONFIG_HOME` is set, else `~/.config/mise`. An empty or relative value counts as unset.
- macOS uses the same rules. mise uses `~/.config/mise` there too, not `~/Library`.
- Symlinks are followed, see the symlink rules below.
- `conf.d/*.toml` is not read, and no second file is merged in.

stillsuit finds the host mise dir, the host file and its lockfile at step 2 of the start, for the refused dir check, see [session.md](session.md#start). `add dir` in a running session finds them again for its check.

The host lockfile:

- It is `mise.local.lock` when the name of the host file ends in `.local.toml`, else `mise.lock`. `mise lock -g` writes these names.
- It lies in the dir of the host file as named, not in the dir of a symlink target. mise writes it next to the symlink.

Symlinks of the host file and the host lockfile:

- A chain of symlinks is followed to the end.
- A broken symlink counts as missing. For the host file, the lookup goes on to the next name.
- A symlink loop, or a target that cannot be resolved for another reason, ends the start with exit 1. The message names the path. `add dir` exits 1 the same way.

Reading the host file:

- No host file: no global tools. Nothing is printed.
- A file without a `[tools]` table, or with an empty one: no global tools. Nothing is printed.
- The entry `github:apweisskopf/stillsuit` is dropped, in any case of letters. stillsuit has no use in the containers, and without a Linux arm64 release the locked install would fail on arm64. The host file and the lockfile copy stay as they are.
- A table with no other entry counts as empty. The host lockfile is then not read.
- A file that cannot be read or parsed, or whose `tools` key is not a table: stillsuit prints one warning on stderr and in the log. The start goes on without global tools.
- The warning names the file and, for a parse error, the line number. stillsuit builds the text from these two only. It never shows the error text of the TOML library, because that can quote the file content.
- Otherwise the remaining entries of the `[tools]` table are the global tools.

The generated files, in the session dir:

- `mise/config.toml` holds one `[tools]` table with the global tools. There is no other filter. Values and options keep their values. Comments and formatting of the host file are not kept.
- Tool names are written as TOML keys, quoted where TOML needs it, for example `"npm:@scope/pkg"`.
- Tool entries and option keys may come out in another order than in the host file. Lists keep their order, because the first version of a list is the default.
- `mise-install/` holds the same `config.toml` and a copy of the host lockfile, if there is one. The copy is named `mise.lock`, whatever the host name, and has the same bytes.
- The dirs are mode 0700 and the files mode 0600, as the other session dir files. The containers run as the developer's UID, so they can read them.
- Without global tools, no file is written and no lockfile is copied. Then nothing below is mounted or set.
- If a file cannot be written, the start ends with exit 1. The message names the file.
- If the host lockfile exists but cannot be read, the start ends with exit 1. The message names the file.

When stillsuit reads the host file:

- It reads the host file and the lockfile at step 10 of the start, before the volume lock, see [session.md](session.md#start).
- A host file with a warning counts as no global tools everywhere below. That includes the `--rebuild-mise` line for a project without a mise config.

Mounts and env:

- The install step mounts `mise-install/` at `/etc/stillsuit/mise`, ro.
- The session mounts `mise/` at `/etc/stillsuit/mise`, ro. It has no `mise.lock`. An unlocked `mise install` in the session that installs anything fails when a `mise.lock` sits in the ro dir, because mise rewrites it.
- Both containers get `MISE_CONFIG_DIR=/etc/stillsuit/mise`. mise then loads `config.toml` as its global config. It trusts it without `MISE_TRUSTED_CONFIG_PATHS`, and `MISE_CEILING_PATHS` does not block it.
- The mount is outside `HOME`. So `~/.config` in the container stays an ordinary dir of the developer.
- The agent cannot change the files. The session dir is not mounted, and this mount is ro.
- In the session, `mise use -g` fails, because the global config is ro. A plain `mise use` writes the project config as before.
- A change of the host file during a session reaches the next start.

Lockfile:

- The install step runs with `MISE_LOCKED=1`, so every global tool needs an entry in the host lockfile for the container platform. `mise lock -g` on the host writes it.
- Global tools without a host lockfile, or with an entry or the platform missing from it, fail the install step like any unlocked project tool. The start ends with exit 123 and starts no session.
- stillsuit has no host check for the lockfile, as for project tools. Only mise can tell if it is complete.
- The session does not see the global lockfile.

The exit 123 hint line names the lock command that fits:

- with a project config only: `mise lock`
- with global tools only: `mise lock -g`
- with both: `mise lock` and `mise lock -g`

The hints for global tools also say that a tool for the host only needs the `os` option in its entry. A global tool that does not install in the container fails the install step in every project.

The stamp:

- It stays one line, the image ID. The global tools are not part of it.
- A change of the global tools does not wipe the volume. The install step at the next start of each project installs new or changed global tools, as it does for project tools.
- A removed global tool, or the old version of a changed one, stays in the volume until the next image rebuild, `--rebuild-mise` or prune.

A project dir without a mise config, with global tools, gets a volume, the lock, the install step and the session mount, as with a project config. Otherwise the global tools would install on every start without a cache.

`--rebuild-mise` prints the line that the project dir has no mise config only without a mise config and without global tools. With global tools only, it wipes and refills the volume like with a project config.

The session log gets one line with the host file and the global tool names. Values are not logged. The warning for a host file that cannot be read or parsed goes to the log too.

The host mise dir and the symlink target dirs of the host file and the host lockfile are refused dirs, see [cli.md](cli.md#host-global-mise-dirs).

### Accepted risks

- The agent can write a mise config or a script it runs. That shapes the volume at the next start. The install step runs it without secrets, and only this project dir's volume is affected.
- The start install in the session still loads the project config with the session env. So the secret exposure of [overview.md](overview.md#accepted-risks) stays the same. What changes: the result of the install step now lasts across sessions of the project dir.
- A binary planted in the volume survives `git clean -fdx` and a fresh checkout in the same dir. `--rebuild-mise` or a new image removes it.
- Every project dir with a mise config leaves a volume until prune removes it. There is no automatic prune at a start without a build.
- An image rebuild makes the next start in every project a cold install, with the anonymous GitHub rate limit of mise.
- A long cold install of one start makes a second start in the same project dir wait.
- A plain start skips the install step while a container uses the volume, mostly a running session of the same project dir. It starts on the volume as it is, even with a stale stamp. A stopped container left behind keeps the volume in this state until it is removed.
- `GOMODCACHE` and `GOCACHE` stay in `HOME` and are lost with it. They only matter when a tool that builds from source changes version.
- The image removal race gets wider, see [image.md](image.md#old-images).
- A project with a mise config and tools needs a complete `mise.lock` for the container platform. Without one no session starts. The hint names the fix. A lockfile made only for the host platform fails too.
- The hint follows every failed install step, also when the lockfile is not the cause.
- A global tool that does not install in the container, for example a macOS-only tool, fails the install step in every project with exit 123. The `os` option of the entry keeps such a tool to the host.
- `postinstall` and `install_env` of a global tool reach the install step and run there. They are host-written, and the install step has no session secret.
- Only the global tools key `github:apweisskopf/stillsuit` is dropped. stillsuit still installs when it comes from the project mise config, a mise alias, another backend or a key with inline options. The `os` option of the entry keeps it to the host.
- A tool with a `path:` version names a host path that the containers do not have. It fails the install step with exit 123.
- Only one host file is used. `conf.d/*.toml` is not read, and neither is a lower file such as `config.local.toml` when `config.toml` exists.
- An empty or relative `MISE_GLOBAL_CONFIG_FILE`, `MISE_CONFIG_DIR` or `XDG_CONFIG_HOME` counts as unset. mise may read another file in that case.
- In the session, `mise use -g` fails, because the global config is ro.
- A global tool reaches every project's volume. The host file is host content, and the refused dir rule keeps it out of the session mounts.
- With global tools, every dir that a session starts in gets a mise volume, also a dir without a mise config. Each one holds a copy of the global tools until prune removes it.
- A removed global tool, or the old version of a changed one, stays in each volume until the next image rebuild, `--rebuild-mise` or prune. It uses disk, and a removed tool stays callable in the session.
- The host file and its lockfile are found at step 2 and read at step 10. A change in between is read at step 10 but not checked against the refused dirs. stillsuit trusts the host, as for the swap before mount.

### Rejected ideas

| Idea | Why not |
| --- | --- |
| Keep `--rebuild` as an alias | Dropped by decision. It is an error, so old habits fail loudly. |
| A persistent `/opt/mise` volume per project, mounted rw in the session | The session writes to it with secrets present, and an agent can plant binaries that the next session runs. |
| A shared `/opt/mise` volume | An agent could plant a binary that a later session in any project runs. |
| A shared cache volume, filled by a throwaway container and mounted with `:O` | One malicious project config poisons the cache for all projects. |
| A read-only mount of the host mise dir | mise keeps one platform per data dir. On macOS the binaries are darwin builds. On Linux it needs the same arch and a compatible glibc. Some tools bake in their install path. It also exposes every host tool. |
| Host mise installing for the container platform | mise has no such option. It would run the agent-written config on the host, and tools that compile would need a cross toolchain. |
| An image per project, built from its mise config | Needs an image build at start, a key and image pruning. The volume with an install step gives the same protection with less machinery. |
| An image per config hash, shared across projects | A config can reference other project files outside the hash. A second project would get an image built with the first project's files. |
| An image per tool version, mounted with `--mount type=image` | Needs a tool list per project, which means asking mise. Tool options from the config get lost. |
| A tool list from `mise ls --current --json` as build input and hash | `mise ls` loads the agent-written config, so it must run in a throwaway container. It needs offline mode, or mise drops tools it cannot resolve with only a warning. More moving parts than a per-project key. |
| One image layer per tool | A change to an early layer rebuilds every later one. |
| Cache only tools with prebuilt binaries | Misses the slow part, tools that build from source like gopls. |
| A larger official base image | Saves at most the apt and AWS CLI layers, which rarely run. The refresh layer runs on every build anyway. |
| No cache, accept the install time | 20 to 45 s on every start. |
| A plain read-only session mount | Every writing mise command fails, also a no-op `mise install`. |
| Fall back to a rw mount when podman rejects `:O` | The session would write to the volume with secrets present. |
| The stamp as a file inside the volume | The install step runs agent config with the volume rw and could forge it. |
| Mount the project dir rw in the install step | The install step runs agent-written config. It could change project files that the host then uses, without any session. |
| Mount the project dir with `:O` in the install step | It hides a missing or incomplete `mise.lock`. mise would resolve and download tools that no lockfile pins, without a checksum. |
| Turn the lockfile off with `MISE_LOCKFILE=0` | mise then neither reads nor writes `mise.lock`. The volume could get other versions than the project pins, without a checksum. |
| A host check for `mise.lock` before the install step | It would copy the lockfile rules of mise, and it cannot tell a complete lockfile. mise fails anyway, and the hint names the fix. |
| Bind-mount the host mise dir at `~/.config/mise` | podman creates `~/.config` root-owned as an implicit parent, which breaks tools that write there. It also passes settings, env, hooks and tasks. |
| Pass the global settings, env, hooks or tasks | Settings can break the install, for example `lockfile` with the ro project dir. Env, hooks and tasks run host-written code in both containers, in the session with the session env. |
| A full copy of the host files outside `HOME` | Carries everything that is left out on purpose. |
| Read the global tools with mise commands that load the config, such as `mise ls`, `mise config ls` or `mise tool` | They run `exec()` templates and `_.source` scripts on the host. |
| Write the output of `mise config get -g tools` as is | It drops the `[tools]` header and prints table entries as `[node]`, not `[tools.node]`. mise then sees no tools. |
| Wipe every volume when the global tools change, with a hash of them in the stamp | A cold install in every project for each change. The normal install at start adds new and changed tools. |

## Mounts

| Host | Container | Mode |
| --- | --- | --- |
| project dir, symlinks resolved. Not mounted when a `rw` added dir contains it | same path | rw |
| each added dir with a mount of its own, symlinks resolved, see [cli.md](cli.md#added-dirs) | same path | its mode, `ro` by default |
| session `aws/`, empty files with no AWS profile | `~/.aws` | ro |
| session `gitlab/` (only with a `gitlab` section, empty with no GitLab token), see [gitlab.md](gitlab.md#in-the-container) | `/etc/stillsuit/gitlab` | ro |
| session `tfc/`, also with no team, see [tfc.md](tfc.md#in-the-container) | `/etc/stillsuit/tfc` | ro |
| session `ssh/`, also with no SSH host, see [ssh.md](ssh.md#in-the-container) | `/etc/stillsuit/ssh` | ro |
| session `info/`, the grants mirror `list.txt`, see [control.md](control.md#list) | `/etc/stillsuit/info` | ro |
| session `ssh/config`, also with no SSH host | `/etc/ssh/ssh_config.d/stillsuit.conf` | ro |
| session `claude/` | `~/.claude` | rw |
| session `claude.json` | `~/.claude.json` | rw |
| session `managed-settings.json` | `/etc/claude-code/managed-settings.json` | ro |
| `~/.claude/plugins/`, `skills/`, `agents/`, `commands/`, `CLAUDE.md` | same path | ro, each only if it exists |
| status line and hook files under `~/.claude`, see [Settings copy](#settings-copy) | same path | ro |
| `~/.claude/projects/<this project>/` | same path | rw |
| session `claude-plugin-data/` (empty), only if `~/.claude/plugins/` exists | `~/.claude/plugins/data/` | rw |
| session `claude-memory/` (empty) | `~/.claude/projects/<this project>/memory/` | rw |
| the mise volume of the project dir, only with a mise config or global tools, see [Session mount](#session-mount) | `/opt/mise` | overlay (`:O`), writes end with the container |
| session `mise/`, only with global tools, see [Host global tools](#host-global-tools) | `/etc/stillsuit/mise` | ro |

Rules:

- The session dir itself is never mounted. Its `session.json` and `control.sock` stay out of the container, see [control.md](control.md#control-channel).
- Nothing else is mounted, also not as a hook or status line file. Not `.credentials.json`, `history.jsonl`, `todos/`, `shell-snapshots/`, other projects, `~/.config/stillsuit`, `~/.config/gh`, `~/.config/glab-cli`, the host mise dir, the host `~/.ssh` or anything at `~/.ssh`.
- Parent mounts come before the mounts nested in them. Hook and status line files come after all other mounts.
- The `/opt/mise` and `/etc/stillsuit/mise` mounts are not under `HOME`, so they have no ordering rule with the other mounts.
- The project dir and the added dirs come right after the `HOME` volume. They are sorted by depth, parents before children. The sort is stable: at the same depth the project dir comes first, then the added dirs in the order given. So the project dir comes after an added dir that contains it.
- A `rw` added dir that contains the project dir replaces the project mount. Both would be read-write at the same path, so the project dir has no mount of its own. podman binds the added dir recursively, so the project dir is visible through it. claude still starts in the project dir.
- A `ro` added dir that contains the project dir does not replace it. The project dir gets its own `rw` mount on top. The same holds for any added dir inside another one with another mode, see [cli.md](cli.md#added-dirs).
- A `ro` added dir gets a plain podman `ro` bind. podman binds recursively, but the read-only flag does not reach mounts below the dir. These would stay writable, so stillsuit refuses such a dir, see [Host mounts below a ro dir](#host-mounts-below-a-ro-dir).
- The agent cannot remount a `ro` dir writable. The container runs with `--cap-drop=ALL` and `--security-opt=no-new-privileges`. In a user namespace that the agent creates, the kernel locks the read-only flag of the mounts it inherits.
- An added dir under `HOME` sits on top of the `HOME` volume like the project dir. Implicit parent dirs that podman creates for it are root-owned, see [Home dir](#home-dir).
- Symlinks of the top-level entries are resolved on the host. A symlink inside `skills/` and similar dirs that points outside `~/.claude` is dead in the container.
- Mount targets inside the session `claude/` dir are created on the host by stillsuit, as the developer. If podman created them, they would belong to the subuid of container root and the session dir could not be deleted on Linux.
- The `~/.claude/projects/<this project>/memory/` dir is created on the host if missing, so podman does not create the mount point.
- Claude Code keeps plugin state in `~/.claude/plugins/data/`, so the `plugins/data/` dir must be writable. The empty session dir is mounted there, after `plugins/`. Plugin state does not carry over from the host and ends with the session. The host `plugins/data/` is never writable from the container. stillsuit creates an empty `data/` in the host `plugins/` dir if missing, because the mount target must exist in the read-only mount.
- Nested mounts on NFS have extra rules, see [NFS](#nfs).

### Host mounts below a ro dir

A `ro` dir with a mount strictly below it is refused at start. podman has no recursive read-only bind, so the mount below would stay writable in the container.

- On Linux the mounts are the host mounts. stillsuit reads `/proc/self/mountinfo` of the stillsuit process.
- On macOS the mounts are the shares of the podman machine. Each share is a mount in the machine, so a share below a `ro` dir would stay writable. Every mount in the machine counts, also one whose source differs from its target. Host mounts below a dir do not reach the machine as mounts of their own, so they need no check.
- A mount point strictly below the resolved dir counts. A mount exactly at the dir does not count, it is the dir itself.
- At start the check runs in the preflight, see [session.md](session.md#start) step 4. It fails with exit code 1. The message names the dir and the first mount below it. It says that a `ro` dir cannot have a host mount, or on macOS a share of the podman machine, below it. It says to use `:rw` or a dir with no mount below it.
- `add dir` has no such check. The dir mount helper sets the whole clone read-only, recursively, so a mount below the dir is read-only too, see [Dirs in a running session](#dirs-in-a-running-session).
- A `rw` dir and the project dir are not checked.

The share list on macOS:

- At start the preflight reads the shares the same way as the record step, from the config file of the machine of the active podman connection, see [control.md](control.md#add-dir). It reads them only when there is a `ro` added dir. A failed read ends the start with exit code 1. The message is the error of the read and names the config file, or the connection when its machine cannot be found.
- A mount that appears below the dir after the start check is an accepted risk, see [overview.md](overview.md#accepted-risks).

Rejected ideas:

| Idea | Why not |
| --- | --- |
| Mount `ro` dirs at start with the dir mount helper, which sets the clone read-only recursively | It reworks the start for a rare case. |
| A non-recursive bind that hides the mounts below the dir | The dir would look different than on the host, without a message. |

### NFS

A nested mount on NFS fails unless the dirs on its way allow `go+x`. The container runtime creates and opens each mount target as container root. With `--userns=keep-id` that is a subuid of the developer on the host. When the target lies inside another bind mount whose source is on NFS, the NFS server checks that subuid against the dirs on the way. It ignores the capabilities of the user namespace. podman then stops with `Permission denied`. The error is podman's. It names the parent of the failing mount, not the dir that lacks the bit.

The group bits count too. The runtime keeps the supplementary groups of the developer, and the NFS client sends them to the server. The group of a dir in the home dir is usually one of them, often the primary group. The server then checks the group bits and not the other bits. So `o+x` alone is not enough, mode 0701 fails.

What the server checks:

- Every dir from the root of the outer mount down to the parent of the target needs `go+x`. Mode 0711 is enough, 0701 is not.
- The mode of the target itself does not matter.
- Dirs above the source of the outer mount do not matter. The runtime opens mount sources as the developer, so the home dir and `~/.claude` can stay 0700.
- Mounts that are not nested work at any mode. Local file systems are not affected.

The `HOME` volume is the outer mount of every mount under `HOME`. Its source is in the podman volume dir, not in a dir of the developer. stillsuit assumes the podman volume dir is on a local disk and does not check it. On NFS the mounts under `HOME` may fail at start.

Rules:

- The session `claude/` dir is mode 0711 on every host, not only on NFS. The session dir and the state dir stay 0700, so other users still cannot reach it.
- Dirs that stillsuit creates in the session `claude/` dir on the way to a mount target allow `go+x`.
- If stillsuit creates `~/.claude/projects/<this project>/` on NFS, it creates it with mode 0711. It is the outer mount of the empty `memory/` mount.
- stillsuit never changes the mode of a dir it did not create.
- On Linux, at start, stillsuit checks the dirs it did not create, see [session.md](session.md#start) step 16. For each nested mount whose outer mount source is on NFS, every dir from the root of the outer mount down to the parent of the target must allow `go+x`. stillsuit finds NFS with `statfs`. Dirs on a local file system are never checked. On macOS podman machine reaches the home dir through the VM share, not as a subuid, so there is no check.
- If a dir fails the check, stillsuit exits with code 1 before the container starts. The message says the dirs are on NFS and need `go+x`, and names each one. It prints the command to fix it: `chmod go+x` followed by all failing dirs as absolute paths, quoted for the shell where needed.

With the mounts above, the check can fail on an existing `~/.claude/projects/<this project>/`, on the host `~/.claude/plugins/`, and on the dirs on the way from an added dir down to a dir nested in it. At start the project dir and the added dirs nest only when their modes differ, for example a `rw` project dir inside a `ro` added dir. A dir inside another one with the same mode gets no mount of its own, see [cli.md](cli.md#added-dirs). A dir added during the session needs no check. The dir mount helper creates and opens its mount targets as the developer, not as a subuid, so no `go+x` check applies, see [Dirs in a running session](#dirs-in-a-running-session).

### Dirs in a running session

`stillsuit add dir` and `remove dir` change the dirs of a running container, see [control.md](control.md#directories). podman cannot add a mount to a running container, so stillsuit does it itself with Linux mount calls. The container is not restarted. A restart would end claude and its running subagents.

The work is done by the dir mount helper. The session starts it once per `add dir` or `remove dir`, for all paths of the command, and once for the start record. It waits for the result. The helper is pure Go, with no cgo.

Namespaces:

- The session runs the helper under `podman unshare`. So it runs in the rootless user and mount namespace of podman, where the mounts of the container come from. There it needs no root and no sudo. podman keeps this namespace alive and creates it again when needed. stillsuit never reads podman state files such as `pause.pid`.
- If podman created its namespace again after the container started, the helper cannot enter the mount namespace of the container. The add or remove fails with exit code 1 and names the cause. There is no fallback.
- The container side comes from the container init, the `.State.Pid` of `podman inspect`. The helper enters the mount namespace of that process, on its own thread.
- It enters only the mount namespace. It does not join the user namespace of the container. So it keeps the rights of podman's rootless namespace, where root is the developer on the host. Dirs it creates belong to the developer, and the container user can write them.
- It does not join the PID namespace of the container. Processes in the container cannot see or signal it.

How a dir is attached:

1. The helper clones the host dir as a detached recursive mount, with `open_tree`. This runs in podman's rootless namespace.
2. It enters the mount namespace of the container and checks it, see [Record at start](#record-at-start).
3. It reads the mount id of the clone. The clone keeps this id when it is attached. It reads the id before the attach, so a failed read leaves nothing attached.
4. It walks the path in the container without following symlinks and creates missing dirs on the way. The walk ends with an fd of the target dir.
5. It attaches the clone onto that fd with `move_mount`. The path is not resolved again. It reports the mount id to the session.

A `ro` dir that contains the project dir gets a clone of the project mount on top, so the project dir stays `rw`:

1. Before it attaches the new dir, the helper clones the current mount of the project dir in the container, as a detached recursive mount. It finds that mount by the mount id the session keeps for the project dir, with the walk and the checks of a remove. The clone keeps the mounts inside the project dir and their modes.
2. It attaches the new dir as above.
3. It attaches the project clone on top, at the project path, the same way. It reports both mount ids.

- While the new dir is there, the session keeps the mount id of the project clone as the mount id of the project dir. A later add of another such dir clones that clone.
- The project clone goes along with the new dir. A detach of the new dir takes the clone along, and the project mount below shows again. The session then uses its mount id again. The same holds for the undo of a failed add.
- The add needs a mount of the project dir with a mount id the session knows. There is none when a `rw` added dir contains the project dir, or when the record at start read no id for it. The add then fails with exit code 1, see [control.md](control.md#add-dir).

How a dir is removed:

1. The helper enters the mount namespace of the container and checks it.
2. It asks the kernel for the current mount point of the mount id the session recorded for the dir, with `statmount`. The agent can rename a parent dir of the mount point, so the path of the add may no longer lead there.
3. It walks that path the same way, without creating anything. The walk ends with an fd of the dir.
4. The fd must be the root of a mount (`STATX_ATTR_MOUNT_ROOT`) and have the recorded mount id. Otherwise the helper stops and changes nothing.
5. It detaches the mount through that same fd, lazily (`MNT_DETACH`). The path is not resolved again.

If the kernel no longer knows the mount id, the mount is gone already. The dir counts as removed, see [control.md](control.md#remove-dir).

Dirs from `--add-dir` are removed the same way.

#### Where the helper runs

Linux: on the host, as the developer. The helper is the stillsuit binary itself. The session opens its own executable and passes it to `podman unshare` as fd 3, with `STILLSUIT_DIR_HELPER=1` in the env. The helper runs as `/proc/self/fd/3`. The env var switches the binary into helper mode. It is not a command word, so the CLI does not change. The helper is always the binary the session was started from, also after an upgrade of stillsuit on disk.

macOS: in the podman machine, as its user.

- The macOS binary embeds a Linux build of the helper for amd64 and for arm64. The release builds both before the macOS binary. The session picks the one for the arch of the machine, from `uname -m` in the machine. Another arch than x86_64 or aarch64 fails with exit code 1.
- The session copies the helper into the machine with `podman machine ssh` and runs it there under `podman unshare`, also with `podman machine ssh`.
- The copy lives in a dir of the machine user that no share of the machine covers. The dir and the file are mode 0700. The file name holds the SHA-256 of the helper.
- The session checks this in each ssh call, with the shares from the machine config. When a share is the dir or a parent of it, the change fails with exit code 1 and the copy is neither written nor run.
- The agent has no access to the machine. The container sees only its own mounts, and these come from host dirs through the shares. No mount reaches the copy. Only processes on the host can change it, through `podman machine ssh`.
- Before each run the session checks, in the same ssh call, that the copy exists and has the expected SHA-256. The script opens the copy once and hashes and runs that same open file. A missing copy or one with another hash, for example from another stillsuit version or a broken write, is written again. The new file is written to a temp name and then renamed. If the check still fails, the change fails with exit code 1 and the copy is not run.
- Copies of other stillsuit versions stay in the machine. Each has its own name, so sessions of different versions do not get in each other's way.
- A macOS build without the embedded helper, for example a plain `go build`, still builds. There `add dir` and `remove dir` fail with exit code 1 and say that the helper is not built in.
- Only dirs under a share of the machine work, at the same path. The home dir is shared by default. A new share needs a restart of the machine. The session reads the shares from the machine config, see [control.md](control.md#add-dir).

#### Record at start

After the container starts, the session runs the helper once, see [session.md](session.md#start). The session keeps the result in memory. `session.json` does not change.

- The session records the pid of the container init and the id of its mount namespace.
- Every later run gets both. After it entered the namespace, the helper compares its own mount namespace with the recorded id. On a mismatch it stops before any change and the add or remove fails with exit code 1. So a pid that the kernel gave to another process cannot point the helper at another namespace.
- In the same run the helper reads the mount id of each dir that got a mount of its own at start: the project dir when no `rw` added dir contains it, and each dir from `--add-dir` with a mount of its own. It uses the same walk, without creating anything. The fd at the end of the walk must be the root of a mount (`STATX_ATTR_MOUNT_ROOT`). Otherwise the agent could point the record at another mount, and no id is recorded for that dir.
- A failure does not end the start. The session writes it to the session log. It prints nothing, because claude already has the terminal.
- While the record still runs, `add dir` and `remove dir` fail with exit code 1 and say that the session is starting.
- After a failed record there is no namespace id, and every `add dir` and `remove dir` of the session fails with exit code 1. The message says to start a new session to change dirs. Four cases give another message:
  - the kernel lacks a call: the message names that call, see the kernel note below
  - the read of the machine shares failed: the message is the error of the read, with the reason `machine-config`
  - the helper is not built in: the message says so, with the reason `no-helper`
  - a share covers the dir of the helper copy: the message says so, with the reason `helper-shared`
- A copy error or a copy timeout at the record ends dir changes for the session. Start a new session. The copy stays in the machine, so this is rare.
- A start dir with no mount id cannot be removed. `remove dir` refuses it with exit code 1, see [control.md](control.md#remove-dir).
- On macOS the record also reads the machine shares once. A failed read fails the record. Every later `add dir` and `remove dir` then fails with exit code 1 and the reason `machine-config`. The message is the error of the read, and it names the config file when that is the problem.
- A record that the end of the container cuts off logs a cancelled line.
- Without a helper runner the record is skipped and the session log says so. Dir changes then fail, see above.

#### Rules

- The container keeps `--cap-drop=ALL` and `--security-opt=no-new-privileges`. The helper is not a process of the container. Only the session starts it, never a process in the container.
- The path in the container is the resolved host path, as at start. Missing dirs on the way are created in the container, with mode 0755.
- The path in the container is walked without following symlinks, also not `/proc` magic links. A symlink on the way fails the add with exit code 1. The agent controls the file system of the container and could otherwise point the mount, or a detach, at another place.
- The mount is recursive, with the mode of the dir, like the `-v` mount of an added dir at start. For a `ro` dir the helper makes the clone read-only, recursively, before it attaches it. If that fails, the dir is not attached. So no process sees the dir writable, not even for a moment. Files written in a `rw` dir belong to the developer on the host.
- Processes that already run see the new dir at once, also claude.
- The session keeps the mount id of every dir mount it made or recorded at start. A detach finds the mount by that id and checks the id on the fd of the walk. It never detaches a mount by path alone. The ids are the unique mount ids of the kernel, which it never gives out twice until a reboot.
- A mount point is never deleted, also not an empty one that stillsuit created. In the container it can be a real host dir under another mount. Empty mount points stay behind. This is harmless.
- A mount on top of an existing path in the container hides what was there, for example files the agent wrote at that path in the `HOME` volume. The detach brings them back.
- An added dir lies on top of the mounts below its path, also the project dir. The inner mounts stay and come back intact when the outer one is detached. This only happens when all added dirs below have the same mode as the new one or lie inside the project dir, whose clone keeps them, see [control.md](control.md#add-dir). Over the project dir with another mode, the project clone above lies on top of the new dir.
- An added dir inside a dir with another mode is attached on top of the outer mount. A detach of the outer mount would take it along, so the outer dir cannot be removed while it is there, see [control.md](control.md#remove-dir).
- All mounts end with the container. The stop step needs no extra work.

The calls need Linux 6.8 or later, on macOS in the podman machine. Linux 6.8 brought the unique mount ids. Without the calls the add or remove fails with exit code 1 and names the missing call. It does not say to start a new session. There is no fallback.

Accepted risks:

- A process that holds a file open in a removed dir keeps that handle. It can still read and write the file. The same holds for a working dir.
- Swap before mount: the dir is checked on the host before the clone. A process on the host can swap it for a symlink to a refused dir in between, as at start, see [overview.md](overview.md#accepted-risks).
- A helper that runs out of time can leave dirs attached that the session does not know, see [control.md](control.md#control-channel) and [overview.md](overview.md#accepted-risks).
- Two start dirs with the same last name, for example `/w/a/src` and `/w/b/src`, can have their parents swapped by the agent with two renames before the record step. Their mount ids are then recorded the wrong way round, and a later remove detaches the other granted dir. This only takes access away, never adds any.
- On macOS any process of the developer on the host can replace the helper copy in the machine, through `podman machine ssh`. The session checks the hash before each run, but not against a change in between. Such a process can do more harm directly, as with the control channel.

### Why the Claude dir looks like this

Goal: the sandbox cannot change how `claude` behaves on the host.

| Part | Risk if the sandbox writes it | Decision |
| --- | --- | --- |
| `settings.json` | hooks run code on the host | a copy, the host file is never modified |
| `plugins/`, `skills/`, `agents/`, `commands/` | scripts run on the host | read-only |
| `plugins/data/` | host plugins read it | hidden under an empty writable mount |
| `CLAUDE.md` | steers host sessions | read-only |
| `~/.claude.json` | MCP servers run commands on the host | generated per run |
| `projects/<this project>/` transcripts | injection into resumed host sessions | read-write, accepted, see [overview.md](overview.md) |
| `projects/<this project>/memory/` | injection into host sessions | hidden under an empty mount |
| `projects/<other projects>/` | reading history of other repos | not mounted |

The agent can read `settings.json` and the `plugins/` dir, so keep secrets out of them. Changes to the `settings.json` copy, for example a model change in Claude Code, end with the session. Host specific parts of `CLAUDE.md`, for example shell aliases, may not apply in the container.

### Project dir name

Claude Code stores transcripts under `~/.claude/projects/<name>`. The name is the resolved project path with every character that is not an ASCII letter or digit replaced by `-`. Names over 200 UTF-16 units are cut to 200, then `-` and a base 36 hash follow. This was verified on Claude Code 2.1.303 and 2.1.308. Claude Code normalizes paths to NFC first and stillsuit does not, so a path in NFD form with non-ASCII letters may map to another name.

### `~/.claude.json`

stillsuit writes a minimal file per run. Nothing is copied from the host. It holds:

- `hasCompletedOnboarding: true`
- `hasSeenAutoModeEntryWarning: true`
- `projects.<resolved path>.hasTrustDialogAccepted: true`
- `mcpServers.<name>`, one `http` entry per offered MCP server, see [mcp.md](mcp.md#in-the-container). The `url` is the address on the MCP proxy and `headers` holds the session key. Without an offered server there is no `mcpServers` key.

Without them the welcome screen, the auto mode intro and the trust dialog appear. The project key must be the resolved path. Added dirs get no entry, only the project dir is trusted. On macOS `/tmp` only mounts as `/private/tmp`.

The file is a single-file mount and must be writable. Claude Code writes a temp file and renames it. The rename fails with `EBUSY` and Claude Code falls back to an in-place write, which works. The keys are undocumented, so check them again on a new Claude Code version.

### Settings copy

At session start stillsuit writes a copy of the host `settings.json` into the session `claude/` dir, which is mounted read-write at `~/.claude`. The copy has no mount of its own. The host file is never modified and the copy is deleted with the session. Without a host file there is no copy.

A single file mount, of the host file or of a copy, would not work. Claude Code writes a temp file and renames it over `settings.json`, for example when the model changes. A rename cannot replace a mount point and fails with `EBUSY`, so Claude Code reports that `~/.claude/settings.json` can't be written. With the copy as a plain file in a mounted dir, the rename works.

The copy is the host file with hooks and a status line removed that cannot run in the container:

- The commands checked are `statusLine.command`, `fileSuggestion.command` and every hook entry of type `command`. Entries of other types stay.
- A command is supported if its first word is a file under `~/.claude`, or if its first word is `bash` or `sh` and the next word is such a file. The image has no other interpreter. The word may be in quotes and may start with `~`, `$HOME`, `${HOME}` or the absolute home path. As in a shell, `~` is not expanded inside quotes and `$HOME` is not expanded inside single quotes. A quote that is not closed, or that touches other text, makes the command unsupported. The file must exist and must stay inside `~/.claude` after the path is cleaned. It must also resolve, after following symlinks, to a path inside the resolved `~/.claude`. A link to a file outside is unsupported. stillsuit mounts each such file read-only at the same path. The entry stays in the copy. A file that is inside a mounted dir such as `plugins/` needs no extra mount. If it is a link that leaves that dir, it is unsupported, because the link would be dead there.
- These entries of `~/.claude` are never mounted as a script: `.credentials.json`, `history.jsonl`, `projects/`, `todos/`, `shell-snapshots/`, `ide/`, `file-history/`, `session-env/`, `debug/`, `.claude.json` and `settings*.json`. The names are compared without regard to case. This is checked on the cleaned path and on the path after symlinks. A hard link to one of these files is denied too. This covers the top-level files only, not files inside `projects/` and the other dirs. A command that names one is unsupported. This keeps the rule that nothing else is mounted.
- Every other command is removed from the copy, for example `jq` or `node script.js`. An entry with an odd structure is removed the same way, for example a hook group without a `hooks` list, with an empty one, or an event with no groups. A hook group or event with no entries left is removed too.
- stillsuit prints one stderr line per removed entry. It names the entry (status line, file suggestion command, or the event of the hook), the first word (and the next word after `bash` or `sh`) and the reason.
- All other keys stay as they are. The key order and the formatting of the copy may differ.
- An empty `settings.json`, or one with only white space, counts as `{}`.
- If the file is not valid JSON, stillsuit refuses to start. It exits with code 1 and prints an error that names the file and the parse error.

Only the file named by the first word, or by the word after `bash` or `sh`, is checked and mounted. The rest of the command line is not checked. A command such as `~/.claude/x.sh; other-tool` stays as it is and runs `other-tool` if the image has it. This is the same as for any command without a host path.

Not handled:

- scripts that call other scripts or tools. The files they need must exist in the container at the same path. Tools must be in the image.
- commands that call a host tool by name. They are removed.

### Model

Claude Code removes `model` from `settings.json` when the org default model looks newer than what `~/.claude.json` has seen. stillsuit writes a fresh `~/.claude.json` per run, so this would happen in every session and the session would start on the default model.

So stillsuit passes the model as a flag:

- If `model` in the host `settings.json` is a non-empty string, claude starts with `--model <model>` in front of the developer's claude args.
- A missing file, a missing key, an empty string or a value of another type adds nothing.
- If the `env` object in the host `settings.json` sets `ANTHROPIC_MODEL` to a non-empty string, stillsuit adds nothing. Claude Code ranks `--model` above that env var, so the flag would override it. The `env` object is part of the copy, so Claude Code picks the same model as on the host.
- If the developer's claude args have `--model X` or `--model=X` before a bare `--`, stillsuit adds nothing. The developer's model wins.
- The session log gets one `claudedir: model <model>` line when the flag is added.

The flag only sets the start model. `/model` in the session still works.

#### Default model

Claude Code picks its Default model by the plan. The token does not tell it the plan, so the Default model in the container can differ from the one on the host. So stillsuit passes the plan:

- At each start stillsuit runs `claude auth status` on the host, without `CLAUDE_CODE_OAUTH_TOKEN` in its env. The answer is then about the saved login of the developer. The call runs in the home dir, because the agent can write the settings of the project dir, which could hide the plan.
- The `subscriptionType` of the JSON output, for example `pro`, becomes the env var `CLAUDE_CODE_SUBSCRIPTION_TYPE` in the container. stillsuit does not cache it.
- The output also holds the email and the organization. stillsuit never prints or logs it.
- The plan cannot be read if `claude` is not on the host `PATH`, the command fails or takes longer than 5 seconds, the output is not JSON, or `subscriptionType` is missing or empty. The session still starts without the var. One line on stderr says so, and the session log has the cause.
- Claude Code does not document the variable. If it stops working, sessions fall back to the default for a token.

Accepted: the host login and the token may belong to different accounts. The plan of the host login is used.

Rejected: `ANTHROPIC_DEFAULT_MODEL=opus`, because it overrides the saved model on resume and hardcodes a model.

### Managed settings

A managed settings file overrides entries of the host `settings.json` that fail in the container.

| Key | Value |
| --- | --- |
| `permissions.defaultMode` | `auto` |
| `env.DISABLE_AUTOUPDATER` | `"1"`. This also turns off plugin marketplace auto-update |
| `autoMemoryEnabled` | `false` |
| `claudeMd` | the fixed session instructions, see [Session instructions](#session-instructions) |

Auto memory is off. Claude Code keys it on the git root, so hiding one `memory/` dir would miss subdirs and worktrees. The empty mount over `memory/` stays as a second layer.

Not handled:

- the helper settings `apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport` and `otelHeadersHelper`. stillsuit does not remove them.

### Session instructions

The `claudeMd` key holds a fixed text that is embedded in the binary, from `internal/claudedir/instructions.md`. It is the same for every session and every config. Claude Code loads it before the host `~/.claude/CLAUDE.md` and the project files, which still load as before. `claudeMdExcludes` cannot skip it.

The text says:

- the session is a rootless podman container, Linux, with no root and no container runtime
- which kinds of access exist, and the `stillsuit add` command for each
- SSH, GitLab and TFC hosts open on their own, unless the config sets `auto_egress` to false. AWS endpoints, other Terraform provider hosts and package registries need an egress entry
- use `gh` and `glab`, never raw API calls or other clients
- other local repos are not mounted, so ask for them instead of cloning
- what each denial looks like
- for a one-off as root, the user can run `stillsuit exec --root` on the host
- on a denial, stop and give the user the exact `stillsuit add ...` command, or say that none allows it
- ask for an ephemeral Linux VM when the task needs a full Linux system
- `/etc/stillsuit/info/list.txt` shows the session ID and what the session has now
- put `-s ID` in every suggested `stillsuit` command, so a user with several sessions does not have to pick one in a menu

The text holds no secret, host path, user name or config value.

The text is guidance, not a control. The container and the filters are the boundary. It applies to the whole session, also against a `CLAUDE.md` of the developer that says otherwise.

Not supported:

- a custom or per-project text
- agents other than Claude Code
- Claude Code with memory file loading turned off. The managed text does not load then, and nothing detects it.

The docs say a project-root `CLAUDE.md` is re-read after `/compact`. They do not say it for managed content, so the manual check covers it. Check that Claude Code loads the text on each new Claude Code version, see [testing.md](../testing.md).

## Environment

| Variable | Value |
| --- | --- |
| `HOME` | the host home path |
| `MISE_TRUSTED_CONFIG_PATHS` | the resolved project dir, see [mise install](#mise-install) |
| `MISE_CONFIG_DIR` | `/etc/stillsuit/mise`, only with global tools, see [Host global tools](#host-global-tools) |
| `CLAUDE_CODE_OAUTH_TOKEN` | the Claude token, see [credentials.md](credentials.md) |
| `CLAUDE_CODE_SUBSCRIPTION_TYPE` | the plan of the host login, only if it can be read, see [Default model](#default-model) |
| `DISABLE_AUTOUPDATER` | `1` |
| `CLAUDE_CODE_DISABLE_AUTO_MEMORY` | `1` |
| `STILLSUIT_GITHUB_PROXY` | the GitHub proxy URL with the session password |
| `SSH_AUTH_SOCK` | `/tmp/stillsuit-ssh/agent.sock`, also with no SSH host, see [ssh.md](ssh.md) |
| `STILLSUIT_GITLAB_HOST` | the GitLab host name in lowercase, without the context root, only with a `gitlab` section, also when no GitLab token was minted. The `glab` wrapper uses it, see [gitlab.md](gitlab.md#glab) |
| `STILLSUIT_GITLAB_ROOT` | the GitLab context root without leading or trailing `/`, only with a `gitlab` section that has a context root. The `glab` wrapper uses it, see [gitlab.md](gitlab.md#glab) |
| `STILLSUIT_SSH_AGENT` | `host.containers.internal:<port>` of the SSH agent filter |
| `STILLSUIT_SSH_AGENT_PASSWORD` | the filter password |
| `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_n`, `GIT_CONFIG_VALUE_n` | git config, see below |
| `GIT_AUTHOR_NAME`, `GIT_AUTHOR_EMAIL`, `GIT_COMMITTER_NAME`, `GIT_COMMITTER_EMAIL` | from the host git config, each only if set |
| `GIT_TERMINAL_PROMPT` | `0`, so git fails at once instead of asking for a password |
| `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` and lowercase | only if the host has a proxy, see below |
| `TERM_PROGRAM` | the host value, only if set and not empty |

Rules:

- stillsuit sets no `AWS_PROFILE`. The default profile is a `[default]` section in the files, so it can follow changes during the session, see [credentials.md](credentials.md#aws).
- `TERM_PROGRAM` passes because Claude Code enables extended keys, such as shift-enter, only for a terminal name it knows, for example `tmux`. With no name it probes the terminal, and tmux does not answer the probe. The container talks to the same terminal as the host, so the value is true there.
- `TMUX` and `TMUX_PANE` are not passed. `TMUX` holds the host socket path, and it makes Claude Code call a `tmux` binary that the image does not have. `TERM`, `COLORTERM` and `TERM_PROGRAM_VERSION` are not passed either. With `-t`, podman sets `TERM` to `xterm` by default.
- No other host variable passes. `GH_TOKEN` is not passed and no GitHub token is set. The host `SSH_AUTH_SOCK` is not passed.
- Values reach podman through its own environment, so secrets do not show in the process list.
- A package cannot set a variable that the container package owns (`HOME`, proxy variables, git identity, `GIT_TERMINAL_PROMPT`, `TERM_PROGRAM`). That is an error.
- The `env` block of the host Claude `settings.json` still applies inside Claude Code and can override these. See [overview.md](overview.md).

### Git

- Identity: `user.name` and `user.email` are read from the host git config as seen from the project dir. No other git config or dotfile is copied. The env vars apply in added dirs too, so an added repo with its own identity on the host gets the identity of the project dir.
- `GIT_CONFIG_*` entries, in this order:
  - `http.https://github.com/.proxy` = the GitHub proxy URL
  - `url.https://github.com/.insteadOf` = `git@github.com:`
  - `url.https://github.com/.insteadOf` = `ssh://git@github.com/`
  - only with a `gitlab` section, also when no GitLab token was minted, for the GitLab host and its context root: the credential helper, `followRedirects` and the two `insteadOf` rules, see [gitlab.md](gitlab.md#in-the-container)
- The `insteadOf` rules send SSH GitHub remotes through the GitHub proxy, and SSH GitLab remotes to HTTPS with the session token.

## Network

The container and the install step join the network namespace of the egress filter holder with `--network container:<holder>`. They get no network args of their own, the holder has them. They reach only the hosts of the configured services, the targets on the `egress` list and the stillsuit services, see [egress.md](egress.md).

With the list `["*"]` egress is open. There is no holder and every host is reachable. git and gh traffic to GitHub goes through the GitHub proxy in every session. All other traffic keeps its normal path. Anything readable in the container can leak to every host it reaches, see [overview.md](overview.md).

The container reaches the host loopback through `host.containers.internal`, but only the listed loopback ports and the stillsuit services. With open egress it reaches every port. The GitHub proxy, the MCP proxy and the SSH agent filter listen on `127.0.0.1` only.

SSH to the allowed hosts goes out directly, like all other traffic. The egress filter opens the port of each SSH host on its own, see [egress.md](egress.md#automatic-entries). The agent filter decides which logins can be signed, see [ssh.md](ssh.md).

### Upstream proxy env

`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` of the host are respected.

- The container gets `HTTP_PROXY` and `HTTPS_PROXY` (both cases) for all non-GitHub traffic.
- A loopback host in a proxy URL (`localhost`, `127.0.0.0/8`, `0.0.0.0`, `::1`) is rewritten to `host.containers.internal`.
- `NO_PROXY` and `no_proxy` get the same value. It comes from `NO_PROXY`, else `no_proxy`. The entries `github.com`, `api.github.com`, `uploads.github.com`, `.github.com` and `*.github.com` are removed, so git always uses the GitHub proxy. `host.containers.internal` is added. It covers the MCP proxy, so claude reaches it directly.
- Nothing is set when the host has no proxy variable. A host `NO_PROXY` alone is not passed.
- If the upstream proxy inspects TLS, set `proxy_ca_file`, see [image.md](image.md).
- An upstream proxy needs an `egress` entry with its port. On the host loopback this is a loopback entry such as `localhost:3128`. It is not implicit. The env does not depend on the list.

## Platforms

| Topic | macOS | Linux |
| --- | --- | --- |
| Runtime | podman machine, which must share the home dir (the default) | rootless podman with pasta |
| Reach the host loopback | `host.containers.internal` is forwarded to the host loopback by gvproxy | stillsuit adds the pasta mapping below |
| Tested | yes | Ubuntu 26.04 with podman 5.7, all integration tests pass. Ubuntu 24.04 with podman 4.9.3, the full integration suite passes, mise volume tests included, and a manual check of a named volume mounted `:O` passed (nested, rootless, `--userns=keep-id`). SELinux hosts are not supported |

### macOS

- Start `podman machine` first. The machine must share the home dir.
- `--userns=keep-id` alone does not change the user on podman machine. The process still runs as root. That is why `--user UID:GID` is always set.
- Do not use the bridge gateway IP or `--add-host ...:host-gateway`. Both fail.

### Linux

Default pasta does not reach a `127.0.0.1` listener on the host. `host.containers.internal` resolves to `169.254.1.2` and the connection is refused. So on Linux stillsuit always adds these args, to the egress filter holder or, with open egress, to the containers:

```
--network pasta:--map-host-loopback,169.254.1.2
--add-host host.containers.internal:169.254.1.2
```

Pasta before version 2024_08_14 has no `--map-host-loopback`, for example on Ubuntu 24.04. stillsuit checks `pasta --help` for the option. Without it, the container gets `169.254.1.2` as gateway and pasta maps the gateway to the host loopback:

```
--network pasta:--map-gw,-4,-a,169.254.1.3,-n,16,-g,169.254.1.2
--add-host host.containers.internal:169.254.1.2
```

- `--map-gw` is a podman option. It drops the `--no-map-gw` that podman passes by default.
- `-4` gives the container IPv4 only. Old pasta also maps the IPv6 gateway to the host loopback, so a listener on the host `::1` would be reachable.
- The container address is not `169.254.1.1`, newer podman uses that one for DNS.

stillsuit checks the pasta that podman runs, from `podman info`. That one may be outside `PATH`, for example in `/usr/libexec/podman`. If podman names none, stillsuit checks the pasta on `PATH`. If stillsuit finds no pasta or cannot read its help within 5 seconds, it uses the args for new pasta. Podman then fails if pasta is missing or old.

Rules:

- The proxy and the SSH agent filter still listen on `127.0.0.1` only. Binding them to a non-loopback address is ruled out.
- Accepted risk: with open egress the container can reach every service on the host loopback, not only the stillsuit proxy, see [egress.md](egress.md#accepted-risks). The proxy tunnel still refuses loopback targets.
- Pasta is required. Podman fails with its own error if it is missing.
- The first container start after an image rebuild is slow. Podman chowns the image for `keep-id` (`storage-chown-by-maps`). Later starts are fast. The delay is not measured yet.
- Files created in the project dir and in `rw` added dirs belong to the developer, and `HOME` is writable. The container integration tests check both on Ubuntu.

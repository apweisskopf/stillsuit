# Session control

A running session can be changed from the host. The developer runs `stillsuit` with a command word in another terminal. The command talks to the stillsuit process of the session over a control channel.

What can be changed, by kind:

- `aws`: AWS profiles
- `tfc`: TFC teams
- `github`: GitHub rules
- `gitlab`: GitLab rules
- `ssh`: SSH hosts
- `dir`: added dirs
- `egress`: egress list entries

Commands:

- `add` gives the session more of a kind
- `remove` takes something away
- `list` shows everything the session has
- `ps` lists the running sessions
- `exec` runs a shell or a command in the container of a session

`prune` is a command word too. It acts on no session. It removes mise volumes that are no longer needed, see [prune](#prune).

`login` acts on no session either. It logs in to a remote MCP server of the config file and writes its token file, see [mcp.md](mcp.md#login).

Rules for every change:

- A change applies to the running session only. It ends with the session.
- Nothing is written back to the config file. The next session starts from the config and the flags again.
- A change never needs a restart of the container or of claude.
- claude is not told about a change. It can read what the session has in the grants mirror, see [list](#list). Tell it yourself when it should know, for example "you can now push to myorg/app". For a new dir stillsuit prints the claude command to run, see [add dir](#add-dir).

`init` acts on no session either. It creates the config file, see [cli.md](cli.md#init).

## Commands

```
stillsuit ps
stillsuit list [-s ID] [KIND]
stillsuit add [-s ID] [KIND [VALUE...]]
stillsuit remove [-s ID] [KIND [VALUE...]]
stillsuit exec [-s ID] [--root] [-- COMMAND [ARGS...]]
stillsuit prune
stillsuit init
stillsuit login [--config PATH] [mcp [NAME]]
```

The values per kind:

```
stillsuit add aws [PROFILE...]
stillsuit add tfc ORG/TEAM
stillsuit add github [--last] [MATCH PERMISSIONS]
stillsuit add gitlab [--last] [MATCH PERMISSIONS]
stillsuit add ssh [USER@HOST[:PORT]...]
stillsuit add dir [PATH[:ro|:rw]...]
stillsuit add egress [ENTRY...]
stillsuit remove aws [PROFILE...]
stillsuit remove tfc ORG/TEAM
stillsuit remove github [MATCH...]
stillsuit remove gitlab [MATCH...]
stillsuit remove ssh [USER@HOST[:PORT]...]
stillsuit remove dir [PATH...]
stillsuit remove egress [ENTRY...]
```

Reserved command words: `add`, `list`, `remove`, `exec`, `ps`, `prune`, `login` and `init`.

- A reserved word counts only as the very first argument. `stillsuit ps` is a command. `stillsuit -p ps` is refused, and `stillsuit -- -p ps` sends `-p ps` to claude.
- Any other first argument that starts with `-` starts a session, see [cli.md](cli.md). An argument that is not a stillsuit flag, for example `stillsuit help`, is refused with exit code 2. Startup flags such as `--config` come after `stillsuit` and before the `--`, never in front of a command word. `stillsuit --config x login` is a session start with the stray argument `login`, refused with exit code 2. `login` takes its `--config` after the command word.
- `--` as the first argument forces a session start. `stillsuit -- ps` starts a session and claude gets `ps`. `stillsuit -- prune` sends `prune` to claude the same way. This is the way to send a reserved word or any other prompt to claude as a first argument.
- `init` creates the config file, see [cli.md](cli.md#init). `-h` shows its usage. Any other argument is exit 2.

Kinds: `aws`, `tfc`, `github`, `gitlab`, `ssh`, `dir` and `egress`. The kind is the first argument after the command word that is not a flag. An unknown kind is an error with exit code 2. `mcp` is a kind of `login` only. For `add`, `remove` and `list` it is an unknown kind, and the other kinds are unknown kinds for `login`.

Flags and arguments:

- `-s ID` and `--session ID` choose the session, see [Choosing a session](#choosing-a-session). The `=` form works too.
- `--root` belongs to `exec`. For any other command it is an unknown flag.
- `--last` belongs to `add github` and `add gitlab`. With another kind or without a kind it is an error with exit code 2.
- `-h` and `--help` after a command word print the usage of that command and exit 0.
- Flags of a command can stand anywhere after the command word and before a bare `--`. After `--`, nothing is parsed.
- Only `exec` takes a bare `--`. After `add`, `remove` or `list` it is an error with exit code 2. For `exec`, a bare `--` with nothing after it is an error with exit code 2.
- An unknown flag, a value after `list KIND` or an argument to `ps` or `prune` is an error with exit code 2. The message shows the usage of the command.
- Startup flags (`--add-dir`, `--aws-profile`, `--ssh-host`, `--tfc-team`, `--config`, `--rebuild-image`, `--rebuild-all`, `--rebuild-mise`) after a command word are unknown flags. So is the removed `--rebuild`. A command never reads the config file. `init` creates it. The exception is `login`: it reads the config file to find the server, and `--config PATH` is a flag of `login`, see [mcp.md](mcp.md#login).
- A command refuses to run as root, like a session start.

Resume stays a claude argument, for example `stillsuit -- --resume`. There is no `resume` command.

### Output

- `list` and `ps` print their result on stdout.
- Everything else goes to stderr: the success lines of `add` and `remove`, the claude hint of `add dir`, progress such as the AWS export and the SSH checks, menus, prompts and errors.

### Prompts

There is no full-screen interface. Prompts are plain lines and menus. A menu is an inline picker under the cursor on stderr.

- stillsuit is interactive when stdin and stderr are both terminals.
- A menu is a picker. Arrow keys move, typing filters the list live and Enter picks. Esc aborts.
- A menu with one choice is not shown. That choice is taken and the command names it on stderr. This holds for sessions, kinds and items.
- A menu with no choice is not shown. The command says that there is nothing to choose and exits 1.
- Empty input or end of input at a line prompt aborts with exit code 1 and changes nothing. In a menu, Esc, or Ctrl-D on an empty filter, aborts the same way. Ctrl-C aborts with exit code 130 at both.
- Without a terminal there is no prompt. A missing kind or value is an error with exit code 2, also when there is only one choice. The message says which argument to give.
- When all values are given, there is no prompt.
- With some values given, the command asks only for what is missing in a terminal. For example `add github MATCH` asks for the permission. Without a terminal it exits with code 2.

The picker:

- It draws on stderr, under the cursor. It reads stdin. stdout stays free for the result.
- From top to bottom it shows the title with the filter, header lines if the menu has any, the item rows and the counter `N of M`. A hint stands in for the filter while it is empty. Only the session menu has a header, the `ps` header.
- It shows as many rows as the menu has items, up to 12. The current item has `> ` in front. The picker keeps its height while the filter changes. A terminal shorter than the picker shows fewer rows. Lines wider than the terminal are cut at its width, and a resize redraws the picker at the new width.
- The filter is split on spaces. An item matches when it contains every word, ignoring case and order. The items keep their order, there is no ranking. The filter checks the full text of an item as shown, so the `remove` menu matches the kind word and the session menu matches every `ps` column.
- An empty filter, or one of only spaces, matches all items.
- The header is never filtered. It stays when no item matches.
- When fewer items match than fit, the remaining rows stay empty.
- Up and Down move by one item, PgUp and PgDn by 12. Both stop at the ends. Ctrl-P and Ctrl-N move like Up and Down. A change of the filter puts the cursor on the first match. The list scrolls so the current item stays visible, and a change of the filter also scrolls to the top.
- The filter is edited as at a shell line. Ctrl-D on a non-empty filter deletes like Delete. Other keys do nothing.
- Digits are filter text. There are no numbers to type.
- Enter on an empty list does nothing. The picker stays open.
- Pasted text goes into the filter. A line end in it counts as a space and does not pick.
- Input typed or pasted before the picker opens is dropped when it opens, so a stray Enter never picks blind.
- After a pick the picker is replaced by one line on stderr: the title and the chosen item. For the session menu the line is the one of the one-session case, `Using session ID  PROJECT`. The command goes on.
- After Esc, or Ctrl-D on an empty filter, the picker is cleared. Only the error `aborted, nothing changed` stays. The exit code is 1.
- After Ctrl-C the picker is cleared and nothing stays, not even an empty line. The exit code is 130. An interrupt from outside while the picker is open, such as `kill -INT`, does the same. SIGTERM and SIGHUP end the picker the same way and exit with 130. So does a cancel of the command while the picker is open.
- On every exit the terminal is put back as it was, also after a cancel of the command. When the picker closes it sends one terminal query and waits up to 1 s for the reply. That way late replies to its start queries do not reach the next prompt or the shell. Keys typed in that window are dropped.
- A command can show a picker and line prompts one after the other. For example `add` shows the kind menu, then asks for the match of `github`, then shows the permission menu. Each reads the keys meant for it.

Accepted risks of the picker:

- The filter matches every visible column. In the session menu a typed `2` also matches counts and dates. More words narrow it down.
- A terminal without cursor movement draws the picker badly. There is no fallback to a numbered menu.
- Keys typed after a pick but before the next line prompt may be lost. One reader for the picker and the line prompts is not worth it.

A missing value is asked for in a terminal:

| Command | Asks for |
| --- | --- |
| `add` | a menu of the kinds, then the values of that kind as below |
| `add aws` | a menu of all host profiles from `aws configure list-profiles`. Those the session already has are marked `(refresh)` |
| `add tfc` | nothing. The value is required, see [tfc](#tfc) |
| `add github` | the match, then a menu of the permission sets |
| `add gitlab` | the match, then a menu of the permission sets |
| `add ssh` | one entry as a line |
| `add dir` | one path as a line. It takes the mode suffix, as in `PATH:rw` |
| `add egress` | one entry as a line |
| `remove` | a menu of everything the session has, with the kind in front of each item |
| `remove aws` | a menu of the session profiles |
| `remove tfc` | nothing. The value is required, see [tfc](#tfc) |
| `remove github` | a menu of the session rules |
| `remove gitlab` | a menu of the session rules |
| `remove ssh` | a menu of the session entries |
| `remove dir` | a menu of the added dirs, each with its mode |
| `remove egress` | a menu of the entries |

The kind menu of `add` shows `aws`, `github`, `gitlab`, `ssh`, `dir` and `egress`. It leaves `tfc` out, because it has no prompt. One more exception is below. The `remove` menu shows the kind in front of each item and lists no TFC teams:

```
aws     dev
github  myorg/app  write
gitlab  team/**    write
ssh     deploy@build.example.com
dir     ~/src/shared  ro
```

- A placeholder rule shows like any rule, for example `github  @origin  write`.
- The project dir is not in the `remove` menu. Every added dir is, also one that the session will refuse to remove, see [remove dir](#remove-dir).
- `add gitlab` in a session without a `gitlab` section fails before it asks for anything, see [add gitlab](#add-gitlab). The command learns this from the counts of the session, the same request that `ps` uses, before the first prompt. The kind menu of `add` then leaves `gitlab` out. The section check comes first. Without a section, a missing or bad value also exits 1.

A menu takes one choice. To add or remove several at once, give them as arguments.

### Choosing a session

Every command except `ps`, `prune` and `login` acts on one session. The session is chosen first, then the kind and the values.

- `-s ID` names it. ID is the session id as `ps` shows it, or a prefix of it that fits exactly one running session. An exact match of an id wins over a prefix match of another. A prefix that fits none or several is an error with exit code 2. The message for several lists them.
- A full id whose session dir exists but whose lock is free names a session that is not running. The command says so and exits 1. A full id with no session dir is unknown, exit 2.
- Without `-s`, when exactly one session runs, that one is used, also without a terminal. The command prints its id and project dir to stderr first. This can be a session that is starting or ending, see [Control channel](#control-channel). The command then says so and exits 1.
- Without `-s` and with several sessions, an interactive run shows the menu below. Without a terminal it is an error with exit code 2 that says to use `-s`.
- With no running session, the command says so and exits 1. With `-s X` and no running session, it exits 2.

The menu shows the same lines as `ps`, with the `ps` header above them. After a pick the line `Using session ID  PROJECT` stays, as with one session. Scripts use `-s`, they never see a menu.

## ps

`stillsuit ps` prints one line per running session on stdout, newest first:

```
ID          STARTED           PROJECT          AWS  GITHUB  GITLAB  SSH  DIRS
4182736451  2026-11-03 09:12  ~/src/app        2    3       2+1     1    2
93017245    2026-11-03 08:40  ~/src/infra      -    0       -       -    -
```

| Column | Meaning |
| --- | --- |
| ID | the session id |
| STARTED | the local start time, to the minute |
| PROJECT | the project dir, with the home dir written as `~` |
| AWS | the number of AWS profiles, `-` for none |
| GITHUB | the number of GitHub rules, `-` when the session has no `github` section and no rule was added. See [GitHub](#github). |
| GITLAB | the number of GitLab rules of the session, from the config and added, `-` when the session has no `gitlab` section. See [GitLab](#gitlab). |
| SSH | the number of SSH hosts, `-` for none |
| DIRS | the number of added dirs, `-` for none. The project dir does not count. See [Directories](#directories). |

- `ps` asks all sessions in parallel. Each gets 2 seconds. A session that does not answer in time shows `no answer` in place of the counts.
- A session of another stillsuit version shows `other version` in place of the counts. The version is read from `session.json`.
- A session that has a record but whose socket does not listen yet shows `starting` in place of the counts.
- A session that is stopping shows `ending` in place of the counts.
- A session without a control channel shows `no control` in place of the counts, see [Control channel](#control-channel).
- Any other failure to get the counts shows `no answer`. A session that has stopped since the lock check is left out.
- A session started by a stillsuit version without a control channel is not listed.
- Two sessions can run in the same project dir. `ps` and the session menu tell them apart by id and start time.
- Dead sessions are not listed. `ps` never deletes or sweeps anything. The next session start sweeps them, see [session.md](session.md#sweep).
- With no running session, `ps` prints `no running sessions` to stderr and exits 0.
- The output is for people. The columns may change. Scripts take the id from the first column.
- Claude args are never shown. They can hold a prompt.

### Session record

To make `ps` possible, every session writes `session.json` into its session dir at start, mode 0600. It holds:

- the session id
- the project dir and the added dirs of the start, resolved
- the start time
- the stillsuit version

It holds no secret. It is written once and deleted with the session dir. It is never rewritten, also not after `add dir` or `remove dir`. The counts come from the session itself over the control channel, because they change during the session.

A session is running when its lock is held, see [session.md](session.md#session-dir). `ps` checks the lock the same way the sweep does, and lets go of it at once when it got it.

## list

`stillsuit list` prints everything the session has on stdout, grouped by kind. `stillsuit list KIND` prints one kind only.

```
aws
  dev      expires 18:12  eu-central-1  default
github
  1  myorg/app  write  added
  2  myorg/*    read   config
gitlab
  1  @origin  write  config
  2  team/**  read   config
ssh
  deploy@build.example.com  config  keys=2 cas=0
dir
  ~/src/app     rw  project
  ~/src/shared  ro  added
```

- The kinds come in this order: `aws`, `tfc`, `github`, `gitlab`, `ssh`, `dir`, `egress`.
- Each kind shows the lines described in [list aws](#list-aws), [list tfc](#tfc), [list github](#list-github), [list gitlab](#list-gitlab), [list ssh](#list-ssh), [list dir](#list-dir) and [list egress](#egress).
- A kind with nothing shows `none` under its name. For `github` without a `github` section and no added rule, it shows `no github section`, see [list github](#list-github). For `gitlab` without a `gitlab` section, it shows `no gitlab section`.
- The output is for people. The layout may change.

The session writes the same text, with all kinds, to the grants mirror `info/list.txt` in the session dir. The container sees it read-only at `/etc/stillsuit/info/list.txt`, see [container.md](container.md#mounts). `stillsuit list` and the mirror use the same render func, so they cannot drift.

- The session writes it once before the control socket listens, then again after every `add` and `remove` request it answers, also one that failed or changed nothing. The rewrite runs while the request holds its turn, so an older list never overwrites a newer one.
- It is written in place, never by atomic rename. A reader can see a half-written file during a rewrite. A second read works.
- Mode 0600, in the `info/` dir with mode 0700.
- A failed write at start ends the start with exit code 1. The message names the file.
- A failed write later is the session log line `control: write list.txt failed: <error>`. The file can then be old or cut, and the change stands. The mirror is advice, the host enforces every grant.

## Control channel

The stillsuit process of each session listens on a unix socket, `control.sock` in its session dir.

The file system is the boundary:

- The container runs as the developer. With rootless podman and `--userns=keep-id`, container processes run under the developer's uid on the host, see [container.md](container.md). So a check of the uid does not tell the container from the host.
- The container cannot reach the socket because no path to it is mounted. A unix socket can only be reached through the file system.
- The session dir itself is never mounted into the container. Only the entries listed in [container.md](container.md#mounts) are, and `control.sock` and `session.json` are not among them. No dir the developer adds can expose it either, because the state dir is refused, see [cli.md](cli.md#refused-dirs).
- Never a TCP port. The container reaches the host loopback only on listed ports, or with `["*"]`, see [overview.md](overview.md#accepted-risks).

Permissions are strict, like for an SSH private key:

- The state dir and the session dir are mode 0700. The socket is mode 0600.
- Before it connects, the command checks the session dir and the socket. If either does not belong to the developer, or has a more open mode, the command refuses to use it. It says which path and mode are wrong and exits 1.

The command checks only the owner and the mode of the socket. It does not check the identity of the listener. This is enough while the session dir is 0700, because no other user can put a socket there.

Peer check, a second layer against other users:

- On each connection the session checks the uid of the peer process with the kernel. A peer with another uid than the stillsuit process gets no answer and the connection is closed. The log gets a `control: deny peer uid=<uid>` line, with `uid=unknown` when the kernel gives no uid. Tests cover the deny with an injected check, since a test cannot connect as another user.

Requests:

- The session answers one request at a time. A second command waits until the first is done.
- A request received in full is applied or undone as a whole, whatever the client does. Ctrl-C before the send changes nothing and exits with code 130. After the send the result is unknown. `list` shows it.
- When the wait below runs out after the send, the result is unknown too. The command says so, points to `list` and exits 1.
- The command and the session must be the same stillsuit version. Otherwise the command exits 1 and says that the session runs another version. This happens after an upgrade of stillsuit during a session.
- Every build that is not a release reports the version `dev`. So the check passes between two different `dev` builds. This is accepted.
- The command waits at most 30 seconds for an answer. The time it waits for its turn counts too. Then it exits 1 and says that the session is busy or does not answer. The SSH checks can take up to 10 seconds, see [ssh.md](ssh.md#known-hosts-files). A dir command runs the dir mount helper once, for all its paths. The run has 10 seconds. On macOS this includes the `podman machine ssh` call and the check of the copy before it. When the copy is written, the check and the run after it share these 10 seconds. The helper also ends itself after the same 10 seconds, with exit code 1. So it ends even when the kill of the session does not reach it, for example in the machine after the session kills the ssh call. A copy of the helper into the machine has its own 10 seconds. The check that the container runs has 5 seconds. So a dir command takes at most 5 + 10 + 10 seconds and stays below the 30 seconds. When the helper runs out of time, the session kills it and the change counts as failed, see [Directories](#directories). The timeouts are settings in tests.
- `add tfc` and `remove tfc` wait at most 3 minutes, see [tfc.md](tfc.md#add-tfc).
- `add gitlab` and `remove gitlab` wait at most 3 minutes. The change itself has a budget of 2 minutes 30 seconds, see [gitlab.md](gitlab.md#changes-during-a-session). Other commands wait for their turn behind such a change and can time out.

Lifetime:

- The socket starts to listen after the GitHub proxy and the SSH agent filter, before the container starts, see [session.md](session.md#start). Changes made before the container runs apply to it from the start. `add dir`, `remove dir` and `exec` fail until the container runs, see [Directories](#directories) and [exec](#exec). `add dir` and `remove dir` also fail while the session records the mount namespace of the container, and say that the session is starting, see [container.md](container.md#record-at-start).
- Before that, the session record exists but the socket does not listen yet. The session is starting. A command for it exits 1 and says that the session is starting.
- The stop step always creates an empty file `stopping` in the session dir. Then it closes the listener if there is one, before it removes the container, see [session.md](session.md#stop). A change that is still running when the stop starts is finished or undone before the listener closes. A GitLab change does not wait for its HTTP calls. They are cancelled. An add is then undone and a remove fails closed, see [gitlab.md](gitlab.md#changes-during-a-session). The session dir and the socket file are deleted with it.
- So a session with a record and no listener is starting without `stopping` and ending with it. A command for an ending session exits 1 and says that the session is ending. This also holds when a request fails because the listener closed.
- If stillsuit is gone, for example after `kill -9`, the socket file stays but nothing listens. The command then checks the lock. When the lock is free, it says that the session is not running and exits 1. The next session start sweeps the dir.
- When the socket path is longer than the unix socket limit of the host (103 bytes on macOS, 107 on Linux), the session starts without a control channel. It prints a warning. A command for that session says that it has no control channel and exits 1. The command sees this from the length of the path.

Accepted risk: every process of the developer's user on the host can use the control channel. That includes code the agent planted in the project dir that later runs on the host. Such code can already do more harm directly, see [overview.md](overview.md#accepted-risks).

## exec

`stillsuit exec` runs a shell in the container of the session. `stillsuit exec -- COMMAND ARGS...` runs that command instead, with no shell.

How it runs:

- The command sends one request to the session. The request holds the first word of the command, or `bash`, never the arguments.
- The session checks that its container runs, writes the log line and answers with the container name.
- The command then runs `podman exec` itself, on the terminal of the developer.
- The shell runs outside the request. Other commands for the session do not wait for it.
- When the container does not run yet, the session refuses the request. The command exits 1.

What the shell gets:

- The user is the developer, the same uid and gid as claude.
- The dir is the project dir.
- The shell is plain `bash` from the image, not a login shell and not `bash -i`. bash is interactive when `podman exec` gets `-t`, which needs stdin and stdout to be terminals. With piped input it runs quietly.
- The env is the env of the container, see [container.md](container.md#environment). It holds the same values that claude got at start, also the Claude token and the proxy passwords. `TERM` and `TERM_PROGRAM` come from the env of the command when they are set and not empty.
- `podman exec` always gets `-i`. It gets `-t` only when stdin and stdout are both terminals, the same rule as for the container start.
- The exit code is the code of the shell or command. 125, 126 and 127 come from podman, as for a session start.
- The process ends when the session ends. podman removes it with the container. A running `exec` does not keep the session alive and does not delay its stop. The exit code is then the one podman returns.
- The session log gets a `control: exec` line with the first word of the command, or `bash`. The arguments are not logged.

`--root` runs the shell or command as root with `podman exec --user 0 --privileged`, instead of the developer user. Everything else is the same. `--privileged` is needed because `podman exec` has no `--cap-add` and the container runs with `--cap-drop=ALL`. The session log line is the same as without it. On a Linux host, files root creates in the project dir belong to root in the container. With `--userns=keep-id` that is a subuid, so the developer cannot change or delete them on the host without `podman unshare`.

Accepted risk: a `--root` process is privileged. It can leave the sandbox and bypass the egress filter, because the session container shares the network namespace of the filter. There is no restricted capability set and no prompt. The root shell reads files the agent can write, for example `~/.bashrc` and scripts in the project dir. So the agent can run code as root through it. See [overview.md](overview.md#accepted-risks).

Without `--root`, the shell runs inside the boundary. The agent can have left files in the home dir or the project dir that the shell reads, for example a `~/.bashrc`. They run in the container, not on the host.

## prune

`stillsuit prune` removes each mise volume that no container uses and that matches one of:

- its project dir is gone
- its stamp is stale, see [container.md](container.md#mise-volume)

Rules:

- The same rules as the prune after an image build apply, see [image.md](image.md#mise-volumes). It skips a volume whose lock is held, removes without `--force`, deletes the stamp and lock files of a removed volume and deletes stamp files with no volume.
- It takes no argument and no flag except `-h` and `--help`. An argument or an unknown flag is exit 2.
- It never builds an image and never reads the config file.
- Output: one stderr line per removed volume, with its name and project dir. Nothing on stdout.
- A volume that matches but that a container uses, running or stopped, is skipped with a stderr line. It is not an error.
- Exit 0 when it ran, also with nothing to remove. Exit 1 when podman is not usable or a removal fails for another reason than use.
- It refuses to run as root, like every command.

## AWS

`add aws PROFILE...` gives the session role credentials for each profile. `remove aws PROFILE...` takes profiles away. `list aws` shows them.

### add aws

- The command runs the export on the host, in the terminal of the command, with the same writer rules as at start, see [credentials.md](credentials.md#aws). This includes `aws sso login` when the SSO session has expired. Without a terminal the login is not tried and the add fails.
- `aws` must be on the `PATH` of the command. Otherwise it exits 1. Tests use a stub `aws` on the `PATH`.
- The export runs with the env of the command, for example `AWS_CONFIG_FILE`. So it reads the AWS config of that terminal. This differs from `add ssh`, which uses the host agent of the session, see [add ssh](#add-ssh).
- The command sends the credentials, the expiry and the region to the session. The session writes the files in place, never by atomic rename. The secrets pass only through the 0700 session dir and the socket.
- Before it writes, the session checks every value it got. A value with a line break, another control character or `[`, a missing key, token or expiry, an expiry that is not an RFC 3339 time, or a profile name that does not fit an INI section header, is refused. The command exits 1 and nothing changes.
- A profile that the session already has is exported again and its section replaced. This is how credentials are refreshed.
- All profiles of one command are exported first. If one fails, nothing changes.
- One stderr line per profile shows the local expiry time, like at start.
- Profile names follow the rules of `--aws-profile`, see [cli.md](cli.md#flags). A bad name is an error with exit code 2 before any export.

### remove aws

- Removes the sections of the profiles from both files, in place.
- A profile that the session does not have is an error with exit code 2. Nothing changes.
- A profile from the config or from `--aws-profile` can be removed too.

What remove does not take back, an accepted risk:

- The agent can have copied the credentials. They stay valid until they expire, 1 to 12 hours, see [credentials.md](credentials.md#aws).
- A running SDK process keeps them in memory.

### list aws

One line per profile: the name, the local expiry time with `expired` when it has passed, the region and `default` for the default profile. Never a key or a token.

### How the container sees it

The session `aws/` dir is mounted read-only at `~/.aws` in every session, also with no profile at start. The two files are then empty. A dir mount shows in-place writes at once. The AWS CLI reads the files on every call, so the next call sees the change.

A reader can see a half-written file during a rewrite. The call then fails, and a retry works. This is accepted.

Default profile: exactly one profile means it is the default, two or more mean no default. A host profile named `default` always acts as the default. The rule follows every add and remove, through a `[default]` section in the files and not the `AWS_PROFILE` env var, see [credentials.md](credentials.md#aws). The env of a running container cannot change, so `AWS_PROFILE` would stay at the profile of the start.

Accepted risk: a remove from two profiles to one creates a default. The agent then reaches that account without `--profile`.

## tfc

`add tfc ORG/TEAM`, `remove tfc ORG/TEAM` and `list tfc` change the TFC teams of the session. The behavior is in [tfc.md](tfc.md#changes-during-a-session).

- The value is required and there is exactly one. A missing value, a second value or a value that breaks the team rule of [tfc.md](tfc.md#cli) is an error with exit code 2, also in a terminal. Nothing is sent.
- A team the session lacks in `remove tfc` is an error with exit code 2.
- A failed change, and `add tfc` of a team the session already has, exit with code 1.
- `list tfc` shows one line per team: the team, the local expiry time and `default` for the default team. Never a token or a token ID. `none` when the session has no team.

## egress

`add egress ENTRY...`, `remove egress ENTRY...` and `list egress` change the egress list of the session. The behavior is in [egress.md](egress.md#changes-during-a-session).

- `add egress` without a value asks for one entry as a line in a terminal. Without a terminal it is an error with exit code 2.
- A bad entry, `*` included, and a remove of an entry the session lacks are errors with exit code 2. Nothing is sent or changed.
- A session with [open egress](egress.md#what-it-does) fails `add egress` and `remove egress` with exit code 1. A failed apply exits with code 1 and keeps the list.
- `remove egress` without a value shows a menu of the entries, like `remove ssh`.
- `list egress` shows one line per entry with `config` or `added`, then `deny log:` and the deny log dir. An empty list shows `none, all network access is blocked` in place of the entries. A session with open egress shows only `egress is open`.
- `egress` is in the kind menu of `add` in every session, after `dir`. `ps` has no column for it.

## GitHub

`add github MATCH PERMISSIONS` adds one rule. `remove github MATCH...` removes rules. `list github` shows the rules in order.

The rules are the only access with the token, the current repo included. Public repos can be cloned and fetched without a rule, see [github-proxy.md](github-proxy.md#clone-and-fetch-without-a-rule). A rule names the current repo with a placeholder, see [current-repo.md](current-repo.md#placeholders).

### add github

- MATCH and PERMISSIONS follow the rules of the `github` section, see [cli.md](cli.md#the-github-section). A bad rule is an error with exit code 2.
- MATCH can be a placeholder, `@origin` or `@remotes`. It uses the sets of the start, see [current-repo.md](current-repo.md#placeholders). The session never reads `.git/config` again. A placeholder whose set is empty is an error with exit code 1 and nothing changes. The message is `@origin matches no repo in this session`. A plain rule is not checked.
- The new rule goes to the front of the list, so it wins over every older rule. `--last` puts it at the end. A rule added during a session is meant to apply now. At the end it would often sit behind a wider rule and never match.
- A rule with the same match, compared without case, is removed first. So `add` also changes the permission of an existing rule.
- The first rule added to a session without a `github` section starts the list. From then on, denials say `no github rule matches` and no longer `no github section`.
- The first rule also opens the few repo-less reads, such as `GET /user`, that are allowed whenever any rule exists, see [github-proxy.md](github-proxy.md#how-a-request-is-tied-to-a-repo).

### remove github

- Removes the rules whose match equals MATCH, compared without case.
- MATCH is checked first, with the rules of `add github`. So `@Origin` is an error with exit code 2. A placeholder rule is removed by its match like any rule.
- A MATCH that no rule has is an error with exit code 2. Nothing changes.
- Rules from the config can be removed too. Removing the last rule leaves an empty list. Then only clone and fetch of public repos work. The command prints `No github rule is left. Only public repos can still be cloned and fetched`.
- A remove can widen access. The first matching rule wins, so a repo falls through to the next rule that matches. With the rules `myorg/secret read` and `myorg/* write`, removing `myorg/secret` gives `myorg/secret` write access. With `@origin read` in front of `@remotes write`, removing `@origin` gives the origin repo write access.

What remove does not take back, an accepted risk:

- Clones, fetches and pushes that already happened, and anything the agent read.
- Clone and fetch of a public repo. They go on without the token.
- A request that the proxy already allowed runs to its end, also a long push.

### list github

One line per rule, numbered from 1: the match, the permission set and `config` or `added`. The numbers are the ones that deny messages and the log use.

```
github
  1  myorg/app  write  added
  2  @origin    write  config
```

- A placeholder rule shows like any rule. It shows no set. The session log has the sets, see [current-repo.md](current-repo.md#placeholders).
- Without a section and no added rule it shows `no github section`, like the deny message and the start line.

### How the proxy sees it

The proxy checks every request against the rules as they are when the request arrives. This holds for new requests on a connection that is already open. A change never closes a connection. The cache of node lookups is kept, it holds repo names and not decisions, see [github-proxy.md](github-proxy.md#graphql-mutations).

## SSH

`add ssh ENTRY...` allows more `user@host` pairs. `remove ssh ENTRY...` takes them away. `list ssh` shows them.

### Setup at start

Every session starts the SSH agent filter, the relay, the env vars and the mounts, also with no SSH host at start, see [ssh.md](ssh.md). The allowlist is then empty.

Why prepare always:

- The env of a running container cannot change. A mount can be added, see [Directories](#directories). Without them, `add ssh` could only work in sessions that started with SSH hosts.
- With an empty allowlist the filter denies every request, also the list of public keys. The container learns no key.
- ssh in the container refuses unknown hosts by default, because the `ssh/` dir has an empty `known_hosts`. This is not the limit. The agent can override it with `-o` options and log in with a password. The filter is the real limit: no login with a key of the host agent.

What it costs:

- One more listener on the host loopback in every session, behind its own password.
- The relay starts in every session.

Relay failure:

- stillsuit tells the start script whether the session has SSH hosts at start, with its first argument `required` or `optional`, see [image.md](image.md#the-ssh-relay).
- With SSH hosts at start, a relay that does not start ends the session with exit code 122 before claude runs, see [cli.md](cli.md#exit-codes).
- With an empty allowlist at start, a relay that does not start is not fatal. The start script prints a warning in the terminal and claude runs.
- A later `add ssh` in such a session still changes the allowlist. The relay is not started again, so ssh in the container has no agent and every login with a key fails. Nothing more is exposed. stillsuit on the host cannot see the failure, so `add ssh` does not warn. Start a new session to use SSH.

### add ssh

- Entries follow the rules of `--ssh-host`, see [cli.md](cli.md#ssh-hosts). A bad entry is an error with exit code 2.
- The session runs the same checks as at start for the new entries, see [ssh.md](ssh.md#known-hosts-files): `ssh -G`, the known_hosts paths, the files and a usable key. A failed check is an error with exit code 1. The message is the same as at start.
- The host agent is the one in `SSH_AUTH_SOCK` of the session process at start. The env of the command plays no part, unlike for `add aws`. If it was unset at start, or the agent does not answer, the add fails with exit code 1.
- All entries of one command pass the checks, or nothing changes.
- An entry that the session already has counts once. The command says it is already allowed.

### remove ssh

- Removes the entries. Two entries are equal by the duplicate rule in [cli.md](cli.md#ssh-hosts).
- An entry that the session does not have is an error with exit code 2. Nothing changes.
- Entries from the config or from `--ssh-host` can be removed too.

What remove does not take back, an accepted risk:

- An ssh connection that is already open stays open. Removing an entry does not close it.
- ssh connection sharing (`ControlMaster`) can open new sessions over such a connection without a new signature.
- Changes made on the remote host stay, for example a new key in `authorized_keys`.

### list ssh

One line per entry, as written, with `config` or `added` and the number of host keys and CA keys found.

### How the filter and the container see it

- The filter checks every bind and every sign request against the allowlist and keys as they are when the request arrives. A bind accepted before a remove counts only for hosts that are still allowed.
- The host keys and CA keys of a new entry come from its own files, read at the add. The keys of other entries do not change. They stay as read at start or at their add.
- `@revoked` keys only grow. The revoked keys of every file read for an add apply to every allowed host from then on. A remove never drops a revoked key.
- The session `ssh/known_hosts` is rewritten in place for every change. ssh in the container reads it on each connection. A connection during the rewrite can fail with a host key error. A retry works. This is accepted.

## GitLab

`add gitlab MATCH PERMISSIONS` adds one rule. `remove gitlab MATCH...` removes rules. `list gitlab` shows the rules.

GitLab enforces the rules through the scope of the session token, see [gitlab.md](gitlab.md). A token cannot change its scope. So every change mints a new token for the new rules and revokes the old one, see [gitlab.md](gitlab.md#changes-during-a-session).

The rules are the only access, the current repo included, as for GitHub.

### GitLab setup at start

Every session with a `gitlab` section sets up GitLab in the container, also when nothing was minted at start: the `gitlab/` mount, `STILLSUIT_GITLAB_HOST`, `STILLSUIT_GITLAB_ROOT` with a context root, and the git config. The token file exists only while the session has a token. See [gitlab.md](gitlab.md#in-the-container).

Why prepare always: the env of a running container cannot change. Without it, `add gitlab` could only work in sessions that minted a token at start.

A session without a `gitlab` section has no host and no host token. `add gitlab` and `remove gitlab` then fail with exit code 1 and say that the session has no `gitlab` section. Add one to the config and start a new session.

### add gitlab

- MATCH and PERMISSIONS follow the rules of the `gitlab` section, see [cli.md](cli.md#the-gitlab-section). A bad rule is an error with exit code 2.
- MATCH can be a placeholder, as for [add github](#add-github). It uses the sets of the start.
- The new rule goes to the front of the list, so it wins over every older rule. `--last` puts it at the end. This is the same as for GitHub, see [add github](#add-github).
- A rule with the same match, compared without case, is removed first. So `add` also changes the permission of an existing rule.
- The session lists the projects again, matches them against the new rules, and mints a new token, see [gitlab.md](gitlab.md#changes-during-a-session).
- A new rule that matches no project is an error with exit code 1. Nothing changes. The message names the match. This holds for a placeholder with an empty set too.
- The command prints the number of projects per permission set of the new token.

### remove gitlab

- Removes the rules whose match equals MATCH, compared without case.
- A MATCH that no rule has is an error with exit code 2. Nothing changes.
- MATCH is checked first, as for [remove github](#remove-github). A placeholder rule is removed by its match like any rule.
- Rules from the config can be removed too.
- The session does not list the projects again. It uses the project list of the start or of the last kept add. A remove only takes rules away, so a new list could only add projects that no rule asked for at that time.
- The session first deletes the token file and revokes the old token. Then it mints a new token for the rules that are left, see [gitlab.md](gitlab.md#on-remove). The agent has no GitLab token for a moment.
- When no project is left for any rule, nothing is minted. The old token is revoked and the token file is deleted. The command prints `No gitlab project is left, the session has no GitLab token`.
- A remove can widen access. The first matching rule wins, so a project falls through to the next rule that matches. With the rules `team/secret read` and `team/** write`, removing `team/secret` gives `team/secret` write access.

### Failures of a change

`add gitlab` undoes a failed change:

- The project list, the mint or the new token file fails, or the change runs out of its time budget: the change is undone, see [gitlab.md](gitlab.md#on-add). The command exits 1 with the GitLab status and message, as at start, see [gitlab.md](gitlab.md#failures).
- The revoke of the old token fails: the change stays. The command prints a warning with the name and id of the old token and exits 0. The old token stays valid until a later change or the stop step revokes it, see [gitlab.md](gitlab.md#on-add).

`remove gitlab` fails closed:

- The delete of the token file, the revoke of the old token, the mint or the new token file fails, or the change runs out of its time budget: the remove stays. stillsuit still revokes the old token and revokes a new token that was minted or may have been minted. It deletes the token file. When the delete was the failing step, it tries again, and empties the file when that fails too. The command exits 1 with the error of the session. The session ends it with "The session has no GitLab token until the next change", or with "The token file still holds the old token" when the file can be neither deleted nor emptied, see [gitlab.md](gitlab.md#on-remove).
- When the revoke of the old token fails, nothing is minted. The command names the old token and its id. The old token stays valid at GitLab until a revoke succeeds. Every later GitLab change and the stop step retry it first.
- The session has no GitLab token until the next change. The agent may lose access. When the revoke of the old token succeeds, it never gets wider access than the rules ask for. When the revoke fails, the token file is still deleted or emptied, but a copy the agent made stays usable, see [gitlab.md](gitlab.md#accepted-risks).

For both, the host token is the one read at start. The env of the command plays no part, like for `add ssh`. A 401 gets one new read of the host token from `glab` and one retry, as at exit, see [gitlab.md](gitlab.md#host-token).

What a change does not take back, an accepted risk:

- The agent can have copied the old token. It stays valid until it is revoked, see above.
- Clones, fetches, pushes and merge request changes that already happened, and anything the agent read.

### list gitlab

One line per rule, numbered from 1: the match, the permission set and `config` or `added`. The numbers are the ones of the rule warnings at start and in the `gitlab rules` log line, see [gitlab.md](gitlab.md#failures) and [Logging](#logging).

```
gitlab
  1  team/app  write  added
  2  @origin   read   config
  3  team/**   read   config
```

- A rule that matches no project still has its line. A placeholder rule shows like any rule, with no set.
- Without a `gitlab` section the kind shows `no gitlab section`.
- With a section and no rule, it shows `none`.
- The lines are the same when nothing was minted.

In `ps` the GITLAB column counts the rules.

## Directories

`add dir PATH...` mounts more host dirs into the running container, read-only by default. `remove dir PATH...` takes added dirs away. `list dir` shows the project dir and the added dirs.

The container keeps running. Processes that already run, claude too, see a new dir at once. stillsuit attaches the dir in the mount namespace of the container, see [container.md](container.md#dirs-in-a-running-session).

Text from the dir mount helper in messages and log lines has its control characters written as `\xNN`. It can hold a path that the agent controls.

### add dir

- The command resolves PATH with the path rules of `--add-dir`: `~` expansion, a relative path is relative to the current dir of the command, symlinks are resolved on the host. See [cli.md](cli.md#added-dirs).
- PATH takes the mode suffix of `--add-dir`: `PATH:ro`, `PATH:rw`, or a plain `PATH`, which is read-only. A bad suffix fails with exit code 2 and nothing is sent. See [cli.md](cli.md#added-dirs).
- The command checks that the dir exists and is a dir. Otherwise the add fails with exit code 2 and nothing is sent. The command sends the resolved paths with their modes.
- The session runs all other checks below. The container must run. Before it runs the add fails with exit code 1, as for `exec`.
- The session must have recorded the mount namespace of the container at start, see [container.md](container.md#record-at-start). While the record still runs, the add fails with exit code 1 and says that the session is starting. After a failed record it fails with exit code 1 and says to start a new session to change dirs. Four cases give another message: a kernel older than Linux 6.8 names the missing call, a failed read of the machine shares gives the error of the read, a missing helper says that it is not built in, and a share that covers the dir of the helper copy says so. See [container.md](container.md#record-at-start).
- On a macOS build without the embedded helper, the add fails with exit code 1 and says that the helper is not built in, see [container.md](container.md#where-the-helper-runs).
- The session runs the same checks as at start: the refused dirs, the podman storage dirs included, and `:` or `,` in the path, see [cli.md](cli.md#refused-dirs). The exit codes and messages are the same as at start, except that a message names `add dir` and not `--add-dir`.
- The session finds the host mise dir and the host global mise files again, with the host env of the start, and refuses their dirs as at start, see [cli.md](cli.md#host-global-mise-dirs). A symlink loop, or a target that cannot be resolved for another reason, exits 1. The message names the path. The log gets a `fail` line with `reason=mise-global`.
- On macOS the dir must be under a dir that the podman machine shares at the same path, by default the home dir. Otherwise the add fails with exit code 1 and says that the podman machine does not share the dir. A new share needs a restart of the machine.
- The session reads the shares once, at the record step at start, see [container.md](container.md#record-at-start). A change of the shares needs a restart of the machine, which ends the container too. When the read failed, the record fails before the helper runs, because the helper needs the shares to check its copy in the machine. Then every add and remove fails as below.
- The session reads the shares from the config file of the machine of the active podman connection, not of the default machine. `podman machine inspect` does not show them. `podman machine inspect --format '{{.ConfigDir.Path}}'` names the dir of the file, and the file is `<name>.json` in it. A share counts when its `Source` equals its `Target` in the `Mounts` list. Tests use a stub `podman` and a fake config file.
- The config file is internal to podman and can change. If it cannot be read, is not valid JSON, has no `Mounts` list with `Source` and `Target`, or has a mount with a relative `Target`, add and remove fail closed with exit code 1. The message says that stillsuit cannot read the shares of the podman machine and names the file.
- The dir is mounted at its resolved path with its mode, like at start. A `ro` dir is read-only, also the mounts below it. Unlike at start, a `ro` dir with a host mount or a machine share below it is not refused, see [container.md](container.md#host-mounts-below-a-ro-dir).
- All paths of one command pass the checks, or nothing changes. If the mount of one dir fails, the dirs that this command already mounted are detached again.
- If such an undo detach fails too, that dir stays mounted. The command exits 1 and names the dir. The log gets an `add dir` line for each dir that stays, then the `fail` line. `list dir` shows the dirs that stay.

Overlaps, compared on resolved paths, with the dirs the session has at that moment. The nearest dir wins, as at start, see [cli.md](cli.md#added-dirs). The project dir counts as a `rw` dir.

| Case | Result |
| --- | --- |
| equal to the project dir, in any mode | no change. The command says that the dir is the project dir and always read-write |
| equal to an added dir with the same mode | no change. The command says that the session already has the dir |
| equal to an added dir with another mode | refused, exit 2. The message names the mode the dir has and says to remove it first |
| inside the project dir or inside a dir with a mount of its own, same mode as the nearest of them | no change. The command says that the dir is already covered and names the outer dir |
| inside the project dir or inside a dir with a mount of its own, other mode than the nearest of them | mounted on top of the outer mount, see [Nested dirs](#nested-dirs) |
| contains the project dir or added dirs, all with the same mode as the new dir | allowed. It is mounted on top of them, see [Nested dirs](#nested-dirs) |
| contains the project dir with another mode, so the new dir is `ro`, and no added dir with another mode outside the project dir | allowed. It is mounted on top, and a clone of the project mount on top of it. The project dir stays `rw`. See [Nested dirs](#nested-dirs) |
| contains an added dir with another mode, not counting the dirs inside the project dir when the project gets a clone | refused, exit 1. The message names the inner dir and its mode. It says to remove the inner dir, add the outer dir, then add the inner dir again |
| none of the above | mounted |

None of the no-change cases is an error. They exit 0 and get no line in `list dir`. Within one command, an earlier path of the same command counts as a dir of the session, with its mode.

The refusal of a containing dir keeps nearest-wins simple. A new outer mount hides the mounts below it, so a dir below with another mode would lose its mode. The project dir is the exception, it gets the clone. With the order of the hint each dir keeps its mode, because the inner dir then lies on top of the outer one.

The project clone needs a mount of the project dir with a mount id the session knows. There is none when a `rw` added dir contains the project dir, or when the record at start read no id for it. Then an add that needs the clone fails with exit code 1, and the message says to start a new session with `--add-dir`. See [container.md](container.md#dirs-in-a-running-session).

One command can add only one dir that needs the clone. With two the add fails with exit code 1 and says to add them in separate commands.

After each mounted dir the command prints a hint for claude on stderr:

```
stillsuit: added ~/src/shared (ro)
stillsuit: claude does not know the dir yet. In claude run: /add-dir /home/me/src/shared
```

stillsuit cannot tell a running claude about a new dir. The hint holds the resolved absolute path. The no-change cases print the hint too, except for the project dir. claude may not know a covered dir yet.

A no-change add prints one of these lines in place of the `added` line, then the hint:

```
stillsuit: ~/src/shared (ro) is already in the session
stillsuit: ~/src/shared/lib (ro) is already covered by ~/src/shared
```

The `added` line and these lines name the mode. For the project dir the line is the notice of the start, with no hint:

```
stillsuit: ~/src/app is the project dir, always read-write
```

### remove dir

- The command resolves PATH with the same path rules. A path that no longer exists on the host is taken as written, with `~` expanded and made absolute.
- PATH takes no mode. A value with `:ro` or `:rw` fails with exit code 2 and nothing is sent.
- The session runs all other checks. The container must run and the session must have its mount namespace, as for `add dir`.
- PATH must equal an added dir of the session, a dir from `--add-dir` or one added during the session. Otherwise the remove fails with exit code 2. Nothing changes.
- The project dir cannot be removed. Exit code 1.
- On a macOS build without the embedded helper, the remove fails with exit code 1 and says that the helper is not built in, see [container.md](container.md#where-the-helper-runs).
- The mount is detached in the container. The dir is gone at once for every process, except for what they already hold open.
- The empty mount point stays in the container. stillsuit never deletes a mount point, it could be a real host dir.
- All paths of one command pass the checks, or nothing changes. Within one command the paths are removed in the order given.
- If the mount of a dir is gone already, because the kernel no longer knows its mount id, the dir counts as removed. Its line goes away. The command says that the dir was no longer mounted and exits 0. The log gets its `remove dir` line with `gone` after the mount id.
- If a detach fails, the dirs before it stay removed, and that dir and the dirs after it stay mounted. The command exits 1 and names the dir that failed. The log gets a `remove dir` line for each removed dir, then the `fail` line. `list dir` shows the dirs that stay.

The session refuses, with exit code 1, to remove:

- a dir that a later added dir covers. The message names that dir and says to remove it first, see [Nested dirs](#nested-dirs). This holds also for an added dir inside the project dir after a `ro` dir was added over the project dir.
- a dir when another added dir with a mount of its own lies strictly inside it and was mounted on top of it. The detach would take the inner mount along. The message names the inner dir and says to remove it first. The project clone of an `add dir` is not such a mount. It goes along, and the project mount below shows again, see [Nested dirs](#nested-dirs).
- a dir from `--add-dir` that contains the project dir. A `rw` one replaced the project mount at start. A `ro` one has the project mount on top of it, and the detach would take it along. See [container.md](container.md#mounts). A remove would take the project dir away from claude. The message says that the dir stays for the whole session.
- a dir from `--add-dir` with no mount of its own, because it is inside the project dir or inside another added dir. It stays visible through the outer dir. The message names the outer dir.
- a dir from `--add-dir` whose mount id the session could not read at start, see [container.md](container.md#record-at-start). The message says to start a new session without it.

Removing a dir from `--add-dir` that contains other dirs from `--add-dir` with no mount of their own removes their lines too. The command names each one.

claude keeps a removed dir in its list of dirs and finds it empty. Tell it yourself.

What remove does not take back, an accepted risk:

- A process that holds a file open in the removed dir keeps that handle. It can still read and write the file. A process whose working dir is in the removed dir keeps it too.
- Anything the agent already read or wrote.

### Nested dirs

An added dir can contain the project dir or other added dirs. Each has its own mount.

A dir added during the session that contains dirs with the same mode lies on top of them:

- The outer dir shows the host dir. The inner dirs are part of it on the host, so the files are the same. The mode is the same too.
- The inner mounts stay, hidden under the outer one. Their lines stay in `list dir`.
- A hidden dir cannot be removed. Remove the outer dir first. That brings the inner mounts back, intact.

A dir with another mode than the nearest dir around it lies on top of the outer one:

- It keeps its own mode. A `rw` project dir inside a `ro` added dir from `--add-dir` stays writable.
- An added dir can be removed. The path then has the mode of the outer dir again. The project dir stays.
- The outer dir cannot be removed while it is there.

A `ro` dir added during the session that contains the `rw` project dir gets a clone of the project mount on top, see [container.md](container.md#dirs-in-a-running-session):

- The project dir stays writable. The dirs inside it keep their mounts and modes.
- An added dir inside the project dir with a mount of its own lies under the outer dir. It cannot be removed while the outer dir is there.
- `remove dir` of the outer dir takes the clone along. The project mount below shows again, unchanged.
- A dir added later inside the outer dir, for example a `rw` sibling of the project dir, lies on top of the outer dir. The outer dir cannot be removed while it is there.
- The session tracks each mount by its mount id, not by its path. So it always detaches its own mount, never one that the agent or another add put at the same path.

### list dir

One line per dir: the path with the home dir written as `~`, the mode and `project` or `added`. The project dir comes first, then the dirs from `--add-dir` in the order given, then the dirs added during the session in the order of their add. The path is escaped like the dir path in the start output: like a URL, but never cut, see [current-repo.md](current-repo.md#output).

```
dir
  ~/src/app     rw  project
  ~/src/shared  ro  added
```

- The mode is `rw` or `ro`. The project dir is always `rw`. A dir with no mount of its own shows its own mode. It is the mode of the nearest dir around it.
- A dir from `--add-dir` that equals the project dir has no line. A dir given twice has one line.
- A dir from `--add-dir` inside the project dir or inside another dir from `--add-dir` has a line. With the same mode as the nearest outer dir it has no mount of its own, but claude gets it as `--add-dir`.
- The project dir has its line also when an added dir contains it and it has no mount of its own.
- A dir added during the session has a line only when it got a mount.

In `ps` the DIRS column counts the `added` lines.

## Logging

Every change goes to the session log, see [session.md](session.md#logs). The command also prints the result.

```
control: add aws dev expires=2026-11-03T18:12:00+01:00
control: remove aws dev
control: add tfc example-org/team-a expires=2026-11-03T18:12:00Z
control: remove tfc example-org/team-a
control: fail add tfc example-org/team-a reason=tfc-api
control: add github 1=myorg/app:write
control: github rules 1=myorg/app:write 2=myorg/*:read
control: add gitlab 1=team/app:write
control: gitlab rules 1=team/app:write 2=team/**:read
control: remove gitlab team/app
control: add ssh deploy@build.example.com keys=2 cas=0
control: remove ssh deploy@build.example.com
control: add dir /home/me/src/shared mode=ro mount=412
control: remove dir /home/me/src/shared mount=412
control: remove dir /home/me/src/old mount=398 gone
control: exec bash
control: fail exec bash reason=no-container
control: deny peer uid=1001
control: fail add ssh deploy@build.example.com reason=no-usable-key
control: fail add aws reason=version
control: fail add gitlab team/new reason=no-project
```

- After each GitHub change, a `github rules` line shows the whole list. The rule numbers in later `cfg=<n>` lines and deny messages refer to it.
- After each GitLab change, a `gitlab rules` line shows the whole list. The mint and revoke lines follow, see [gitlab.md](gitlab.md#logging).
- A dir line holds the resolved absolute path, escaped like in `list dir`, and the mount id. An `add dir` line also holds the mode. A no-change add gets an `add dir` line with `covered-by=<dir>` in place of the mount id. For a dir that is covered, `<dir>` is the outer dir. For an equal dir, it is that same dir.
- A failed change gets a `fail` line with a short reason.
- The reason is `not-found` for a value the session lacks and `bad-request` for a payload it cannot use, the same for all kinds. Other words, like `bad-rule` or `write`, name one case.
- The GitLab reasons:
  - `no-gitlab-section`: the session has no `gitlab` section
  - `no-project`: a new rule matches no project
  - `gitlab-api`: the project list or the mint fails, or the change runs out of time outside the revoke
  - `token-file`: the new token file cannot be written, or deleted in a remove
  - `revoke`: the revoke of the old token fails in a remove, also when the delete of the token file fails too, also when the time budget cuts it off
  - `record`: a token record cannot be written
  - `ending`: the stop step cut the change off
- A failed tfc change logs `reason=tfc-api`. See [tfc.md](tfc.md#output-and-logging).
- A dir helper that runs out of its 10 seconds gets `reason=helper-timeout`.
- On macOS a dir change whose helper did not run gets one of these reasons. Nothing changed. The command exits 1 and its message says why:
  - `no-helper`: the build has no helper, or none for the arch of the machine
  - `helper-copy`: the copy of the helper in the machine still fails its check after it was written
  - `helper-copy-timeout`: the copy into the machine ran out of its 10 seconds
  - `helper-shared`: a share of the machine covers the dir of the copy
- A failed `remove gitlab` keeps the change. So it gets the `gitlab rules` line before its `fail` line.
- A refused `exec` gets a `fail exec` line with the first word of the command and `reason=no-container`.
- A refused version mismatch gets a `fail` line with `reason=version`, because the session sees the request. The mode check of the session dir and socket runs in the command before it connects. The session never sees it, so it is not logged.
- The log never holds AWS secrets, the GitHub token, a password or the arguments of `exec`.

## Exit codes

| Code | Case |
| --- | --- |
| 0 | the command did what it was asked, `ps` with no session, `prune` with nothing to remove, `-h` |
| 1 | no running session, the session is not running, is starting, is busy or does not answer, also after the send, is ending, has no control channel or runs another version, a session dir or socket with the wrong owner or mode, the container does not run yet for `exec` or a dir change, a failed export or SSH check, a value the session refuses, a GitLab change in a session without a `gitlab` section, a failed project list, mint or token file write, a failed TFC login, mint or delete, an `add tfc` of a team the session has, a GitLab change that runs out of time, a failed revoke of the old token in `remove gitlab`, a new GitLab rule that matches no project, a dir change without the recorded mount namespace, a dir the podman machine does not share, machine shares that cannot be read, a helper copy that fails its check, `:` or `,` in a dir path, an added dir that contains an added dir with another mode, an add that needs a project clone without a known project mount, two adds in one command that need a project clone, a failed mount or detach, a dir that cannot be removed, a symlink loop or an unresolvable target of the host global mise files at `add dir`, a menu with nothing to choose, an aborted prompt or menu, running as root, `init` with an existing config file or a failed write, `prune` when podman is not usable or a removal fails for another reason than use |
| 2 | bad arguments, an unknown kind or flag, `init` without a terminal or a bad GitLab host in it, a missing kind or value without a terminal, a bad value, a value the session does not have, a bad dir mode or a mode on `remove dir`, a dir the session has with another mode, a refused dir or one that does not exist, an unknown session id or a prefix that fits none or several, several sessions without a terminal |
| 130 | Ctrl-C at a prompt or menu, a menu ended by SIGTERM or SIGHUP, or before the request is sent. After the send the result is unknown, see [Control channel](#control-channel). The command says so, points to `list` and exits with 130 too |
| exec | the code of the shell or command. 125, 126 and 127 from podman. podman's code when the session stops during `exec` |

The exit codes of `login` are in [mcp.md](mcp.md#exit-codes).

Errors start with `stillsuit:` and go to stderr.

## Cleanup

The cleanup guarantee in [session.md](session.md#stop) also covers the control channel: after exit, no socket listens and no `control.sock` is left. A change is never kept past the session. The next session starts from the config and the flags.

## Rejected ideas

| Idea | Why not |
| --- | --- |
| A `stillsuit resume` command | Resume is a claude argument and stays passthrough: `stillsuit -- --resume`. |
| Keeping or recycling containers between sessions | Every session starts from the image and ends with no container. A kept container would carry what the agent left in it. |
| A control channel on a TCP port | The container reaches the host loopback on listed ports, or with `["*"]`. |
| Writing changes back to the config file | Changes are for the running session. Saved setups come as per-project profiles, see [../roadmap.md](../roadmap.md). |
| A profile or a config file in the project dir | The agent can write there. |
| Changing the mode of a dir in place | Remove the dir and add it again with the new mode. |
| A full-screen terminal interface | Prompts and an inline picker are enough. |
| huh | It filters on one substring only. |
| go-fuzzyfinder | It treats the space as a character and is full screen. |
| bubbles/list | It needs `/` before typing and brings extra chrome. |
| Fuzzy matching or ranking in the picker | Words in any order are enough and keep the order of the items. |
| A numbered line prompt with a filter | The picker replaces it. |
| Typing a number to pick | Digits are filter text. |
| Several choices in one menu | A menu takes one choice. Give several as arguments. |

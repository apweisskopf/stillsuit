# Session control

A running session can be changed from the host. The developer runs `stillsuit` with a command word in another terminal. The command talks to the stillsuit process of the session over a control channel.

What can be changed, by kind:

- `aws`: AWS profiles
- `github`: GitHub rules
- `gitlab`: GitLab rules
- `ssh`: SSH hosts

Commands:

- `add` gives the session more of a kind
- `remove` takes something away
- `list` shows everything the session has
- `ps` lists the running sessions
- `exec` runs a shell or a command in the container of a session

Rules for every change:

- A change applies to the running session only. It ends with the session.
- Nothing is written back to the config file. The next session starts from the config and the flags again.
- A change never needs a restart of the container or of claude.
- claude is not told about a change. Tell it yourself, for example "you can now push to myorg/app".

Directories cannot be changed in a running session yet. `list` and `ps` show them, see [Directories](#directories). A guided setup on first start is not in this feature either. Their words are reserved, see [Commands](#commands).

## Commands

```
stillsuit ps
stillsuit list [-s ID] [KIND]
stillsuit add [-s ID] [KIND [VALUE...]]
stillsuit remove [-s ID] [KIND [VALUE...]]
stillsuit exec [-s ID] [-- COMMAND [ARGS...]]
```

The values per kind:

```
stillsuit add aws [PROFILE...]
stillsuit add github [--last] [MATCH PERMISSIONS]
stillsuit add gitlab [--last] [MATCH PERMISSIONS]
stillsuit add ssh [USER@HOST[:PORT]...]
stillsuit remove aws [PROFILE...]
stillsuit remove github [MATCH...]
stillsuit remove gitlab [MATCH...]
stillsuit remove ssh [USER@HOST[:PORT]...]
```

Reserved command words: `add`, `list`, `remove`, `exec`, `ps` and `init`.

- A reserved word counts only as the very first argument. `stillsuit ps` is a command. `stillsuit -p ps` sends `-p ps` to claude.
- Any other first argument starts a session, see [cli.md](cli.md). Startup flags such as `--config` come after `stillsuit` and before the claude args, never in front of a command word.
- `--` as the first argument forces a session start. `stillsuit -- ps` starts a session and claude gets `-- ps`. This is the way to send a reserved word to claude as a prompt.
- `init` is reserved for a later feature. It prints a short message that the command is not available yet and exits with code 2.

Kinds: `aws`, `github`, `gitlab`, `ssh` and `dir`. The kind is the first argument after the command word that is not a flag.

- `dir` works with `list` only. With `add` and `remove` it is reserved for a later feature. It prints a short message that the kind is not available yet and exits with code 2.
- An unknown kind is an error with exit code 2.

Flags and arguments:

- `-s ID` and `--session ID` choose the session, see [Choosing a session](#choosing-a-session). The `=` form works too.
- `--last` belongs to `add github` and `add gitlab`. With another kind or without a kind it is an error with exit code 2.
- `-h` and `--help` after a command word print the usage of that command and exit 0.
- Flags of a command can stand anywhere after the command word and before a bare `--`. After `--`, nothing is parsed.
- Only `exec` takes a bare `--`. After `add`, `remove` or `list` it is an error with exit code 2. For `exec`, a bare `--` with nothing after it is an error with exit code 2.
- An unknown flag, a value after `list KIND` or an argument to `ps` is an error with exit code 2. The message shows the usage of the command.
- Startup flags (`--add-dir`, `--aws-profile`, `--ssh-host`, `--config`, `--rebuild`, `--rebuild-all`) after a command word are unknown flags. A command never reads the config file.
- A command refuses to run as root, like a session start.

Resume stays a claude argument, for example `stillsuit --resume` or `stillsuit -- --resume`. There is no `resume` command.

### Output

- `list` and `ps` print their result on stdout.
- Everything else goes to stderr: the success lines of `add` and `remove`, progress such as the AWS export and the SSH checks, menus, prompts and errors.

### Prompts

There is no full-screen interface. Prompts are plain lines and numbered menus.

- stillsuit is interactive when stdin and stderr are both terminals.
- A menu shows one numbered line per choice. The developer types a number and Enter. A bad entry asks again.
- A menu with one choice is not shown. That choice is taken and the command names it on stderr. This holds for sessions, kinds and items.
- A menu with no choice is not shown. The command says that there is nothing to choose and exits 1.
- Empty input or end of input at a prompt aborts with exit code 1 and changes nothing. Ctrl-C aborts with exit code 130.
- Without a terminal there is no prompt. A missing kind or value is an error with exit code 2, also when there is only one choice. The message says which argument to give.
- When all values are given, there is no prompt.
- With some values given, the command asks only for what is missing in a terminal. For example `add github MATCH` asks for the permission. Without a terminal it exits with code 2.

A missing value is asked for in a terminal:

| Command | Asks for |
| --- | --- |
| `add` | a menu of the kinds, then the values of that kind as below |
| `add aws` | a menu of all host profiles from `aws configure list-profiles`. Those the session already has are marked `(refresh)` |
| `add github` | the match, then a menu of the permission sets |
| `add gitlab` | the match, then a menu of the permission sets |
| `add ssh` | one entry as a line |
| `remove` | a menu of everything the session has, numbered across kinds |
| `remove aws` | a menu of the session profiles |
| `remove github` | a menu of the session rules |
| `remove gitlab` | a menu of the session rules |
| `remove ssh` | a menu of the session entries |

The kind menu shows `aws`, `github`, `gitlab` and `ssh`, with one exception below. The `remove` menu holds the items of these four kinds only. It shows the kind in front of each item:

```
1  aws     dev
2  github  myorg/app  write
3  gitlab  team/**    write
4  ssh     deploy@build.example.com
```

- Default grants are not in the `remove` menu. They cannot be removed, see [remove github](#remove-github).
- `add gitlab` in a session without a `gitlab` section fails before it asks for anything, see [add gitlab](#add-gitlab). The command learns this from the counts of the session, the same request that `ps` uses, before the first prompt. The kind menu of `add` then leaves `gitlab` out. The section check comes first. Without a section, a missing or bad value also exits 1.

A menu takes one choice. To add or remove several at once, give them as arguments.

### Choosing a session

Every command except `ps` acts on one session. The session is chosen first, then the kind and the values.

- `-s ID` names it. ID is the session id as `ps` shows it, or a prefix of it that fits exactly one running session. An exact match of an id wins over a prefix match of another. A prefix that fits none or several is an error with exit code 2. The message for several lists them.
- A full id whose session dir exists but whose lock is free names a session that is not running. The command says so and exits 1. A full id with no session dir is unknown, exit 2.
- Without `-s`, when exactly one session runs, that one is used, also without a terminal. The command prints its id and project dir to stderr first. This can be a session that is starting or ending, see [Control channel](#control-channel). The command then says so and exits 1.
- Without `-s` and with several sessions, an interactive run shows the menu below. Without a terminal it is an error with exit code 2 that says to use `-s`.
- With no running session, the command says so and exits 1. With `-s X` and no running session, it exits 2.

The menu shows the same lines as `ps`, numbered. Scripts use `-s`, they never see a menu.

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
| GITHUB | the number of GitHub rules, `-` when the session has no `github` section, no rule was added and no default grant is active. With default grants for the current repo the count is `N+D`: `N` rules and `D` default grants, so `0+1` is one default grant and no rule. See [GitHub](#github). |
| GITLAB | the number of GitLab rules of the session, from the config and added, `-` when the session has no `gitlab` section. With default grants for the current repo the count is `N+D`, as for GITHUB. See [GitLab](#gitlab). |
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
- the project dir and the added dirs, resolved
- the start time
- the stillsuit version

It holds no secret. It is written once and deleted with the session dir. The counts come from the session itself over the control channel, because they change during the session.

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
  1  team/**  write  config
  -  g/app    read   default for remote origin
ssh
  deploy@build.example.com  config  keys=2 cas=0
dir
  ~/src/app     rw  project
  ~/src/shared  rw  added
```

- The kinds come in this order: `aws`, `github`, `gitlab`, `ssh`, `dir`.
- Each kind shows the lines described in [list aws](#list-aws), [list github](#list-github), [list gitlab](#list-gitlab), [list ssh](#list-ssh) and [list dir](#list-dir).
- A kind with nothing shows `none` under its name. For `github` without a `github` section and no added rule, it shows `no github section`, unless a default grant is active, see [list github](#list-github). For `gitlab` without a `gitlab` section, it shows `no gitlab section`.
- The output is for people. The layout may change.

## Control channel

The stillsuit process of each session listens on a unix socket, `control.sock` in its session dir.

The file system is the boundary:

- The container runs as the developer. With rootless podman and `--userns=keep-id`, container processes run under the developer's uid on the host, see [container.md](container.md). So a check of the uid does not tell the container from the host.
- The container cannot reach the socket because no path to it is mounted. A unix socket can only be reached through the file system.
- The session dir itself is never mounted into the container. Only the entries listed in [container.md](container.md#mounts) are, and `control.sock` and `session.json` are not among them. No dir the developer adds can expose it either, because the state dir is refused, see [cli.md](cli.md#refused-dirs).
- Never a TCP port. The container reaches the host loopback, see [overview.md](overview.md#accepted-risks).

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
- The command waits at most 30 seconds for an answer. The time it waits for its turn counts too. Then it exits 1 and says that the session is busy or does not answer. The SSH checks can take up to 10 seconds, see [ssh.md](ssh.md#known-hosts-files). The timeout is a setting in tests.
- `add gitlab` and `remove gitlab` wait at most 3 minutes. The change itself has a budget of 2 minutes 30 seconds, see [gitlab.md](gitlab.md#changes-during-a-session). Other commands wait for their turn behind such a change and can time out.

Lifetime:

- The socket starts to listen after the GitHub proxy and the SSH agent filter, before the container starts, see [session.md](session.md#start). Changes made before the container runs apply to it from the start. `exec` fails until the container runs, see [exec](#exec).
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

The shell runs inside the boundary. The agent can have left files in the home dir or the project dir that the shell reads, for example a `~/.bashrc`. They run in the container, not on the host.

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

## GitHub

`add github MATCH PERMISSIONS` adds one rule. `remove github MATCH...` removes rules. `list github` shows the rules in order.

The default grants for the current repo are not rules, see [current-repo.md](current-repo.md). They are fixed at start and stay for the whole session. `ps` and `list github` show the active ones. A default of level `no` grants nothing and is not shown.

### add github

- MATCH and PERMISSIONS follow the rules of the `github` section, see [cli.md](cli.md#the-github-section). A bad rule is an error with exit code 2.
- The new rule goes to the front of the list, so it wins over every older rule. `--last` puts it at the end. A rule added during a session is meant to apply now. At the end it would often sit behind a wider rule and never match.
- A rule with the same match, compared without case, is removed first. So `add` also changes the permission of an existing rule.
- The first rule added to a session without a `github` section starts the list. From then on, denials say `no github rule matches` and no longer `no github section`.
- The first rule also opens the few repo-less reads, such as `GET /user`, that are allowed whenever any rule exists, see [github-proxy.md](github-proxy.md#how-a-request-is-tied-to-a-repo). With a default grant of `read` or `write` they are already open.
- An added rule wins over the default grant for the repos it matches, also when it grants less. So `add github` can lower a default grant.

### remove github

- Removes the rules whose match equals MATCH, compared without case.
- A MATCH that no rule has is an error with exit code 2. Nothing changes.
- Rules from the config can be removed too. Removing the last rule leaves an empty list. That denies all GitHub access, except what a default grant allows. The command prints `No github rule is left, all GitHub access is denied`, followed by `except the default grant for the current repo` when one default grant is active, or `except the default grants for the current repo` when several are.
- A remove can widen access. The first matching rule wins, so a repo falls through to the next rule that matches. With the rules `myorg/secret read` and `myorg/* write`, removing `myorg/secret` gives `myorg/secret` write access. Removing an added rule can also bring back a default grant that the rule lowered.
- A remove never removes the default grant. To start without it, set its level to `no` in the config, see [current-repo.md](current-repo.md).

What remove does not take back, an accepted risk:

- Clones, fetches and pushes that already happened, and anything the agent read.
- A request that the proxy already allowed runs to its end, also a long push.

### list github

One line per rule, numbered from 1: the match, the permission set and `config` or `added`. The numbers are the ones that deny messages and the log use.

After the rules, one line per active default grant for the current repo. It has no number, a `-` stands in its place. The source column reads `default for remote <name>`, as in the deny text. The repo and the remote name are escaped like in the deny text.

```
github
  1  myorg/app  write  added
  -  me/app     write  default for remote origin
```

- A rule that matches the repo of a default grant does not hide the line. The line shows the level the default would have without the rule.
- A session with a default grant and no `github` section shows the default lines, not `no github section`.

### How the proxy sees it

The proxy checks every request against the rules as they are when the request arrives. This holds for new requests on a connection that is already open. A change never closes a connection. The cache of node lookups is kept, it holds repo names and not decisions, see [github-proxy.md](github-proxy.md#graphql-mutations).

## SSH

`add ssh ENTRY...` allows more `user@host` pairs. `remove ssh ENTRY...` takes them away. `list ssh` shows them.

### Setup at start

Every session starts the SSH agent filter, the relay, the env vars and the mounts, also with no SSH host at start, see [ssh.md](ssh.md). The allowlist is then empty.

Why prepare always:

- The env of a running container cannot change, and a mount cannot be added without the work of the later directories feature. Without them, `add ssh` could only work in sessions that started with SSH hosts.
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

`add gitlab MATCH PERMISSIONS` adds one rule. `remove gitlab MATCH...` removes rules. `list gitlab` shows the rules and the default grants.

GitLab enforces the rules through the scope of the session token, see [gitlab.md](gitlab.md). A token cannot change its scope. So every change mints a new token for the new rules and revokes the old one, see [gitlab.md](gitlab.md#changes-during-a-session).

The default grants for the current repo are not rules. They are fixed at start and stay for the whole session, as for GitHub.

### GitLab setup at start

Every session with a `gitlab` section sets up GitLab in the container, also when nothing was minted at start: the `gitlab/` mount, `STILLSUIT_GITLAB_HOST`, `STILLSUIT_GITLAB_ROOT` with a context root, and the git config. The token file exists only while the session has a token. See [gitlab.md](gitlab.md#in-the-container).

Why prepare always: the env of a running container cannot change. Without it, `add gitlab` could only work in sessions that minted a token at start.

A session without a `gitlab` section has no host and no host token. `add gitlab` and `remove gitlab` then fail with exit code 1 and say that the session has no `gitlab` section. Add one to the config and start a new session.

### add gitlab

- MATCH and PERMISSIONS follow the rules of the `gitlab` section, see [cli.md](cli.md#the-gitlab-section). A bad rule is an error with exit code 2.
- The new rule goes to the front of the list, so it wins over every older rule. `--last` puts it at the end. This is the same as for GitHub, see [add github](#add-github).
- A rule with the same match, compared without case, is removed first. So `add` also changes the permission of an existing rule.
- The session lists the projects again, matches them against the new rules and the default grants, and mints a new token, see [gitlab.md](gitlab.md#changes-during-a-session).
- A new rule that matches no project is an error with exit code 1. Nothing changes. The message names the match.
- The command prints the number of projects per permission set of the new token.
- An added rule wins over the default grant for the projects it matches, also when it grants less. So `add gitlab` can lower a default grant.

### remove gitlab

- Removes the rules whose match equals MATCH, compared without case.
- A MATCH that no rule has is an error with exit code 2. Nothing changes.
- Rules from the config can be removed too.
- The session does not list the projects again. It uses the project list of the start or of the last kept add. A remove only takes rules away, so a new list could only add projects that no rule asked for at that time.
- The session first deletes the token file and revokes the old token. Then it mints a new token for the rules that are left, see [gitlab.md](gitlab.md#on-remove). The agent has no GitLab token for a moment.
- When no project is left for any rule or default grant, nothing is minted. The old token is revoked and the token file is deleted. The command prints `No gitlab project is left, the session has no GitLab token`.
- A remove can widen access. The first matching rule wins, so a project falls through to the next rule that matches. With the rules `team/secret read` and `team/** write`, removing `team/secret` gives `team/secret` write access. Removing an added rule can also bring back a default grant that the rule lowered.
- A remove never removes the default grant. To start without it, set its level to `no` in the config, see [current-repo.md](current-repo.md).

### Failures of a change

`add gitlab` undoes a failed change:

- The project list, the mint or the new token file fails, or the change runs out of its time budget: the change is undone. The rules and the old token stay as they were. The command exits 1 with the GitLab status and message, as at start, see [gitlab.md](gitlab.md#failures).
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

After the rules come the default lines. A default line is a default grant whose project is in the project list. It has no number, a `-` stands in its place. The source column reads `default for remote <name>`, as in the start line, see [current-repo.md](current-repo.md#output). The project path and the remote name are escaped the same way.

```
gitlab
  1  team/app  write  added
  2  team/**   read   config
  -  g/app     read   default for remote origin
```

- A rule that matches no project still has its line.
- A default grant for a project that is not in the project list grants nothing and has no line. The project list is the one of the start or of the last add that was kept, also when that add minted nothing. A remove does not list the projects again.
- Without a `gitlab` section the kind shows `no gitlab section`. Default grants need the section, see [current-repo.md](current-repo.md#levels).
- With a section, no rule and no default grant, it shows `none`.
- The lines are the same when nothing was minted.

In `ps` the GITLAB column counts the rule lines as `N` and the default lines as `D`.

## Directories

The project dir and the added dirs are fixed at start, see [cli.md](cli.md#added-dirs). A running session cannot change them yet. `list dir` and `ps` show them.

### list dir

One line per dir: the path with the home dir written as `~`, the mode and `project` or `added`. The project dir comes first, then the added dirs in the order given. The path is escaped like the dir path in the start output: like a URL, but never cut, see [current-repo.md](current-repo.md#output).

```
dir
  ~/src/app     rw  project
  ~/src/shared  rw  added
```

- The mode is `rw`. Every dir is mounted read-write.
- An added dir that equals the project dir has no line. An added dir given twice has one line.
- An added dir inside the project dir or inside another added dir has a line. It has no mount of its own, but claude gets it as `--add-dir`.
- The project dir has its line also when an added dir contains it and it has no mount of its own.

In `ps` the DIRS column counts the `added` lines.

## Logging

Every change goes to the session log, see [session.md](session.md#logs). The command also prints the result.

```
control: add aws dev expires=2026-11-03T18:12:00+01:00
control: remove aws dev
control: add github 1=myorg/app:write
control: github rules 1=myorg/app:write 2=myorg/*:read
control: add gitlab 1=team/app:write
control: gitlab rules 1=team/app:write 2=team/**:read
control: remove gitlab team/app
control: add ssh deploy@build.example.com keys=2 cas=0
control: remove ssh deploy@build.example.com
control: exec bash
control: fail exec bash reason=no-container
control: deny peer uid=1001
control: fail add ssh deploy@build.example.com reason=no-usable-key
control: fail add aws reason=version
control: fail add gitlab team/new reason=no-project
```

- After each GitHub change, a `github rules` line shows the whole list. The rule numbers in later `cfg=<n>` lines and deny messages refer to it.
- After each GitLab change, a `gitlab rules` line shows the whole list. The mint and revoke lines follow, see [gitlab.md](gitlab.md#logging).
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
- A failed `remove gitlab` keeps the change. So it gets the `gitlab rules` line before its `fail` line.
- A refused `exec` gets a `fail exec` line with the first word of the command and `reason=no-container`.
- A refused version mismatch gets a `fail` line with `reason=version`, because the session sees the request. The mode check of the session dir and socket runs in the command before it connects. The session never sees it, so it is not logged.
- The log never holds AWS secrets, the GitHub token, a password or the arguments of `exec`.

## Exit codes

| Code | Case |
| --- | --- |
| 0 | the command did what it was asked, `ps` with no session, `-h` |
| 1 | no running session, the session is not running, is starting, is busy or does not answer, also after the send, is ending, has no control channel or runs another version, a session dir or socket with the wrong owner or mode, the container does not run yet for `exec`, a failed export or SSH check, a value the session refuses, a GitLab change in a session without a `gitlab` section, a failed project list, mint or token file write, a GitLab change that runs out of time, a failed revoke of the old token in `remove gitlab`, a new GitLab rule that matches no project, a menu with nothing to choose, an aborted prompt, running as root |
| 2 | bad arguments, an unknown kind or flag, `init` or a reserved kind of a later feature, a missing kind or value without a terminal, a bad value, a value the session does not have, an unknown session id or a prefix that fits none or several, several sessions without a terminal |
| 130 | Ctrl-C at a prompt or before the request is sent. After the send the result is unknown, see [Control channel](#control-channel). The command says so, points to `list` and exits with 130 too |
| exec | the code of the shell or command. 125, 126 and 127 from podman. podman's code when the session stops during `exec` |

Errors start with `stillsuit:` and go to stderr.

## Cleanup

The cleanup guarantee in [session.md](session.md#stop) also covers the control channel: after exit, no socket listens and no `control.sock` is left. A change is never kept past the session. The next session starts from the config and the flags.

## Rejected ideas

| Idea | Why not |
| --- | --- |
| A `stillsuit resume` command | Resume is a claude argument and stays passthrough: `stillsuit --resume` or `stillsuit -- --resume`. |
| Keeping or recycling containers between sessions | Every session starts from the image and ends with no container. A kept container would carry what the agent left in it. |
| A control channel on a TCP port | The container reaches the host loopback. |
| Writing changes back to the config file | Changes are for the running session. Saved setups come as per-project profiles, see [../roadmap.md](../roadmap.md). |
| A profile or a config file in the project dir | The agent can write there. |
| A full-screen terminal interface or a TUI library | Plain prompts and numbered menus are enough. |

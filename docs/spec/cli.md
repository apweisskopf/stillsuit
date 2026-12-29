# CLI

```
stillsuit [--add-dir PATH[:ro|:rw]]... [--aws-profile NAME]... [--ssh-host USER@HOST]... [--tfc-team ORG/TEAM]... [--config PATH] [--rebuild-image] [--rebuild-all] [--rebuild-mise] [-- claude args...]
stillsuit COMMAND ...
```

stillsuit runs in the current dir. That dir is the project. `--add-dir` mounts more dirs next to it, see [Added dirs](#added-dirs).

The second form runs a command, mostly on a running session. COMMAND is one of the reserved words `add`, `list`, `remove`, `exec`, `ps`, `prune`, `login` and `init`, as the first argument. `--` as the first argument always starts a session. See [control.md](control.md#commands).

## Flags

| Flag | Meaning |
| --- | --- |
| `--add-dir PATH` | Mount this host dir into the container and give it to claude. Read-only by default, `PATH:rw` mounts it read-write. Takes exactly one value. Repeatable. `--add-dir=PATH` works too. Startup only, there is no config key. See [Added dirs](#added-dirs). |
| `--aws-profile NAME` | Give the session credentials for this AWS profile. Repeatable. `--aws-profile=NAME` works too. Flags replace `aws_profiles` from the config file. |
| `--ssh-host USER@HOST` | Allow SSH logins as this user on this host, through the host ssh-agent. Takes `USER@HOST` or `USER@HOST:PORT`. Repeatable. The `=` form works too. Flags replace `ssh_hosts` from the config file. See [ssh.md](ssh.md). |
| `--tfc-team ORG/TEAM` | Give the session a token for this TFC team. Repeatable. The `=` form works too. Flags replace `tfc_teams` from the config file. A bad value is an error with exit code 2. A duplicate counts once. See [tfc.md](tfc.md). |
| `--config PATH` | Read the config from this file instead of `~/.config/stillsuit/config.json`. `--config=PATH` works too. See [Config file](#config-file). |
| `--rebuild-image` | Build the image even if the tag exists, to get the newest gh, glab, Claude Code and mise. The build uses `--pull=newer` and the layer cache. The other layers come from the cache, unless a newer base image redoes them all. See [image.md](image.md#tag-and-rebuild). |
| `--rebuild-all` | Rebuild every layer of the image, also the Debian packages and the AWS CLI. A build with `--no-cache --pull=newer`. If given with `--rebuild-image`, `--rebuild-all` wins. |
| `--rebuild-mise` | Wipe and refill the mise volume of this project dir, whatever its stamp says. Other volumes are not touched. See [container.md](container.md#refill). |
| `-h`, `--help` | Print a short usage text with the commands and the stillsuit version, then exit 0. Release builds show the tag as version, other builds show `dev`. |

Rules:

- A reserved word as the first argument is a command, see [control.md](control.md#commands).
- Only the args after a bare `--` go to claude. They go unchanged and in order, and nothing after `--` is parsed. For example `stillsuit -- --resume ID` and `stillsuit -- -p "fix it"`. A bare `--` with nothing after it starts claude with no args. A second `--` goes to claude like any other arg.
- Any other argument before `--`, one that is not a stillsuit flag or the value of one, is refused with exit code 2, for example `stillsuit --version`, `stillsuit -p "fix it"`, `stillsuit help` or `stillsuit --rebuild-image help`. The message names the argument and says that only args after `--` go to claude. This stops a claude flag from being taken for a stillsuit one. A reserved word is refused too unless it is the very first argument, where it is a command. An empty first argument, `stillsuit ""`, is refused as `unknown argument ""`.
- If the host Claude `settings.json` sets `model`, stillsuit puts `--model <model>` in front of the claude args. A `--model X` or `--model=X` in the claude args wins, then stillsuit adds nothing. If `env.ANTHROPIC_MODEL` in that file is a non-empty string, stillsuit adds nothing either. See [container.md](container.md#model).
- stillsuit flags are found anywhere before a bare `--`.
- `--rebuild` is removed. Using it is a bad-arguments error, exit 2. The message names `--rebuild-image`, `--rebuild-all` and `--rebuild-mise`.
- The three rebuild flags take no value. `--rebuild-mise=x` is a bad-arguments error, like any other flag without a value.
- `--rebuild-mise` combines with either image flag. The image is built first, then the volume is wiped and refilled. A new image ID would force the refill anyway.
- `--rebuild-mise` in a project dir without a mise config and without host global tools prints one line on stderr that there is no mise config, and the start goes on. With global tools only, it wipes and refills the volume like with a project config.
- An empty `--config` value is an error too.
- An empty `--aws-profile` value, or one that starts with `-`, is an error. A duplicate counts once.
- An empty `--ssh-host` value, one that starts with `-`, or one that breaks the [SSH host rules](#ssh-hosts), is an error. A duplicate counts once.
- An empty `--add-dir` value, or one that starts with `-`, is an error. Write `./-dir` for a dir whose name starts with `-`. An empty path before a mode, for example `:ro`, is an error too.
- `--add-dir` takes one value, unlike claude's own `--add-dir`. In `--add-dir a b`, `b` is refused like any other stray argument. The message then also says that `--add-dir` takes one value and to repeat the flag.
- `--add-dir` after a bare `--` goes to claude unchanged. stillsuit mounts nothing for it.
- stillsuit has no `--version`. `stillsuit --version` is refused like any other stray argument. For the claude version, run `stillsuit -- --version`.

## Added dirs

`--add-dir PATH` makes another host dir available in the container, typically a sibling or parent git repo. claude still starts in the project dir.

Mode:

- `PATH:ro` mounts the dir read-only, `PATH:rw` read-write. A plain `PATH` is read-only.
- The mode is the text after the last `:` of the value. Only lowercase `ro` and `rw` count. Any other text after a `:` is a bad mode, an error with exit code 2. The message names the two modes. An empty mode, as in `/a:`, is a bad mode too.
- The rest of the value is the path. The rules below apply to it. A `:` left in the path, as in `/a:b:ro`, is refused with exit code 1, see [Refused dirs](#refused-dirs).
- The project dir is always read-write.

Path handling:

- A bare `~` and a leading `~/` are expanded to the home dir. A path that starts with `~` followed by anything else, for example `~user/x`, is an error with exit code 2.
- A relative path is relative to the current dir.
- Symlinks are resolved. The resolved path is used from then on.
- On a case-insensitive filesystem, the path is used as spelled on disk, not as typed. This holds for the project dir too. A part of the path whose on-disk name cannot be found stays as typed.
- The path must exist and be a dir. Otherwise stillsuit exits with code 2, and the message names the path as given.
- Each added dir goes through the same checks as the project dir, see [Refused dirs](#refused-dirs).

Overlaps, compared on resolved paths. Each dir keeps its own mode. The nearest mount wins: a path has the mode of the nearest dir that contains it or equals it. The project dir counts as a `rw` dir.

| Case | Own mount | `--add-dir` for claude |
| --- | --- | --- |
| equal to the project dir, in any mode | no. stillsuit prints a notice, see below | no |
| given twice with the same mode | once | once |
| given twice with different modes | error, exit 2. The message names both values | |
| inside the project dir or inside another added dir, same mode as the nearest of them | no, visible through the outer mount | yes |
| inside the project dir or inside another added dir, other mode than the nearest of them | yes, on top of the outer mount | yes |
| contains the project dir | yes. When this dir is `rw`, the project dir gets no mount of its own, it is visible through this one. When it is `ro`, the project dir gets its own `rw` mount on top. See [container.md](container.md#mounts) | yes |
| none of the above | yes | yes |

Only a dir given twice with different modes is an error.

An added dir equal to the project dir is no error, whatever its mode. The project dir stays read-write. stillsuit prints a notice on stderr, and the start goes on:

```
stillsuit: ~/src/app is the project dir, always read-write
```

What claude gets:

- Each added dir is mounted at its resolved path, so `../other` resolves the same inside the container as on the host. A `ro` dir is read-only in the container. A write there fails with a read-only file system error. A `ro` dir with a mount below it fails the start: a host mount on Linux, a share of the podman machine on macOS, see [container.md](container.md#host-mounts-below-a-ro-dir).
- claude is not told the mode.
- stillsuit passes each dir to claude as one argument `--add-dir=<resolved path>`, in the order given, as the table above says. claude's own `--add-dir` takes several values, so the `=` form keeps a following argument from being read as another dir. These come after the `--model` flag that stillsuit may add and before the developer's claude args.
- Only the project dir is trusted in `~/.claude.json`. Transcripts and history stay keyed on the project dir alone. See [container.md](container.md#claudejson).
- The git identity is read from the project dir and applies in added dirs too, see [container.md](container.md#git).

`stillsuit add dir` and `remove dir` change the dirs of a running session, `stillsuit list dir` shows them. See [control.md](control.md#directories).

## init

`stillsuit init` creates `~/.config/stillsuit/config.json` by asking questions. It takes no arguments except `-h`, and no `--config`.

- If anything is at that path, also a symlink, it stops before the first question: the file already exists, edit it by hand. Exit 1.
- It needs a terminal. Without one it exits with code 2.

It prints first that a rule for the current repo applies to the repo of whatever dir stillsuit is started in. Then it asks, one by one:

| Question | Answers, the default first | Result |
| --- | --- | --- |
| GitHub access to the current repo (`origin`) | `read`, `write`, `none` | an `@origin` rule in `github`. `none` leaves the `github` key out. |
| Self-hosted GitLab host | empty for none | `gitlab.host`, checked by the rules of [The `gitlab` section](#the-gitlab-section). Empty leaves the `gitlab` key out. A bad value ends init with exit code 2. |
| GitLab access to the current repo, only with a host | `read`, `write`, `none` | an `@origin` rule in `gitlab.rules`. `none` keeps the section without rules, so `add gitlab` works in a session. |
| Network access | listed hosts only, everything, also your local network | the `egress` list, see below |

With listed hosts only, `egress` holds `api.anthropic.com:443`, `github.com:443`, `api.github.com:443`, `release-assets.githubusercontent.com:443` and, with a GitLab host, that host name with port 443, without the context root. With everything it is `["*"]`.

Then init prints the path and the whole file and asks `Write this file? [Y/n]`. Empty, `y` or `yes` writes it, in any case. Anything else aborts.

- The file has mode 0600. A missing config dir is created with mode 0700.
- An existing file is never replaced, also one that appears while the questions are open. A failed write leaves no partial file at the path.
- Esc, the end of input or a `no` aborts with exit code 1 and writes nothing. Ctrl-C exits with 130. At the two line questions an empty line is an answer, see the defaults above.

At the end it prints the next steps: `glab auth login --hostname <host>` with a GitLab host, `stillsuit` to start a session, how to allow a blocked host with listed hosts, and that the README covers AWS, TFC, SSH and MCP.

Left out on purpose: rules for other remotes or repos, package registries, AWS, TFC, SSH and MCP questions, language detection and editing an existing file.

## Config file

`~/.config/stillsuit/config.json`, in JSON. A missing file means defaults, except that the `egress` list is required, so the start fails. The error says to run `stillsuit init`, see [init](#init).

`--config PATH` replaces this path. A leading `~/` is expanded to the home dir and a relative path is relative to the current dir. The file is read the same way and must be valid. Unlike the default path, an explicit path that does not exist or cannot be read is an error with exit code 1, and the message names the file. The flag changes nothing else. The Claude token, the session logs and all other state stay under `~/.config/stillsuit` and the state dir.

| Key | Default | Meaning |
| --- | --- | --- |
| `aws_profiles` | none | List of AWS profile names used when no `--aws-profile` flag is given. Flags replace the list. |
| `ssh_hosts` | none | List of `user@host` or `user@host:port` entries used when no `--ssh-host` flag is given. Flags replace the list. See [SSH hosts](#ssh-hosts) and [ssh.md](ssh.md). |
| `tfc_teams` | none | List of `ORG/TEAM` values used when no `--tfc-team` flag is given. Flags replace the list. See [tfc.md](tfc.md#cli). |
| `proxy_ca_file` | none | Path to a PEM file with extra CA certificates, for an upstream proxy that inspects TLS or a GitLab host with a private CA. A leading `~/` is expanded to the home dir. The GitHub proxy, the GitLab calls on the host, the image and the image build all trust it, see [image.md](image.md). |
| `github` | none | Ordered list of GitHub access rules. Without it, only public repos can be cloned and fetched, without the token. See below. |
| `gitlab` | none | One self-hosted GitLab host and its ordered access rules. Without it, GitLab support is off. See [The `gitlab` section](#the-gitlab-section). |
| `mcp_servers` | none | List of remote MCP servers with an OAuth login, each with `name` and `url`. There is no flag. See [mcp.md](mcp.md#config). |
| `egress` | none, the list is required | List of `host` or `host:port` entries the session reaches. `["*"]` opens everything. There is no flag. See [egress.md](egress.md#the-list). |

The file is read strictly. These are errors, and the message names the file:

- unknown keys
- a key that appears twice in one object, compared without case
- an empty or duplicated profile name. A duplicate `--aws-profile` flag is not an error, it counts once.
- a relative `proxy_ca_file` after `~/` expansion
- a `github` rule with unknown keys, a missing `match` or `permissions`, or an unknown permission name
- a `github` or `gitlab` match that starts with `@` and is not exactly `@origin` or `@remotes`, for example `@Origin`, `@upstream` or `@origin/*`: `github rule 2: unknown placeholder "@upstream"`
- a `github` match that is not `owner/repo`, that has an empty part, that has a character other than letters, digits, `-`, `_`, `.` and `*`, or that has a `.` in the owner part. GitHub owner names have no dots.
- a `gitlab` value that is not an object, unknown keys in it, a missing `host`, or a rule that breaks the [GitLab rules](#the-gitlab-section)
- a `tfc_teams` value that is not a list of strings, an entry that breaks the [team name rule](tfc.md#cli), or a duplicate entry. A duplicate `--tfc-team` flag is not an error, it counts once.
- an `ssh_hosts` value that is not a list of strings, an entry that breaks the [SSH host rules](#ssh-hosts), or a duplicate entry. A duplicate `--ssh-host` flag is not an error, it counts once. This is the same as for AWS profiles.
- an `mcp_servers` value that is not a list of objects, an entry with unknown keys or a missing `name` or `url`, a `name` or `url` that breaks the [MCP config rules](mcp.md#config), or two entries with the same `name`
- an `egress` value that is not a list of strings, an entry that breaks the [entry rules](egress.md#the-list), `*` next to another entry, or a duplicate entry

### The `github` section

```json
{
  "github": [
    { "match": "@origin", "permissions": "write" },
    { "match": "@remotes", "permissions": "read" },
    { "match": "myorg/secret-repo", "permissions": "read" },
    { "match": "myorg/*", "permissions": "write" }
  ]
}
```

- Each rule has `match` (`owner/repo`, `*` as wildcard) and `permissions` (`read` or `write`).
- `match` can also be a placeholder for the repos of the current dir: `@origin` or `@remotes`, see [current-repo.md](current-repo.md#placeholders). A placeholder is the whole `match` and lowercase. Any other `match` that starts with `@` is an error.
- The first matching rule wins, for the current repo like for any other repo. A repo that matches no rule is denied, reads included. Only clone and fetch of public repos work without a rule, see [github-proxy.md](github-proxy.md#clone-and-fetch-without-a-rule).
- A missing section or an empty list is valid. It means no rules, for the current repo too. Nothing is added to a written list. The message says `no github section` for a missing section and `no github rule matches` for an empty list.
- `@remotes read` gives read access to the repos of the current dir.
- There is no old-format fallback.

The meaning of the rules and permissions is in [github-proxy.md](github-proxy.md#access-rules). Rules and permission sets are separate on purpose, so custom sets and finer rules can come later without a change of shape.

### The `gitlab` section

```json
{
  "gitlab": {
    "host": "gitlab.example.com",
    "rules": [
      { "match": "team/secret", "permissions": "read" },
      { "match": "team/**", "permissions": "write" }
    ]
  }
}
```

- `host` is a host name with an optional context root after it, for example `gitlab.example.com` or `gitlab.example.com/git`. The form mirrors the `api_host` setting of `glab`. Use a context root when GitLab is served under a path, so its API is at `https://gitlab.example.com/git/api/v4`.
- The host name is a DNS name with the same rules as an SSH host name. No scheme, no port, no IP address. GitLab is reached over HTTPS on port 443.
- The context root is everything after the first `/`. It has one or more segments split by `/`. A segment is not empty, uses only letters, digits, `.`, `_` and `-`, and is not `.` or `..`. One trailing `/` is stripped first, then these rules apply. `host/` loads as `host`. `host/git//` is an error. Anything else is a config error, for example `?`, `#`, `%` or `//`.
- The host name is compared without case and lowercased when the config is loaded. The context root keeps its case.
- The host name must not be `github.com`, `api.github.com`, `uploads.github.com` or a subdomain of `github.com`.
- `rules` is a list. Each rule has `match` and `permissions` (`read` or `write`) and no other key. A missing `rules` counts as an empty list.
- `match` can be a placeholder, `@origin` or `@remotes`, with the rules of [The `github` section](#the-github-section). It covers only projects on the configured host.
- Any other `match` is `**` alone or has at least two segments split by `/`. A segment is not empty and uses letters, digits, `-`, `_`, `.` and `*`. A `**` segment is allowed, but `**` must be a whole segment. `***` is an error.
- An empty or missing `rules` list is valid. It means no rules, so no project gets access, the current repo included.

The meaning of the rules is in [gitlab.md](gitlab.md#rules).

### SSH hosts

```json
{
  "ssh_hosts": ["deploy@build.example.com", "git@git.example.com:2222"]
}
```

The same rules apply to `ssh_hosts` entries and `--ssh-host` values:

- The form is `user@host` or `user@host:port`, with exactly one `@`.
- The user is not empty, uses letters, digits, `.`, `_` and `-`, and does not start with `-`.
- The host is a DNS name or an IPv4 address. A DNS name has labels of letters, digits and `-`, split by `.`. A label is not empty and does not start or end with `-`. No trailing dot.
- A host whose labels are all digits is an IPv4 address, never a DNS name. It must have four parts from 0 to 255, with no leading zero. So `256.1.1.1`, `01.2.3.4` and `1.2.3` are refused.
- No wildcards, no IPv6 literals and no brackets.
- The port, if given, is digits from 1 to 65535 with no leading zero.
- Two entries are duplicates when the user is equal, the host is equal without case and the port is equal. A missing port counts as 22.

An empty list, or no key, means no SSH access. The meaning of an entry is in [ssh.md](ssh.md#allowlist).

`proxy_ca_file` must exist and hold at least one PEM certificate. This is checked before the slow steps.

## Environment

- `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` (and the lowercase names) are respected, see [container.md](container.md) and [github-proxy.md](github-proxy.md).
- `SSH_AUTH_SOCK` names the host ssh-agent. The session reads it once at start. The preflight checks it only when SSH hosts are set. A later `add ssh` uses the value from the start, see [ssh.md](ssh.md#host-agent).
- No other variable changes stillsuit.

## Exit codes

These are the codes of a session start. Commands have their own, see [control.md](control.md#exit-codes).

| Code | Case |
| --- | --- |
| claude's code | claude ran and exited |
| 0 | `--help` |
| 1 | startup failed (preflight, a changed pinned remote, token, GitLab token mint, TFC login or team token mint, image, mise volume lock or volume, proxy, MCP proxy, SSH agent filter, egress filter, container), `--rebuild-mise` while a container uses the mise volume, running as root, config or home dir error, a host Claude `settings.json` that is not valid JSON, a dir on NFS that needs `go+x`, a generated mise file that cannot be written in the session dir, a host global mise lockfile that exists but cannot be read, a symlink loop or an unresolvable target of the host global mise file or its lockfile. Each of the last three messages names the file or path. Also `:` or `,` in the project path, an added dir path or the home path, see [Refused dirs](#refused-dirs), a `ro` added dir with a host mount or a machine share below it, and machine shares that cannot be read for that check, see [container.md](container.md#host-mounts-below-a-ro-dir). |
| 2 | bad arguments, `--rebuild`, a bad `--add-dir` mode, the same dir given with different modes, a refused project dir or added dir (list below), the host mise dir and the symlink target dirs of the global mise files included, or an added dir that does not exist or is not a dir |
| 128 + signal | SIGTERM or SIGHUP, before or after the container started |
| 130 | Ctrl-C while the start is still running |
| 122 | the SSH relay in the container did not start, see [image.md](image.md#the-ssh-relay). stillsuit prints a message that says so. Only when the session has SSH hosts at start. With an empty allowlist a relay failure is a warning, see [control.md](control.md#setup-at-start). A claude exit with 122 would get the same message. This is accepted, claude is not known to use the code. |
| 123 | `mise install` in the container failed, see [container.md](container.md#mise-install). stillsuit prints a message that says so. Only when the host sees a mise config in the project dir at start, by the same file list as the start script, or the session has host global tools. Without either, 123 passes through with no message. A claude exit with 123 would get the same message. This is accepted, claude is not known to use the code. Also when the mise install step before the session failed, with its own message, the mise exit code and a hint line about `mise.lock`. The hint names `mise lock`, `mise lock -g` or both, as fits, see [container.md](container.md#host-global-tools) and [container.md](container.md#refill). A missing or incomplete `mise.lock` is a common cause, see [container.md](container.md#install-step). A mise exit above 128 in the install step ends the start with that code. |
| 125, 126, 127 | podman itself failed, also in the mise install step. stillsuit returns the code with an error message |

On every error after the session log is open, stillsuit prints its path.

## Refused dirs

These rules apply to the project dir and to every added dir. stillsuit exits with code 2 when the dir (with symlinks resolved) is:

- `/`, the home dir, or a parent of the home dir
- `~/.config` itself
- equal to, a parent of or inside one of: `~/.config/stillsuit`, the stillsuit state dir, `~/.ssh`, `~/.aws`, `~/.terraform.d`, `~/.config/gh`, `~/.config/glab-cli`, `~/.claude`, `~/.gnupg`, `~/.kube`, `~/.docker`, `~/Library`
- equal to, a parent of or inside a podman storage dir: `graphroot` and the volume path from `podman info`
- equal to, a parent of or inside the host mise dir, or the dir of the final target of the host global mise file or its lockfile when that is a symlink, see [Host global mise dirs](#host-global-mise-dirs)
- equal to, a parent of or inside a system dir: `/etc`, `/usr`, `/bin`, `/sbin`, `/lib`, `/lib32`, `/lib64`, `/libx32`, `/proc`, `/sys`, `/dev`, `/run`, `/var/run`, `/tmp`, and on macOS also `/private` and `/System`

A refused dir typed in another letter case or Unicode form is refused too, if the filesystem takes it as the same dir.

System dirs hold host sockets, such as ssh-agent, gpg-agent and the podman API socket. The podman socket would let the agent start a container with the whole disk. Other system dirs hide parts of the image and break the container. "A parent of" matters: `/var` contains `/var/run`. Each system dir is checked as written and with symlinks resolved, because on macOS `/tmp`, `/var` and `/etc` point into `/private`, and on Linux `/var/run` usually points to `/run`. A system dir that does not exist is skipped. Other dirs such as `/opt`, `/srv`, `/mnt` and `/home` are allowed.

The podman storage dirs hold the mise volumes of all projects, together with the images, see [container.md](container.md#mise-tool-cache). The volumes live in the volume path. It is `graphroot/volumes` by default, but `volume_path` in containers.conf can put it elsewhere, so both dirs are checked. A session with one of these dirs mounted could write any project's volume directly, past the overlay, and plant binaries there. A dir inside it gives the same access to part of it, for example a volume's `_data` dir gives rw on that volume.

- The project dir or added dir and the storage dirs are compared with symlinks resolved, as for the other refused dirs.
- The check needs podman, so it runs in the preflight. On Linux one `podman info` call reads both dirs and also checks that podman is usable. A hit exits 2 with the usual refused-dir message. An empty or relative path fails like unusable podman, exit 1. `add dir` in a running session runs it too, as it runs every refused-dir check.
- On macOS the volumes and the storage dirs live in the podman machine. Both are paths inside the machine and match no host dir, so the check never runs there. No host dir exposes the volumes.

For an added dir, the message names the path as given and the resolved path, and says it came from `--add-dir`. The message for a missing path or a path that is not a dir also names the path as given.

stillsuit exits with code 1 when the project path, an added dir path or the home path contains `:` or `,`. These cannot be written safely in a mount argument. On macOS the project and the added dirs should be under the home dir, because podman machine shares only the home dir.

stillsuit exits with code 1 when a nested mount on NFS passes a dir without `go+x`. The message names the dirs and prints the `chmod go+x` command to fix them. See [container.md](container.md#nfs).

stillsuit refuses to run as root (uid 0) and exits with code 1. The container user mapping needs a normal user.

### Host global mise dirs

The host global mise config feeds the global tools of every project, see [container.md](container.md#host-global-tools). A session with one of these dirs mounted could change the global tools of every project, and the host config with them. A symlink into a dotfiles repo is the common case.

- The host mise dir is refused, also when it does not exist, as for the other refused dirs. The lookup rules are in [container.md](container.md#host-global-tools), for example `~/.config/mise`, `MISE_CONFIG_DIR` or the dir of `MISE_GLOBAL_CONFIG_FILE`.
- When the host file is a symlink, the dir of its final target is refused. The same holds for the host lockfile. A link in the middle of a chain is not refused.
- A broken symlink adds no refused dir.
- The dirs are compared with symlinks resolved.
- The host files are found at step 2 of the start, see [session.md](session.md#start). `add dir` in a running session finds them again for its check.
- A symlink loop, or a target that cannot be resolved for another reason, exits 1. The message names the path.

## Preflight

Before any side effect or slow step, stillsuit checks the host. It prints one line per problem and exits 1. The pin check runs first. A pin error ends the start alone, before the other checks:

- podman is missing or not usable (for example the podman machine is stopped). On Linux the same `podman info` call reads the podman storage dirs, and the preflight checks the project dir and the added dirs against them. A hit exits 2, see [Refused dirs](#refused-dirs)
- a `ro` added dir has a mount below it: a host mount on Linux, a share of the podman machine on macOS. On macOS the shares are read only when there is a `ro` added dir, and a failed read is a problem too. See [container.md](container.md#host-mounts-below-a-ro-dir)
- `gh` is missing or not logged in to github.com
- with a `gitlab` section: `glab` is missing, has no token for the host, cannot read it from the keyring or takes longer than 10 seconds. This is the only `glab` call at start. Later `glab` runs only after a 401: at most once at exit and at most once per GitLab change during the session, see [gitlab.md](gitlab.md#host-token)
- `aws` is missing while AWS profiles are set
- `claude` is missing while no Claude token file exists
- `proxy_ca_file` does not exist
- a remote of the current repo on GitHub or the configured GitLab host changed since its dir was pinned, or `pins.json` cannot be read or parsed, see [current-repo.md](current-repo.md#pins)
- SSH hosts are set and `SSH_AUTH_SOCK` is unset or empty, or the agent does not answer, see [ssh.md](ssh.md#host-agent)
- SSH hosts are set and `ssh` is missing, `ssh -G` fails for an entry, or a known_hosts path is not allowed or cannot be read, see [ssh.md](ssh.md#known-hosts-files)
- an SSH host has no usable key and no usable CA key in its known_hosts files, one line per entry, see [ssh.md](ssh.md#known-hosts-files)
- podman is not rootless, or older than 4.9, see [egress.md](egress.md#not-supported)
- the `egress` list is missing or empty, see [egress.md](egress.md#start)

The known_hosts check is an exception to "no slow step". It runs `ssh -G` for each SSH host, which may run `Match exec` commands from the ssh config. The calls run in parallel, each with a timeout of 10 seconds.

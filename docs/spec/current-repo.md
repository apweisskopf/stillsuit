# Current repo

When the current dir is a git repo with a remote on GitHub or on the configured GitLab host, the session gets access to that repo without a config rule. This is the default grant. The level is a global setting per forge: `no`, `read` or `write`. With no setting, the level is `read`. So an empty config gives read access to the repo you start in.

Explicit rules win. The default grant applies only to a repo that no rule matches.

On GitHub a default grant also opens the few reads that are not tied to a repo, such as `GET /user`, like any rule does. Searches and GraphQL queries on the current repo work as with a rule. Other repos stay denied, see [github-proxy.md](github-proxy.md#how-a-request-is-tied-to-a-repo).

The project dir is mounted, so the agent can edit `.git/config` and point a remote at another repo. A pins file on the host guards against this, see [Pins](#pins).

Only the current dir counts. Dirs given with `--add-dir` get no default grant. They can hold many repos.

## Levels

The `current_repo` key of the config file sets the levels, see [cli.md](cli.md#the-current_repo-section).

```json
"current_repo": {
  "github": { "origin": "write", "other_remotes": "read" },
  "gitlab": { "origin": "read", "other_remotes": "no" }
}
```

- There are two levels per forge. `origin` is for the remote named `origin`. `other_remotes` is for every other remote, for example `upstream`.
- The use case: write to your own fork, but never touch upstream.
- Each level is `no`, `read` or `write`, lowercase. `read` and `write` are the permission sets of the forge, see [github-proxy.md](github-proxy.md#access-rules) and [gitlab.md](gitlab.md#rules). `no` grants nothing.
- A missing key, a missing forge object or a missing `current_repo` means `read`.
- The GitLab levels need a `gitlab` section. Without it, GitLab support is off and the GitLab levels grant nothing. Both at `no` only turn off the hint, see [Output](#output).
- The levels are fixed at start, like the rest of the config. A remote changed during the session changes nothing until the next start.

## The repo

stillsuit asks the host `git` about the current dir at start, before the slow steps.

- The current dir counts only when it is the top level of a git work tree. A subdir of a repo gets no default grant. The container sees only the current dir, so git in the container cannot use a repo above it anyway. Walking up could also find an unrelated repo, for example one in a parent of the project.
- A linked worktree counts. Its top level is the worktree dir, and its remotes come from the shared repo config.
- A dir that is not in a git repo gets no default grant. Nothing is printed.
- `git` missing on the host: no default grant. One stderr line says so. The start goes on.
- Any other git error, for example a repo that git refuses because of its owner: no default grant. One stderr line holds the git error. The start goes on.

How git runs:

- git runs with the current dir as its working dir.
- These env vars are removed for the call, because they point git at another repo or inject config:
  - every var that `git rev-parse --local-env-vars` prints, for example `GIT_DIR`, `GIT_WORK_TREE`, `GIT_COMMON_DIR`, `GIT_INDEX_FILE`, `GIT_OBJECT_DIRECTORY`, `GIT_CONFIG_PARAMETERS` and `GIT_CONFIG_COUNT`
  - `GIT_CEILING_DIRECTORIES` and `GIT_DISCOVERY_ACROSS_FILESYSTEM`
- git runs with `LC_ALL=C`, so stillsuit can tell a dir that is not a repo from a git error.
- All other env vars stay as they are, `LC_ALL` aside. Among them are `HOME`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM` and `GIT_CONFIG_NOSYSTEM`. So tests can keep the developer's own git config out through them.
- git only reads config. It never runs a command that can start a hook, a filter or `core.fsmonitor`. These are the only git calls:
  - `git rev-parse --local-env-vars`, for the list above
  - `git rev-parse --show-toplevel`, to find the top level
  - `git config -z --get-regexp` on the `remote.` keys, to list the remote names. `-z` reads names with spaces, quotes and other odd bytes right.
  - `git remote get-url --all <name>` and `git remote get-url --push --all <name>`, for the URLs of each remote
  - the same two `get-url` calls again, like git in the container, for the SSH check, see [SSH remotes](#ssh-remotes).
- The `remote.` keys come from every config level, but `git remote get-url` knows only remotes in the repo config. A name that `get-url` reports as no such remote is skipped, for example from `remote.origin.prune` in the global config. It is not an error.

## Remotes

Every remote of the repo counts. For each remote, stillsuit takes its fetch URLs and its push URLs, as git resolves them. `insteadOf` and `pushInsteadOf` rewrites from every git config level apply.

A URL points at GitHub when it has one of these forms:

- `https://github.com/<owner>/<repo>`
- `ssh://[<user>@]github.com[:<port>]/<owner>/<repo>`
- `[<user>@]github.com:<owner>/<repo>`, the scp-like form

A URL points at the configured GitLab host when it has one of these forms. `<host>` is the host name and `<root>` the context root, see [gitlab.md](gitlab.md#context-root):

- `https://<host>/<root>/<path>`, or `https://<host>/<path>` without a context root
- `ssh://[<user>@]<host>[:<port>]/<path>`
- `[<user>@]<host>:<path>`

Rules for both:

- The host name is compared without case. HTTPS takes no port or port 443.
- A user part and an ssh port are ignored. A password in an HTTPS URL is ignored and never stored or printed.
- One `.git` suffix and one trailing `/` are stripped from the path.
- A GitHub path must be exactly `<owner>/<repo>` and follow the name rules of [github-proxy.md](github-proxy.md#path-rules).
- A GitLab path has at least two segments. A segment uses letters, digits, `.`, `_` and `-`, and is not `.` or `..`. SSH paths have no context root, as on GitLab itself.
- The context root of an HTTPS GitLab URL must match the config with case, as in [gitlab.md](gitlab.md#context-root).
- A URL with a query, a fragment or `%` does not count.
- Every other URL does not count: other hosts, `http://`, `git://`, local paths and file URLs. Such a remote is ignored. It never makes the start fail.

The repo is compared without case: `<owner>/<repo>` on GitHub, the project path on GitLab without the context root.

Known limits. These URLs get no default grant, because their host is not `github.com` or the configured GitLab host:

- `ssh://git@ssh.github.com:443/<owner>/<repo>`, ssh over the HTTPS port
- `https://www.github.com/<owner>/<repo>`
- a GitLab SSH URL whose host name differs from the host name in `gitlab.host`

Which level a repo gets:

- A repo behind `origin` gets the `origin` level.
- A repo behind any other remote gets the `other_remotes` level.
- A repo behind `origin` and another remote gets the `origin` level.
- Remote names are compared exactly, with case. `Origin` is not `origin`.
- Messages and log lines name one remote per repo: `origin` when the repo is behind it, else the first of its remotes in byte order of the name.

## SSH remotes

git in the container can use only some SSH remote URLs. The rest fail, for example a clone with another SSH user. At start, stillsuit warns about each remote URL that uses SSH and that git in the session cannot use. The start goes on.

The check uses the remote URLs as git in the container sees them, not as the host git resolves them. The host git runs the two `get-url` calls a second time for this:

- without the global and the system config, through `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_NOSYSTEM=1`. The container has neither, see [container.md](container.md#git). So `insteadOf` rules of the repo config apply, rules of the host global and system config do not.
- with the `insteadOf` rewrites of the container through `GIT_CONFIG_*`: `git@github.com:` and `ssh://git@github.com/` always, and `git@<host>:` and `ssh://git@<host>/` with a `gitlab` section, see [gitlab.md](gitlab.md#in-the-container). stillsuit builds them with the same code as the container env.
- with `safe.directory=*`. The host global config can trust a repo of another owner, and without that config git would refuse the repo. The first calls already accepted it.

So git itself picks the rewrite, as in the container. git applies the longest matching `insteadOf` prefix once and does not chain rules. A repo rule that turns `gh:` into `git@github.com:` leaves `gh:me/app` as an SSH URL in the container, and it warns. A host rule that turns `gh:` into an HTTPS URL does not help in the container either.

An SSH URL is a URL with the scheme `ssh`, `git+ssh` or `ssh+git`, or the scp-like form `[<user>@]<host>:<path>`. An SSH URL left after the rewrites works, and gets no warning, only when its user, host and port are in the SSH allowlist at start, see [ssh.md](ssh.md#allowlist). The host is compared without case, the user exactly. A URL or entry with no port and the scp-like form mean port 22. The port must match, because the container `known_hosts` holds only the name form of the entry, see [ssh.md](ssh.md#host-keys). A URL with no user does not match.

git compares the rewrite prefixes with case. So `git@GitHub.com:` and `ssh://git@github.com:22/` warn. Other cases that warn are an SSH user other than `git`, a URL with no user and an SSH host that differs from the GitLab host.

Other rules:

- One warning line per URL, on stderr and in the log, after the default lines and the GitLab hint: ``stillsuit: warning: remote origin uses the SSH URL git.example.com:g/p.git, which git in the session cannot use. Switch the remote to HTTPS with `git remote set-url`.``
- The remote name and URL are escaped, and the URL has no user or password, see [Output](#output).
- Without a `gitlab` section, an SSH URL on a host that gets the GitLab hint gets no warning. The hint covers that host. An SSH URL that gets no hint warns, for example a `git+ssh` URL or a URL with `%`.
- The levels play no part. The check also runs when all levels are `no`.
- The default grants and the pins still use the URLs as the host git resolves them, see [Remotes](#remotes).
- When a second `get-url` call fails, the check is skipped with one warning line that holds the git error: `stillsuit: warning: current repo: <git error>, SSH remote check skipped`. The default grants and the pins do not change, and the start goes on.

## Placeholders

A rule can name the repos of the current dir with a placeholder as its whole `match`, in the `github` list and in the `gitlab` rules. The parse rules are in [cli.md](cli.md#the-github-section).

```json
"github": [
  { "match": "@origin", "permissions": "write" },
  { "match": "@remotes", "permissions": "read" }
]
```

- `@origin` stands for the repos behind the remote named exactly `origin`, with case.
- `@remotes` stands for the repos behind every remote, `origin` included.
- Each takes the repo of every fetch and push URL of its remotes, read at start as in [Remotes](#remotes). Every other URL is ignored.
- A placeholder in a `github` rule covers only GitHub repos. In a `gitlab` rule it covers only projects on the configured GitLab host.
- A repo behind several remotes is in `@remotes` once. It is in `@origin` when one of its remotes is `origin`.
- A placeholder rule matches a repo in its set, compared without case: `<owner>/<repo>` on GitHub, the project path without the context root on GitLab.
- Only the current dir counts. Repos in `--add-dir` dirs and in dirs added during the session are never in a set.
- The sets are fixed at start. A placeholder rule added during the session uses them. The session never reads `.git/config` again.
- A placeholder rule is an ordinary rule. The first matching rule decides. A wildcard rule in front of it wins for the current repo: with `*/* read` then `@origin write`, the origin repo gets `read`.
- `@remotes write` gives write to every repo behind a remote, upstream included. For a fork, write `@origin write` then `@remotes read`.

A placeholder is unresolved when its set is empty for its forge:

- the current dir is not the top level of a git work tree, or not in a git repo
- `git` is missing on the host, or git fails
- the repo has no `origin` remote, for `@origin`
- no URL of the remotes points at that forge

An unresolved placeholder rule matches nothing. It never acts as a wildcard. It keeps its rule number, so the numbers of later rules do not shift. In the `gitlab` rules it gets no `matches no project` warning.

The session log gets one line per placeholder and forge with its set, on every start. Several repos are joined with `, ` in byte order of the lowercase path. The GitLab lines need a `gitlab` section. The lines never go to stderr.

```
current repo: github @origin = me/app
current repo: github @remotes = me/app, up/app
current repo: gitlab @origin = none
current repo: gitlab @remotes = none
```

## Order versus rules

The default grant is the last step of the access decision. It applies only when no rule matches.

- Placeholder rules are rules too. A repo that a placeholder rule matches gets no default.
- GitHub: the proxy checks the session rules first. These are the config rules plus the rules added to a running session. The first matching rule decides, even when it grants less than the default. Only a repo that no rule matches gets the default level, see [github-proxy.md](github-proxy.md#access-rules).
- GitLab: a project that a rule matches gets the level of the rule. A project that no rule matches gets the default level, see [gitlab.md](gitlab.md#mint).
- A default of `no` takes nothing away from a rule.
- In a running session, an added GitHub or GitLab rule can lower a default grant, for example to `read` for a repo whose default is `write`. A default grant cannot be removed in a running session. To get rid of it, set the level to `no` in the config and start again.

## Pins

The pins file records the remotes of each dir at its first start. Later starts compare. If a remote on GitHub or the configured GitLab host changed, the start fails. The levels play no part.

### File

- Path: `~/.config/stillsuit/pins.json`, mode 0600, in a dir with mode 0700. `--config` does not change it.
- The agent cannot reach it. `~/.config/stillsuit` is a refused dir, see [cli.md](cli.md#refused-dirs).
- stillsuit never writes to the config file. The levels come from the config, never from the pins file.
- Format:

```json
{
  "dirs": {
    "/work/app": {
      "pinned_at": "2026-11-07T09:30:00Z",
      "remotes": {
        "origin": ["https://github.com/me/app.git"],
        "upstream": ["https://github.com/up/app.git", "github.com:up/app.git"]
      }
    }
  }
}
```

- The key is the current dir with symlinks resolved, the same path as the project dir.
- `remotes` holds every remote of the repo with all its fetch and push URLs, on any host. The remote name is stored as git has it.
- The user part and password are removed from every URL before it is stored or printed. This holds for all forms: `https://me:secret@github.com/me/app.git` becomes `https://github.com/me/app.git`, `git@github.com:up/app.git` becomes `github.com:up/app.git`.
- `pinned_at` is the UTC time of the write. It is for the reader only.
- JSON cannot hold bytes that are not valid UTF-8. When the dir path, a remote name or a remote URL is not valid UTF-8, the start fails with exit code 1 before the pins file is read. The message names the bad value, escaped. It says to rename the dir or remote or to fix the URL, or to start from another dir. Nothing is written. This holds for every start, whatever the levels.

### First start

The first start in a dir is a start with no entry for that dir.

- stillsuit adds an entry for the dir with its current remotes.
- It also adds an entry when the dir is not a git repo, is not the top level of a work tree or has no remotes. Not the top level means a subdir of a repo, a bare repo or a dir inside `.git`. `remotes` is then empty. So a remote that the agent adds later is caught at the next start. The cost is one hand delete after the developer runs `git init` and a first `git remote add`.
- It also adds an entry when all levels are `no`.
- When git is missing or fails, no entry is written.
- stillsuit prints the pinned remotes, see [Output](#output).

A first start trusts the remotes as they are. This also holds when earlier sessions ran in that dir without a pin, and the agent could edit the remotes there. Cases:

- host git was missing or failed at the earlier starts
- the dir was moved or renamed, so its key changed
- the developer deleted the whole pins file
- the agent created or cloned a repo in a mounted dir, also an `--add-dir` dir, and the developer later starts in it

### Later starts

At every later start, stillsuit checks each remote URL on GitHub or, with a `gitlab` section, on the configured GitLab host. The levels play no part.

- The pinned URLs and the current URLs are both parsed with the current config, as in [Remotes](#remotes).
- The URL passes when the entry holds the same remote name, compared exactly, with a URL for the same repo. Same repo means the same forge and the same repo path, compared without case, whatever the URL form. For GitLab the context root is not part of the repo path. So a switch from HTTPS to ssh passes.
- A pinned URL that does not parse as a forge URL never matches.
- A remote missing from the entry fails the check.
- A remote with a URL for another repo fails the check.
- Explicit rules do not matter here. A URL fails even when a rule matches its repo. The rules of a running session can change, so the start cannot know which repos they will cover.
- Remotes on other hosts and removed remotes never fail. Without a `gitlab` section, every GitLab host counts as another host. The entry still holds those URLs.
- The check never changes the entry. There are no prompts and no merging.

A failed check ends the start with exit code 1, before any side effect. The one exception is the second of two first starts, see [Concurrent starts](#concurrent-starts). All failing remotes are listed in one message:

```
stillsuit: the remotes of /work/app changed since they were pinned
  remote origin: https://github.com/other/app.git, pinned: https://github.com/me/app.git
  remote fork: github.com:me/fork.git, not pinned
The agent can edit .git/config. Check the remotes with `git remote -v`.
If the change is yours, delete the entry "/work/app" from ~/.config/stillsuit/pins.json and start again.
```

The message names the file with `~` for the home dir. The dir, remote names and URLs in it are escaped, see [Output](#output). The entry is named as its JSON key in the file, with each character outside printable ASCII written as `\uXXXX`.

### Fix after a real change

Delete the entry for the dir from `pins.json` by hand. The next start is a first start and pins the remotes as they are. There is no `--repin` flag.

Deleting the whole file is not the same. It trusts the current remotes of every dir at its next start, also remotes that an agent changed in another dir.

### Unreadable or corrupt file

- A missing file means no entries.
- A file that cannot be read, is not valid JSON or has another shape ends the start with exit code 1. The message names the file and says to fix or delete it. stillsuit does not overwrite it.
- The file is read strictly. Each of these is another shape:
  - the top level is not an object, or has a key other than `dirs`
  - an entry key that is not an absolute path
  - an entry that is not an object, has a key other than `pinned_at` and `remotes`, or misses one of them
  - a `pinned_at` that is not a string
  - a `remotes` value that is not an object of lists of strings
- A file with a looser mode than 0600 is fixed on read with a warning, like the Claude token file, see [credentials.md](credentials.md#claude-code-token).

### Concurrent starts

- A write takes an exclusive lock on `~/.config/stillsuit/pins.lock`, reads the file again, adds the entry, writes a temp file in the same dir and renames it. A reader never sees half a file.
- The write waits for the lock up to 10 seconds. After that the start fails with exit code 1, and the message names the lock file.
- Two first starts in the same dir: the second one finds the entry of the first under the lock. It does not write and compares with that entry instead, in step 5 of [session.md](session.md#start). A mismatch fails the start with exit code 1 and the message of [Later starts](#later-starts). At that point the lock file may already exist. It is the only side effect.
- The lock call fails with `ENOLCK`, `EOPNOTSUPP`, `ENOTSUP` or `ENOSYS` when the file system has no working locks, for example on some NFS homes. The write then runs without the lock. Two first starts in different dirs at the same time can then lose one entry. That dir is pinned again at its next start.
- Any other error of the lock call fails the start with exit code 1.

## Output

- At every start, one stderr line per GitHub repo with a default grant of `read` or `write`: `stillsuit: default github write for me/app (remote origin)`. These lines come right after the pin write.
- The GitLab lines come after the project list of the mint, see [gitlab.md](gitlab.md#mint): `stillsuit: default gitlab read for g/p (remote origin)`. A project that is not in the project list gets only the warning of [gitlab.md](gitlab.md#failures), no default line.
- No line for a repo that a config rule matches at start. The rule decides.
- No line for a level of `no`.
- Without a `gitlab` section, one hint line per remote host, in the same place as the GitHub lines: `stillsuit: GitLab support is off, so remote host git.example.com gets no access. Set gitlab.host in the config to turn it on.` Nothing is granted. The rules:
  - Only hosts of URLs in the forms of [Remotes](#remotes) count, with a host other than `github.com`. Local paths, other schemes and URLs with no host give no hint.
  - The host is lowercase, with no user, password or port. It is escaped like a URL. Two remotes or URLs on one host give one line.
  - No hint when both GitLab levels are `no`.
  - The hint also shows when both GitHub levels are `no`.
  - No hint when git is missing or fails, and none for a dir that is not the top level of a repo.
- The first start prints the pinned remotes. One line names the file, then one line per remote URL, ignored remotes included. A dir with no remotes gets `stillsuit: pinned /work/app with no remotes in ~/.config/stillsuit/pins.json`.
- The session log gets the same lines, plus one line per remote that was ignored, with the reason.

First start output:

```
stillsuit: pinned the remotes of /work/app in ~/.config/stillsuit/pins.json
stillsuit:   origin https://github.com/me/app.git
stillsuit:   upstream github.com:up/app.git
```

Remote names and URLs come from `.git/config`, which the agent can write. Every remote name and URL that stillsuit prints or logs is escaped, like the user names in [ssh.md](ssh.md#logging):

- A remote name is written as it is when it has only letters, digits, `.`, `_` and `-`. Any other name is written in double quotes. Inside the quotes, `"`, `\`, spaces and bytes outside printable ASCII are written as `\xNN`. The raw name is cut to 64 bytes first, then escaped. A cut name gets `...` right after it.
- In a URL, `"`, `\`, spaces and bytes outside printable ASCII are written as `\xNN`. The raw URL is cut to 256 bytes first, then escaped. A cut URL gets `...` right after it.
- The dir path in the pin lines and in the failure message is escaped like a URL, but never cut.
- This also holds for the GitHub proxy deny message and log lines that name a remote, see [github-proxy.md](github-proxy.md#default-grant).

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| The first start with no entry trusts the remotes as they are, also when earlier sessions ran in that dir without a pin. An agent that changed `.git/config` before that start gets the default for the repo it chose. See [First start](#first-start) for the cases. | There is nothing to compare against. The first start prints every pinned remote with its URLs, so the developer can check them. |
| A level of `write` lets the agent push to the current repo with no rule written. | That is the point of the feature. The guards of `write` still apply, see [github-proxy.md](github-proxy.md#write-rules) and [gitlab.md](gitlab.md#accepted-risks). |
| A default grant cannot be removed in a running session. An added rule can only lower it to `read`. | Set the level to `no` in the config and start again. |
| Without working file locks, a pin of one dir can get lost when two first starts in different dirs write at the same time. | Rare. The lost dir is pinned at its next start. |

## Rejected ideas

| Idea | Why not |
| --- | --- |
| Writing pins into the config file | Rules are not tied to a dir, so they cannot detect a changed remote. The config is often kept in dotfiles. Pinned rules would freeze the levels. |
| Defaults limited to `no` and `read` | Write is the main point of the feature. |
| A `--repin` flag, prompts or merging of changed remotes | Remote changes are rare. Deleting the entry by hand is enough, and the error message names it. |
| Default grants for dirs added with `--add-dir` | They can hold many repos. Only the current dir counts. |

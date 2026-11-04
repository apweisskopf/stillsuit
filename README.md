# stillsuit

Runs Claude Code in a container. The agent works with GitHub and AWS without holding your real credentials.

- GitHub: the token stays on the host. A proxy adds it to requests that your config allows, read or write, per repo.
- AWS: the agent gets short-lived role credentials for the profiles you choose.
- Your Claude settings, hooks and plugins cannot be changed from inside the container.

## Install

Needs:

- podman, rootless. On Linux it needs pasta.
- gh, logged in with `gh auth login`
- the `claude` CLI
- AWS CLI v2, only for AWS profiles

[mise](https://mise.jdx.dev) installs Go and builds the binary:

```
mise install            # installs the Go version from mise.toml
mise run build          # writes bin/stillsuit
```

Copy `bin/stillsuit` somewhere on your `PATH`, or run `go install ./cmd/stillsuit`.

## First run

Run `stillsuit` in a project dir. On the first run it does three things:

- It creates a CA in `~/.config/stillsuit/ca`. The private key stays on the host.
- It runs `claude setup-token`. Approve in the browser, then paste the token. It is stored in `~/.config/stillsuit/claude-token`, mode 0600.
- It builds the container image. This takes a few minutes. Later runs reuse the image.

On macOS, start `podman machine` first. The machine must share your home dir, which is the default.

## Usage

```
stillsuit [--add-dir PATH]... [--aws-profile NAME]... [--ssh-host USER@HOST]... [--config PATH] [--rebuild] [--rebuild-all] [claude args...]
```

Examples:

```
stillsuit                              # like claude, in the current dir
stillsuit -p "explain this repo"       # arguments go to claude
stillsuit --resume
stillsuit --add-dir ../shared-lib      # repeatable, mounted read-write
stillsuit --aws-profile dev-readonly   # repeatable
stillsuit --ssh-host git@example.com   # repeatable, uses your ssh-agent
stillsuit --rebuild                    # rebuild the image, for a newer Claude Code
stillsuit --rebuild-all                # rebuild every layer, also the Debian packages
```

Every other argument goes to `claude` unchanged. A claude value that looks like a stillsuit flag must come after `--`, for example `stillsuit -p -- --rebuild`.

`stillsuit` exits with the exit code of `claude`. When it stops, it removes the container, stops the proxy and deletes the session dir.

## Config file

`~/.config/stillsuit/config.json`. A missing file means defaults. `--config PATH` reads another file instead. That file must exist.

```json
{
  "github": [
    { "match": "myorg/*", "permissions": "write" },
    { "match": "*/*", "permissions": "read" }
  ],
  "aws_profiles": ["dev-readonly"],
  "ssh_hosts": ["deploy@build.example.com", "deploy@db.example.com:2222"],
  "gitlab": {
    "host": "gitlab.example.com",
    "rules": [
      { "match": "team/secret", "permissions": "read" },
      { "match": "team/**", "permissions": "write" }
    ]
  },
  "proxy_ca_file": "/path/to/extra-ca.pem"
}
```

| Key | Meaning |
| --- | --- |
| `github` | Ordered list of rules. Each has `match` (`owner/repo`, `*` as wildcard) and `permissions` (`read` or `write`). The first match wins. A repo with no match is denied. Without this key, all GitHub access is denied. |
| `aws_profiles` | AWS profiles used when no `--aws-profile` flag is given. Flags replace this list. |
| `ssh_hosts` | SSH logins the agent may use, as `user@host` or `user@host:port`. Each host needs a line in a known_hosts file that ssh uses, for example `~/.ssh/known_hosts`. Jump hosts need their own entry. Uses your ssh-agent, so `SSH_AUTH_SOCK` must be set. Flags replace this list. |
| `gitlab` | One self-hosted GitLab host and its ordered access rules, `host` and a `rules` list. Each rule has `match`, a project path where `*` matches inside one segment and `**` matches any number of segments, and `permissions` (`read` or `write`). A project with no matching rule is denied. Without this key, GitLab support is off. `host` is a host name, with an optional context root if GitLab is served under a path, for example `"host": "gitlab.example.com/git"` when its API is at `https://gitlab.example.com/git/api/v4`. The host name is lowercased, the root keeps its case. `glab` must be logged in to the host on your machine. With a context root, log in with `glab auth login --hostname gitlab.example.com/git`. |
| `proxy_ca_file` | Absolute path, or starting with `~/`, to a PEM file with extra CA certificates. Set it if an upstream proxy inspects TLS. |

If you are behind an upstream proxy, `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` are respected. They are passed into the container as they are. If a proxy URL holds a user name and password, the agent can read them. Keep proxy credentials out of the proxy URL.

## Limits

- The `env` block in your Claude `settings.json` also applies inside the container. It can override variables that stillsuit sets, such as the proxy or auth variables, and break stillsuit.
- Helpers in your Claude `settings.json` that use host paths fail in the container. This covers `apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport` and `otelHeadersHelper`. stillsuit does not turn them off.
- A status line or hook runs in the container only if its command is a file under `~/.claude`, or `bash` or `sh` followed by such a file. stillsuit checks and mounts only that one file, read-only. It does not check the rest of the command line. A symlink that points outside `~/.claude`, and files such as `.credentials.json`, `history.jsonl`, `projects/` and `settings*.json`, do not count. stillsuit removes every unsupported status line or hook from the container copy of `settings.json` and prints one line for each. Tools such as `jq` must be in the image.
- An `ssh_hosts` entry for GitHub lets ssh reach GitHub with your own key. That skips the `github` rules.
- Symlinked skills, agents, commands or plugins that point outside `~/.claude` do not work in the container. The link target is not mounted.

## Logs

- Session logs are in `~/.local/state/stillsuit/logs/`, one file per run. On an error, `stillsuit` prints the path.
- Session dirs in `~/.local/state/stillsuit/sessions/` are deleted at exit. After a crash, the next run removes the leftovers.

How it works: [docs/spec/overview.md](docs/spec/overview.md)

## License

Copyright (C) 2026 Andrea Weisskopf

stillsuit is free software under the GNU Affero General Public License, version 3 or any later version (`AGPL-3.0-or-later`). See [LICENSE](LICENSE).

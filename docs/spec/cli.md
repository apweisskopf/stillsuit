# CLI

```
stillsuit [--aws-profile NAME]... [--config PATH] [--rebuild] [--rebuild-all] [claude args...]
```

stillsuit runs in the current dir. That dir is the project.

## Flags

| Flag | Meaning |
| --- | --- |
| `--aws-profile NAME` | Give the session credentials for this AWS profile. Repeatable. `--aws-profile=NAME` works too. Flags replace `aws_profiles` from the config file. |
| `--config PATH` | Read the config from this file instead of `~/.config/stillsuit/config.json`. `--config=PATH` works too. See [Config file](#config-file). |
| `--rebuild` | Rebuild the image to get the newest gh, Claude Code and mise. The other layers come from the cache, unless a newer base image redoes them all. See [image.md](image.md#tag-and-rebuild). |
| `--rebuild-all` | Rebuild every layer of the image, also the Debian packages and the AWS CLI. If both flags are given, `--rebuild-all` wins. |
| `-h`, `--help` | Print a short usage text and the stillsuit version, then exit 0. Release builds show the tag as version, other builds show `dev`. |

Rules:

- Every other argument goes to `claude` unchanged and in order.
- If the host Claude `settings.json` sets `model`, stillsuit puts `--model <model>` in front of the claude args. A `--model X` or `--model=X` before a bare `--` wins, then stillsuit adds nothing. If `env.ANTHROPIC_MODEL` in that file is a non-empty string, stillsuit adds nothing either. See [container.md](container.md#model).
- stillsuit flags are found anywhere before a bare `--`. After `--`, nothing is parsed.
- A claude value that looks like a stillsuit flag must come after `--`, for example `stillsuit -p -- --rebuild`.
- An empty `--config` value is an error too.
- An empty `--aws-profile` value, or one that starts with `-`, is an error.
- `--bare` before `--` is refused. It ignores `CLAUDE_CODE_OAUTH_TOKEN`, so claude would start without a login.
- `--version` is left to claude.

## Config file

`~/.config/stillsuit/config.json`, in JSON. A missing file means defaults.

`--config PATH` replaces this path. A leading `~/` is expanded to the home dir and a relative path is relative to the current dir. The file is read the same way and must be valid. Unlike the default path, an explicit path that does not exist or cannot be read is an error with exit code 1, and the message names the file. The flag changes nothing else. The Claude token, the session logs and all other state stay under `~/.config/stillsuit` and the state dir.

| Key | Default | Meaning |
| --- | --- | --- |
| `aws_profiles` | none | List of AWS profile names used when no `--aws-profile` flag is given. Flags replace the list. |
| `proxy_ca_file` | none | Path to a PEM file with extra CA certificates, for an upstream proxy that inspects TLS. A leading `~/` is expanded to the home dir. The GitHub proxy, the image and the image build all trust it, see [image.md](image.md). |
| `github` | none | Ordered list of GitHub access rules. Without it, all GitHub access is denied. See below. |

The file is read strictly. These are errors, and the message names the file:

- unknown keys
- a key that appears twice in one object, compared without case
- an empty or duplicated profile name
- a relative `proxy_ca_file` after `~/` expansion
- a `github` rule with unknown keys, a missing `match` or `permissions`, or an unknown permission name
- a `github` match that is not `owner/repo`, that has an empty part, that has a character other than letters, digits, `-`, `_`, `.` and `*`, or that has a `.` in the owner part. GitHub owner names have no dots.

### The `github` section

```json
{
  "github": [
    { "match": "myorg/secret-repo", "permissions": "read" },
    { "match": "myorg/*", "permissions": "write" },
    { "match": "*/*", "permissions": "read" }
  ]
}
```

- Each rule has `match` (`owner/repo`, `*` as wildcard) and `permissions` (`read` or `write`).
- The first matching rule wins. A repo that matches no rule is denied, reads included.
- A missing section or an empty list is valid. Every GitHub request is then denied. The message says `no github section` for a missing section and `no github rule matches` for an empty list.
- There are no defaults and no old-format fallback. A config without the section has no GitHub access.

The meaning of the rules and permissions is in [github-proxy.md](github-proxy.md#access-rules). Rules and permission sets are separate on purpose, so custom sets and finer rules can come later without a change of shape.

`proxy_ca_file` must exist and hold at least one PEM certificate. This is checked before the slow steps.

## Environment

- `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` (and the lowercase names) are respected, see [container.md](container.md) and [github-proxy.md](github-proxy.md).
- No other variable changes stillsuit.

## Exit codes

| Code | Case |
| --- | --- |
| claude's code | claude ran and exited |
| 0 | `--help` |
| 1 | startup failed (preflight, token, image, proxy, container), running as root, config or home dir error, a host Claude `settings.json` that is not valid JSON |
| 2 | bad arguments, `--bare`, or a refused project dir (list below) |
| 128 + signal | SIGTERM or SIGHUP, before or after the container started |
| 130 | Ctrl-C while the start is still running |
| 125, 126, 127 | podman itself failed. stillsuit returns the code with an error message |

On every error after the session log is open, stillsuit prints its path.

## Refused project dirs

stillsuit exits with code 2 when the project dir (with symlinks resolved) is:

- `/`, the home dir, or a parent of the home dir
- `~/.config` itself
- equal to, a parent of or inside one of: `~/.config/stillsuit`, the stillsuit state dir, `~/.ssh`, `~/.aws`, `~/.config/gh`, `~/.claude`

stillsuit exits with code 1 when the project path or the home path contains `:` or `,`. These cannot be written safely in a mount argument. On macOS the project should be under the home dir, because podman machine shares only the home dir.

stillsuit refuses to run as root (uid 0) and exits with code 1. The container user mapping needs a normal user.

## Preflight

Before any side effect or slow step, stillsuit checks the host. It prints one line per problem and exits 1:

- podman is missing or not usable (for example the podman machine is stopped)
- `gh` is missing or not logged in to github.com
- `aws` is missing while AWS profiles are set
- `claude` is missing while no Claude token file exists
- `proxy_ca_file` does not exist

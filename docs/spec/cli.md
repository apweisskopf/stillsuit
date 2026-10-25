# CLI

```
stillsuit [--aws-profile NAME]... [--rebuild] [claude args...]
```

stillsuit runs in the current dir. That dir is the project.

## Flags

| Flag | Meaning |
| --- | --- |
| `--aws-profile NAME` | Give the session credentials for this AWS profile. Repeatable. `--aws-profile=NAME` works too. Flags replace `aws_profiles` from the config file. |
| `--rebuild` | Rebuild the image, for example to get a newer Claude Code. |
| `-h`, `--help` | Print a short usage text and the stillsuit version, then exit 0. Release builds show the tag as version, other builds show `dev`. |

Rules:

- Every other argument goes to `claude` unchanged and in order.
- stillsuit flags are found anywhere before a bare `--`. After `--`, nothing is parsed.
- A claude value that looks like a stillsuit flag must come after `--`, for example `stillsuit -p -- --rebuild`.
- An empty `--aws-profile` value, or one that starts with `-`, is an error.
- `--bare` before `--` is refused. It ignores `CLAUDE_CODE_OAUTH_TOKEN`, so claude would start without a login.
- `--version` is left to claude.

## Config file

`~/.config/stillsuit/config.json`, in JSON. A missing file means defaults.

| Key | Default | Meaning |
| --- | --- | --- |
| `aws_profiles` | none | List of AWS profile names used when no `--aws-profile` flag is given. Flags replace the list. |
| `proxy_ca_file` | none | Path to a PEM file with extra CA certificates, for an upstream proxy that inspects TLS. A leading `~/` is expanded to the home dir. The GitHub proxy, the image and the image build all trust it, see [image.md](image.md). |

The file is read strictly. These are errors, and the message names the file:

- unknown keys
- an empty or duplicated profile name
- a relative `proxy_ca_file` after `~/` expansion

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

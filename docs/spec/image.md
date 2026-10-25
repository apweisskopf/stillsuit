# Image

stillsuit builds its image locally from an embedded Containerfile. The first run builds it, which takes a few minutes. Later runs reuse it.

## Contents

- Base: `debian:bookworm-slim`. It works on arm64 and amd64.
- Claude Code, from the official apt repo (stable channel). It is a native binary in `/usr/bin` and needs no Node.js.
- git, gh, curl, ripgrep, jq, less, unzip and openssh-client. gh comes from the official GitHub CLI apt repo.
- mise, from the official mise apt repo. The agent uses it to install tools. Its data dir is `/opt/mise` (`MISE_DATA_DIR`), mode 0777, so any run user can write to it. `HOME` is a tmpfs with a host-specific path, so it cannot hold a fixed `PATH` entry. `/opt/mise/shims` is first in `PATH`, so installed tools work without a login shell. Tools and shims are lost when the container ends. mise self-update is disabled by the empty marker file `/usr/lib/mise/.disable-self-update`. The image does not update tools by itself. `MISE_DISABLE_UPDATE_WARNING=1` hides new version warnings. mise connects directly and does not use the GitHub proxy. So it is not subject to the proxy rules and has anonymous GitHub rate limits.
- AWS CLI v2 in `/usr/local`. The zip is picked by `uname -m` (x86_64 or aarch64).
- The stillsuit CA certificate in the system trust store.
- The upstream proxy CA in the system trust store, if `proxy_ca_file` is set.
- A `gh` wrapper at `/usr/local/bin/gh`, ahead of the real `/usr/bin/gh` in `PATH`.
- `DISABLE_AUTOUPDATER=1`. Claude Code never updates itself. Use `stillsuit --rebuild`.

Not in the image:

- no user. Root is the image default, and stillsuit always starts the container with `--user`, see [container.md](container.md)
- no sudo and no podman socket
- no per-session values. The proxy URL, its password and the git identity change each run, so they are set at run time
- no git config. The routing to the GitHub proxy comes from `GIT_CONFIG_*` env vars

Claude Code is the latest version at build time, on purpose.

## The gh wrapper

- Without `STILLSUIT_GITHUB_PROXY` it exits 1 with a message and never talks to GitHub directly.
- It unsets `GITHUB_TOKEN`, `GITHUB_ENTERPRISE_TOKEN`, `GH_ENTERPRISE_TOKEN`, `NO_PROXY` and `no_proxy`. A `NO_PROXY` with `github.com` would skip the proxy.
- It sets `HTTPS_PROXY` and `https_proxy` to the GitHub proxy URL and a dummy `GH_TOKEN=stillsuit-dummy-token`, then runs the real `gh`. `gh` refuses to run when logged out, which is why the dummy exists.

## Tag and rebuild

- The tag is `stillsuit:<12 hex>`. It is a sha256 over all embedded files (names and contents), the stillsuit CA certificate and the upstream proxy CA if there is one.
- Without `proxy_ca_file` the hash is computed as if the option did not exist.
- A change to any input gives a new tag and a rebuild. The old image stays.
- If the tag exists, nothing is built. A podman error other than "no such image" stops the start and shows the podman stderr.
- `stillsuit --rebuild` builds with `--no-cache --pull=newer`. It also refreshes the base image and gets a newer Claude Code.
- Build output goes to stderr. An error carries the last 2 KB of it.

Build behind an upstream proxy:

- `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` and the lowercase names are passed as build args when set on the host.
- The value travels in the environment of the podman process, so a proxy password is not in the command line or in `podman history`.
- A loopback proxy host (`localhost`, `127.0.0.0/8`, `0.0.0.0`, `::1`) is rewritten to the host address as seen from the container. `NO_PROXY` is left alone.
- The upstream proxy CA is copied in the first layer and trusted before the first download, so `apt`, `curl` and the AWS CLI download work behind an inspecting proxy. The stillsuit CA is copied in the last layers, so a new CA does not redo the downloads.

## CAs

The container trusts two CAs:

- the stillsuit CA, always
- the upstream proxy CA from `proxy_ca_file`, if set. It is the same file the GitHub proxy trusts on the host.

`proxy_ca_file` must hold at least one PEM certificate, otherwise stillsuit stops before the build with an error that names the file.

Claude Code, gh, git, curl and the AWS CLI must all trust both CAs. Claude Code and the AWS CLI are believed to read the system store, so `NODE_EXTRA_CA_CERTS` and `AWS_CA_BUNDLE` are not set. This is not yet verified behind a real inspecting proxy, see [../testing.md](../testing.md).

### The stillsuit CA

- Created once per machine on the first run, in `~/.config/stillsuit/ca/`: `ca.pem` (mode 0644, the public certificate) and `ca-key.pem` (mode 0600). The dir is mode 0700. Loose modes are fixed on load with a warning.
- ECDSA P-256, valid 10 years, a CA with path length 0.
- The private key never leaves the host. Only the public certificate is baked into the image.
- If only one of the two files exists, stillsuit stops and says to delete both. A new CA changes the image tag, so the image is rebuilt.
- A certificate that is not a CA, that does not match the key, or that expires within a day is refused.
- Leaf certificates for `github.com`, `api.github.com` and `uploads.github.com` are ECDSA P-256 with the host as SAN, valid 24 hours, cached in memory per host and renewed in the last hour. They never outlive the CA.
- No name constraints, see [overview.md](overview.md).

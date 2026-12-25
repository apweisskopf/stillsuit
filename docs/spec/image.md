# Image

stillsuit builds its image locally from an embedded Containerfile. The first run builds it, which takes a few minutes. Later runs reuse it.

## Contents

- Base: `debian:trixie-slim`, the current Debian stable. It works on arm64 and amd64.
- Claude Code, from the official apt repo (stable channel). It is a native binary in `/usr/bin` and needs no Node.js.
- gh, from the official GitHub CLI apt repo.
- glab, from the `.deb` of the newest GitLab CLI release on gitlab.com, see [Layers](#layers).
- Tools from Debian:
  - git, curl, wget, ripgrep, jq, less, tree, patch, file, procps and openssh-client
  - unzip, zip, xz-utils and bzip2. Some mise downloads are `.tar.xz`.
  - python3, python3-venv and python3-pip. Claude Code hooks and small scripts expect a system `python3`. Debian blocks `pip install` into the system Python, so pip is used inside a venv.
  - build-essential and pkg-config. Native npm and pip packages and some mise tools compile from source.
  - vim-tiny, as the editor for git and gh. `EDITOR=vi` is set, because gh does not use the `vi` alternative and would fall back to nano, which is not in the image.
- mise, from the official mise apt repo. The agent uses it to install tools. Its data dir is `/opt/mise` (`MISE_DATA_DIR`), empty in the image, root-owned and mode 0777, so any run user can write to it. `HOME` has a host-specific path, so it cannot hold a fixed `PATH` entry. `/opt/mise/shims` is in `PATH` right after the wrapper dir, so installed tools work without a login shell. With a mise config in the project dir or with host global tools, a mise volume of the project is mounted there, see [container.md](container.md#mise-tool-cache). It keeps the tools of the project config across sessions. Tools and shims that the session adds are lost when the container ends. At start the start script runs `mise install` for the project and the global tools, see [container.md](container.md#mise-install). mise self-update is disabled by the empty marker file `/usr/lib/mise/.disable-self-update`. The image does not update tools by itself. `MISE_DISABLE_UPDATE_WARNING=1` hides new version warnings. mise connects directly and does not use the GitHub proxy. So it is not subject to the proxy rules and has anonymous GitHub rate limits.
- AWS CLI v2 in `/usr/local`. The zip is picked by `uname -m` (x86_64 or aarch64).
- The stillsuit CA certificate in the system trust store.
- The upstream proxy CA in the system trust store, if `proxy_ca_file` is set.
- A `gh` wrapper at `/usr/local/lib/stillsuit/bin/gh` and a `glab` wrapper at `/usr/local/lib/stillsuit/bin/glab`. That dir is first in `PATH`, ahead of the mise shims and of the real `/usr/bin/gh` and `/usr/bin/glab`. The wrappers always win over mise shims, so a project that installs `gh` or `glab` with mise still gets the dummy token and the proxy. `aws` and `stillsuit-ssh-start` stay in `/usr/local/bin`, behind the shims, so a project can still pin `aws` with mise.
- The SSH relay and its start script, see [The SSH relay](#the-ssh-relay).
- `DISABLE_AUTOUPDATER=1`. Claude Code never updates itself. Use `stillsuit --rebuild-image`.
- `LANG=C.UTF-8` and `EDITOR=vi`.
- `AWS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`, `SSL_CERT_FILE` and `REQUESTS_CA_BUNDLE`, all set to `/etc/ssl/certs/ca-certificates.crt`, see [CAs](#cas).

Not in the image:

- no user. Root is the image default, and stillsuit always starts the container with `--user`, see [container.md](container.md)
- no sudo and no podman socket
- no per-session values. The proxy URL, its password and the git identity change each run, so they are set at run time
- no git config. The routing to the GitHub proxy comes from `GIT_CONFIG_*` env vars

Claude Code, gh, glab and mise are the latest versions at build time, on purpose.

## The gh wrapper

- Without `STILLSUIT_GITHUB_PROXY` it exits 1 with a message and never talks to GitHub directly.
- It unsets `GITHUB_TOKEN`, `GITHUB_ENTERPRISE_TOKEN`, `GH_ENTERPRISE_TOKEN`, `NO_PROXY` and `no_proxy`. A `NO_PROXY` with `github.com` would skip the proxy.
- It sets `HTTPS_PROXY` and `https_proxy` to the GitHub proxy URL and a dummy `GH_TOKEN=stillsuit-dummy-token`, then runs the real `gh`. `gh` refuses to run when logged out, which is why the dummy exists.
- It sets `GH_TELEMETRY=false`, also over an outer value. gh would send usage events to `cafe.github.com`. The GitHub proxy refuses that tunnel with `tunnel-target`, so the setting keeps gh quiet and free of errors.

## The glab wrapper

- Without `STILLSUIT_GITLAB_HOST`, or with a missing or empty GitLab token file, it exits 1 with a message for each case and never runs `glab`. A missing or empty token file means no token.
- It unsets `GITLAB_TOKEN`, `GITLAB_ACCESS_TOKEN` and `OAUTH_TOKEN`.
- It unsets `GITLAB_URI`, `GL_HOST`, `GITLAB_API_HOST` and `GITLAB_SUBFOLDER`.
- It sets `GITLAB_TOKEN` from the token file, `GITLAB_HOST` from `STILLSUIT_GITLAB_HOST`, `GITLAB_SUBFOLDER` from `STILLSUIT_GITLAB_ROOT` when that is set, and a few `GLAB_*` settings, then runs the real `glab`.

The details are in [gitlab.md](gitlab.md#glab).

## Wrappers and mise

The wrapper dir is before the mise shims in `PATH`, so the `gh` and `glab` wrappers win over a shim of the same name. This holds in every command stillsuit starts and in commands that mise starts, because mise puts the tool dirs at the shims position. Both wrappers run the real binary from `/usr/bin`.

Login shells are not supported, see [overview.md](overview.md#rejected-ideas).

A `gh` or `glab` version pinned with mise is ignored, see [overview.md](overview.md#accepted-risks).

## The SSH relay

ssh needs a unix socket for `SSH_AUTH_SOCK`. The SSH agent filter on the host listens on TCP, see [ssh.md](ssh.md#in-the-container). The relay connects the two.

- openssh-client from Debian stays as it is. Debian stable ships OpenSSH 10, which sends `session-bind@openssh.com`. No other ssh change is needed.
- Its `/etc/ssh/ssh_config` includes `/etc/ssh/ssh_config.d/*.conf` before its own `Host *` block. The first value ssh reads wins, so the stillsuit config mounted there wins over the Debian defaults, see [ssh.md](ssh.md#in-the-container).
- The relay is a small script run with `/usr/bin/python3` by absolute path, so a `python3` installed with mise cannot replace it.
- The start script `/usr/local/bin/stillsuit-ssh-start` is used in every session, also with no SSH host, see [container.md](container.md#command). Its first argument is `required` when the session has SSH hosts at start, and `optional` when it has none. stillsuit then passes `claude` and the claude args. The script sets `HOME` to mode 0700, creates `~/.terraform.d` and the link to `/etc/stillsuit/tfc/default.tfrc.json` (a warning on failure), starts the relay in the background and waits up to 5 seconds for the socket. Then it runs `mise install` when the project dir has a mise config or `/etc/stillsuit/mise/config.toml` exists, see [container.md](container.md#mise-install). Last it runs `claude` and the args in its place. If the socket does not show up with `required`, it prints a message and exits 122. stillsuit then reports that the SSH relay failed, see [cli.md](cli.md#exit-codes). With `optional`, it prints a warning and goes on, see [control.md](control.md#setup-at-start). If `mise install` fails, it exits 123, or with the mise exit code when that is above 128, see [container.md](container.md#mise-install).
- The relay binds the socket under a temp name in the same dir, starts listening and then renames it to `agent.sock`. The start script never sees a socket that refuses connections.
- The relay reads the filter address and the password from `STILLSUIT_SSH_AGENT` and `STILLSUIT_SSH_AGENT_PASSWORD`.
- The relay does not contact the filter at start. It dials the filter for each client connection. The filter is started before the container, so it is normally up. If a dial fails, the relay closes that client connection and ssh goes on without an agent. This is intended: the relay has no other way to report the error, and the filter log shows nothing for it.
- If the relay dies during the session, SSH stops working until the next session. It is not restarted.

## Tag and rebuild

- The tag is `stillsuit:<12 hex>`. It is a sha256 over all embedded files (names and contents), the stillsuit CA certificate and the upstream proxy CA if there is one.
- Without `proxy_ca_file` the hash is computed as if the option did not exist.
- A change to any input gives a new tag and a rebuild. The old image is removed when no container uses it, see [Old images](#old-images).
- If the tag exists, nothing is built. A podman error other than "no such image" stops the start and shows the podman stderr.
- Every build refreshes gh, glab, Claude Code and mise to the newest versions. The Debian packages and the AWS CLI come from the layer cache. So a new tag, for example after a new CA, never gets older tools than the image it replaces.
- `stillsuit --rebuild-image` builds even if the tag exists, with `--pull=newer` and the layer cache. A newer base image redoes all layers anyway, since they build on it.
- `stillsuit --rebuild-all` builds with `--no-cache --pull=newer`. It redoes every layer, also the Debian packages and the AWS CLI.
- Neither rebuild changes the tag.
- Every build gives a new image ID, also when the tag stays. So every mise volume needs a refill. Each is refilled at the next start in its project dir, see [container.md](container.md#refill).
- Build output goes to stderr. An error carries the last 2 KB of it.

Build behind an upstream proxy:

- `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY` and the lowercase names are passed as build args when set on the host.
- The value travels in the environment of the podman process, so a proxy password is not in the command line or in `podman history`.
- A loopback proxy host (`localhost`, `127.0.0.0/8`, `0.0.0.0`, `::1`) is rewritten to the host address as seen from the container. `NO_PROXY` is left alone.
- The upstream proxy CA is copied in the first layer and trusted before the first download, so `apt`, `curl` and the AWS CLI download work behind an inspecting proxy. The stillsuit CA is copied in the last layers, so a new CA does not redo the downloads.

### Old images

After every successful build stillsuit removes the old stillsuit images that no container uses. This holds for a first build, `--rebuild-image` and `--rebuild-all`. In the same step it removes the mise volumes with a stale stamp, see [mise volumes](#mise-volumes).

- The cleanup is a step of the session start, right after the image check, see [session.md](session.md#start). The image build itself removes nothing.
- Integration tests build their images under their own name, `stillsuit-test:<12 hex>`. So a test never replaces or removes an image of a real run. The cleanup is turned off in tests.

- Old images are the images with a `stillsuit:` tag other than the tag just built.
- A rebuild of the same tag leaves the image it replaces without a tag. stillsuit notes the id of the tagged image before the build. If the tag points at another image after the build, the noted image counts as old too.
- stillsuit removes each old image with `podman rmi`, without `--force`. podman refuses to remove an image that a container uses, running or stopped. Such an image stays, for example the image of a running session of an older stillsuit version. A later build removes it.
- An exception is the untagged image of a same-tag rebuild that a container uses. It stays until the user removes it, for example with `podman rmi <id>`. A later build does not know its id.
- An image that is already gone is skipped without a warning.
- Other images without a tag and images of other names are not touched.
- Each removed image gets one stderr line and one log line with its tag or id.
- A removal that fails for another reason gets a warning line on stderr and in the log. It never fails the start.

Accepted risk: a build can remove the image of a session that checked its image but has not started its container yet. This needs two starts with different image tags at the same time. That start then fails with a podman error, and the next start builds the image again. The mise tool cache makes this window wider. A start now holds the image ID longer before its session container runs: through the wait for the mise volume lock, without a time limit, and through the install step. A build in another start can remove the image in that time, also by a same-tag rebuild. The risk is extended, not closed. A check of the image ID again after the lock would not close it, because the image can still go between the install step and the session start.

#### mise volumes

After the old images are removed, stillsuit removes every mise volume with a stale stamp, see [container.md](container.md#mise-volume). It runs after the image removal, so the stamps of removed images are stale.

- It skips a volume whose lock is held. It takes the lock without waiting.
- It removes with `podman volume rm`, without `--force`. podman refuses to remove a volume that a container uses, running or stopped. Such a volume stays and is refilled at its next start.
- The stamp file and the lock file of a removed volume are deleted, the lock last and while held.
- A stamp file with no volume is deleted.
- Each removed volume gets one stderr line and one log line with its name and project dir.
- A removal that fails for another reason gets a warning on stderr and in the log. It never fails the start.
- The cleanup is off in tests, like the image cleanup.

There is no automatic prune at a start without a build. `stillsuit prune` removes unused volumes by hand, see [control.md](control.md#prune).

## Layers

The layer order keeps builds fast:

1. The upstream proxy CA.
2. All Debian packages, with one `apt-get update`. The install and `update-ca-certificates` come first, which also trusts the proxy CA from layer 1. Then the layer downloads the apt keys with curl and writes the sources for gh, Claude Code and mise. It installs nothing from them and runs no second `apt-get update`.
3. The AWS CLI.
4. The refresh layer: one `apt-get update`, then gh, Claude Code and mise from their repos, glab from its release, and the mise self-update marker. It comes after a build arg that gets a new value on every build. So every build redoes this layer and the ones after it. The command of this layer uses the value, so the cache misses even on podman versions that ignore a changed build arg alone. The build arg is not part of the tag hash.
5. Env vars, the mise dir, the gh and glab wrappers, the SSH relay and the stillsuit CA.

glab has no apt repo. The refresh layer installs it like this:

- It asks the gitlab.com releases API of the GitLab CLI project for the newest release.
- It downloads `glab_<version>_linux_<arch>.deb` and `checksums.txt` of that release. `<arch>` is `amd64` or `arm64`, from `dpkg --print-architecture`.
- It checks the sha256 of the `.deb` against `checksums.txt`. Any failed call, the releases API or a download, fails the build, the same as a checksum mismatch or a missing line.
- It installs the `.deb` with `apt-get`.

The release has no signature. The checksum guards against a broken download, not against a tampered release.

## The egress filter image

Every session runs g0efilter in a holder container, except with [open egress](egress.md#what-it-does). stillsuit does not build this image.

- It is g0efilter's published image, pinned by digest in `internal/egress`: g0efilter 0.11.5, `docker.io/g0lab/g0efilter@sha256:922d82a7a149a328a08433b3890c1fa1cd03c1620d33e2cd740bc29d693c7656`, a multi-arch index.
- Never a tag. A tag can change its content without a stillsuit change.
- podman pulls it by digest at the first start that needs it. A failed pull is an error with the podman message.
- No signature check at run time. A bump of the digest is a reviewed change. The maintainer checks the signature and the provenance of the image then, by hand.

## CAs

The container trusts two CAs:

- the stillsuit CA, always
- the upstream proxy CA from `proxy_ca_file`, if set. It is the same file the GitHub proxy trusts on the host.

`proxy_ca_file` must hold at least one PEM certificate, otherwise stillsuit stops before the build with an error that names the file.

Claude Code, gh, glab, git, curl and the AWS CLI must all trust both CAs. So must the tools the agent installs, such as Node, Python, pip and uv. gh, glab, git, curl and mise read the system store.

Other tools ship their own roots and ignore the system store. The image points them at `/etc/ssl/certs/ca-certificates.crt`, the system bundle. It holds the Debian roots and both CAs. The vars are set always, also without `proxy_ca_file`.

- `AWS_CA_BUNDLE`: the AWS CLI v2. It ships its own CA bundle.
- `NODE_EXTRA_CA_CERTS`: Node and Claude Code. Both add the file to their built-in roots. Claude Code also reads the system store by default.
- `SSL_CERT_FILE`: OpenSSL based tools, Python `ssl` and uv. uv uses its bundled roots by default, and `SSL_CERT_FILE` replaces them. mise also honors it, and it replaces the system store with the same bundle.
- `REQUESTS_CA_BUNDLE`: Python requests and pip.

This is not yet verified behind a real inspecting proxy, see [../testing.md](../testing.md).

### The stillsuit CA

- Created once per machine on the first run, in `~/.config/stillsuit/ca/`: `ca.pem` (mode 0644, the public certificate) and `ca-key.pem` (mode 0600). The dir is mode 0700. Loose modes are fixed on load with a warning.
- ECDSA P-256, valid 10 years, a CA with path length 0.
- The private key never leaves the host. Only the public certificate is baked into the image.
- If only one of the two files exists, stillsuit stops and says to delete both. A new CA changes the image tag, so the image is rebuilt.
- A certificate that is not a CA, that does not match the key, or that expires within a day is refused.
- Leaf certificates for `github.com`, `api.github.com` and `uploads.github.com` are ECDSA P-256 with the host as SAN, valid 24 hours, cached in memory per host and renewed in the last hour. They never outlive the CA.
- No name constraints, see [overview.md](overview.md).

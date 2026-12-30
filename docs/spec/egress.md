# Egress filter

The session has no network access by default. It reaches the hosts of its configured services and the targets on the `egress` list in the config file. This file covers the list, its rules, the automatic entries, the filter that enforces it and the fixed GitHub host list.

## What it does

The session container and the mise install step reach only:

- the targets on the list, called listed entries below
- the hosts stillsuit knows from the services of the session, see [Automatic entries](#automatic-entries)
- the stillsuit services on the host: the GitHub proxy, the MCP proxy and the SSH agent filter

Everything else is refused, the local network and unlisted host loopback ports included. The filter limits connections to the listed and automatic entries, on the local network and on the internet. This makes data leaks harder, but it is not a complete guard against them.

Listed and automatic entries work the same in the filter. What this file says about a listed host, name or target holds for both. Any protocol over TCP works to a listed target: HTTPS, ssh, database clients, message queues. Clients resolve names as usual. A name not on the list resolves to a blocked address, unless that address is already open through a listed entry, see [Accepted risks](#accepted-risks). A direct connection to an address that no listed name resolved to is refused. Denied targets go to the [deny log](#logging).

The list can be empty or missing. The session then reaches the hosts of its services only. Without a config file these are the Claude API and the stillsuit services. The list `["*"]` opens everything. No filter and no holder container run and the filter image is not pulled. This is called open egress below. Its risk is in [Accepted risks](#accepted-risks).

## The list

```json
{
  "egress": [
    "localhost:3128",
    "git.example.com",
    "db.example.com:5432"
  ]
}
```

- A key `egress` in the config file, a list of strings. There is no flag.
- An entry is `host` or `host:port`.
- The host is a DNS name or an IPv4 address, by the rules of SSH host names, see [cli.md](cli.md#ssh-hosts).
- The port is 1 to 65535 with no leading zero. A port means TCP to that port only. Without a port the entry opens every port of the host, UDP included. g0efilter has no form for TCP on any port.
- Names are compared without case. A name entry matches that name only, not its subdomains.
- A name entry opens the addresses the name resolves to, while the DNS answer is valid. An address entry opens that address.
- An entry with the host `localhost` or an address in `127.0.0.0/8` is a loopback entry. It needs a port. It opens that port on the host loopback, for example an upstream proxy. stillsuit translates it to the host address of the platform. All loopback entries with the same port count as the same entry.
- `*` opens everything. It must be the only entry.
- These are config errors with exit code 1. The message names the file and the entry:
  - a value that is not a list of strings
  - a bad entry: anything that breaks the rules above. This covers `*` next to another entry, any other wildcard, a regular expression, a CIDR range, an IPv6 address, a protocol prefix such as `udp/`, a loopback entry without a port, and a link-local, unspecified or multicast address. One error for every form.
  - a duplicate entry: the same host without case and the same port

These never open on their own and need a listed entry:

- The upstream proxy. Without its entry, nothing goes through it.
- Host loopback services. Each needs a loopback entry with its port.
- AWS endpoints, package registries, module sources and Terraform provider hosts other than `releases.hashicorp.com`. Each host the session uses needs an entry, unless it goes through a listed upstream proxy.
- The hosts of optional Claude Code features, see its [network docs](https://code.claude.com/docs/en/network-config#network-access-requirements).
- GitHub for tools that connect to it directly, see [GitHub hosts](#github-hosts).

What stillsuit adds itself, never shown as entries:

- the host address with the port of the GitHub proxy, the MCP proxy and the SSH agent filter of this session

## Automatic entries

stillsuit opens the hosts it knows from the services of the session:

| Service | When | Entries |
| --- | --- | --- |
| Claude API | every session | `api.anthropic.com:443`. Claude Code needs only this host at run time, because the session logs in with a token |
| GitLab | the config has a `gitlab` section, also without rules | `<host>:443`, without the context root |
| SSH | each SSH host of the session | `<host>:<port>`, port 22 when the entry has none |
| TFC | the session has at least one team | `app.terraform.io:443`, `archivist.terraform.io:443`, `registry.terraform.io:443`, `releases.hashicorp.com:443` |

- `--ssh-host` and `--tfc-team` count like the config keys they replace.
- An entry lives as long as its service. The Claude API and GitLab entries last for the whole session. The SSH and TFC entries follow `add` and `remove`, see [Changes of ssh and tfc](#changes-of-ssh-and-tfc).
- The mise install step reaches the automatic entries too.
- Nothing is written to the config file.

The config key `auto_egress` is `true` or `false`. Without the key it is `true`. There is no flag and no switch per service. Any other value, `null` included, is a config error with exit code 1: `config <path>: auto_egress must be true or false`.

| `egress` | `auto_egress` `true` or missing | `auto_egress` `false` |
| --- | --- | --- |
| missing or `[]` | starts with the automatic entries only | preflight error, exit 1, see [Start](#start) |
| entries | starts with both | starts with the listed entries only |
| `["*"]` | open egress | open egress. Not an error, the key has no effect |

`false` holds for the whole session. `add ssh` and `add tfc` then open nothing.

Merge rules:

- An entry can be listed and automatic. It counts once in the policy and in `list egress`. This is never an error. Two entries are the same by the duplicate rule of [The list](#the-list).
- `host` and `host:22` are two entries. Both are open and both are shown. `host` covers every port, so while it is listed, port 22 stays reachable after its service is gone.
- Several services can need the same entry. It closes when the last one is gone and it is not listed.

Hosts without an automatic entry:

- An SSH host that is `localhost`, `host.containers.internal`, `host.docker.internal`, or a loopback, link-local, unspecified or multicast address. There is no error and no message.
- Such an SSH entry is valid behind a jump host, where `localhost` means the jump host. A loopback entry in the filter would open that port on the developer's machine instead.
- `host.containers.internal` and `host.docker.internal` are the developer's machine. The container finds them in `/etc/hosts`, so the filter never sees a lookup and an entry with one of these names opens nothing. To reach an SSH server there, list `localhost:PORT`.
- Private addresses and names in the local network get an entry like any other host.

## Changes during a session

`stillsuit add egress ENTRY...`, `remove egress ENTRY...` and `list egress`. The kind works like `ssh`, see [control.md](control.md#egress).

- They change the list. They work in every session with a filter. A remove can leave the list empty.
- Entries follow the rules of [The list](#the-list). A bad entry is an error with exit code 2, a loopback entry without a port included.
- `*` is a bad entry here. To open everything, start a new session with `["*"]`.
- `add egress` without a value asks for one entry as a line in a terminal.
- An entry that is already listed counts once. The command says so.
- An add of an entry that is only automatic puts it on the list. It then stays open when its service goes.
- A remove of an entry that the session does not have is an error with exit code 2. Entries from the config can be removed too.
- A remove of an entry that is listed and automatic takes it off the list. It stays open, and the command says so:

  ```
  Removed egress git.example.com:22 from the list, it stays open for ssh git@git.example.com
  ```

- A remove of an entry that is only automatic is an error with exit code 2. Nothing changes, also not for the other entries of the command. The second text is for every entry that `claude` or `gitlab` needs:

  ```
  egress entry git.example.com:22 is open for ssh git@git.example.com, remove that instead
  egress entry api.anthropic.com:443 is open for claude, which cannot be removed from a session. To keep it closed, start one with "auto_egress": false
  ```

- The command returns once the policy is written and the holder signalled.
- A name add applies in place, within a second.
- A remove and an address add rebuild the rules. Every address resolved before the rebuild stays blocked until the client looks the name up again. Tools that cache DNS may need a restart.
- A remove does not close open connections. This is an accepted risk, as for the other kinds.
- With open egress, `add egress` and `remove egress` fail with exit code 1 and say that egress is open, because the network namespace is set at start. `list egress` shows `egress is open`.
- The list of the session is what the config says plus the changes. Nothing is written back to the config file.

`list egress` shows one line per entry:

```
egress
  gitlab.example.com:443   config  gitlab
  db.example.com:5432      added
  api.anthropic.com:443    auto    claude
  build.example.com:22     auto    ssh deploy@build.example.com, ssh git@build.example.com
  app.terraform.io:443     auto    tfc
  ...
  deny log: <dir>
```

- The second column is `config` or `added` for a listed entry and `auto` for one that is only automatic.
- The third column names the services that need the entry: `claude`, `gitlab`, `ssh USER@HOST[:PORT]` as written, and `tfc` without the team. It is empty when no service needs it.
- Listed entries come first in list order, then the automatic ones in the order of the [service table](#automatic-entries).
- Without any entry it shows `none, all network access is blocked`. This needs `auto_egress` `false`.
- The last line names the deny log dir.

### Changes of ssh and tfc

`add ssh`, `remove ssh`, `add tfc` and `remove tfc` change the automatic entries:

1. The service change runs with its own checks, see [ssh.md](ssh.md#changes-during-a-session) and [tfc.md](tfc.md#changes-during-a-session).
2. The session works out the automatic entries again. It always writes the whole policy and signals the filter, also when nothing changed. The filter applies an unchanged policy in place, so resolved addresses stay open.
3. The command returns. On success it prints no line about egress.

- Step 2 runs also after a service change that failed or changed nothing. A failed `remove tfc` still takes the team out, so its hosts must close.
- A changed policy has the effects listed above. `add ssh` with an address, `remove ssh`, and `remove tfc` of the last team rebuild the rules.
- A failed step 2 does not undo the service change. The command exits 1. The kind in the text is `ssh` or `tfc`:

  ```
  the ssh change stands, but its egress entries are not up to date: <error>. Any add or remove of ssh or tfc tries again
  ```

- If the service change failed too, the command shows its error first, then `the egress entries are not up to date: <error>` on a second line. The exit code is that of the service error.
- `list egress` and the checks of `remove egress` then still use the entries from before the change. So a removed service whose host may be open does not look closed.
- Each later policy write uses the services as they are then. The same command again repairs it too, also when it fails because the service is already gone.
- An ending session writes no policy.

`add gitlab` and `remove gitlab` do not touch egress. With a `gitlab` section the host is open from the start.

With open egress nothing is automatic. `add ssh` and `add tfc` work and touch no policy.

## GitHub hosts

The GitHub proxy serves a fixed list of hosts, in every session:

- intercepted, port 443: `github.com`, `api.github.com`, `uploads.github.com`
- tunnels, port 443: `codeload.github.com` (archives) and `release-assets.githubusercontent.com` (release assets). gh reaches them through redirects from the intercepted hosts.

Every other tunnel target is refused with the rule `tunnel-target`, `github.com` on another port included. The other tunnel rules stay: the address check after DNS, and the upstream proxy path for these hosts. See [github-proxy.md](github-proxy.md#interception-and-tunnels).

git and gh need no `egress` entry. They go through the GitHub proxy, which runs on the host, as MCP servers go through the MCP proxy. So any public GitHub repo can be cloned with every list, see [github-proxy.md](github-proxy.md#clone-and-fetch-without-a-rule). A tool that connects to GitHub directly, such as a mise download, needs entries for the hosts it uses, for example `github.com:443`, `api.github.com:443` and `release-assets.githubusercontent.com:443`. Such a connection has no token, so it reads only public data and writes nothing.

Actions run logs and artifacts come from other hosts. gh needs no tunnel for them, because the proxy downloads them on the host, see [Actions downloads](github-proxy.md#actions-downloads).

Out of scope, so failures are expected in every session: all other gh downloads from hosts off this list.

## The filter

- A holder container per session runs g0efilter from the pinned image, see [image.md](image.md). It runs in dns-strict mode with a default deny and a block floor.
- It runs with `--cap-drop=ALL`, `--cap-add=NET_ADMIN`, `no-new-privileges`, a read-only root, `--http-proxy=false`, the session label, the role label `stillsuit.role=egress-filter` and a random `stillsuit-` name. `--http-proxy=false` keeps the host proxy env out of it, as for the session container.
- It runs with `--userns=keep-id:uid=65532,gid=65532`, the user of the image. It then reads the developer's policy and writes logs that the developer owns, mode 0600. In the default user namespace the log write fails.
- Mounts: the session `egress/` dir read-only, holding the policy file. The dir, not the file, so a replaced file is seen. The deny log dir read-write. Nothing else. No session env, no secret.
- Network on Linux: the network args of the session, the pasta args and `--add-host`. stillsuit adds IPv4 only and a pasta DNS forward on a fixed link-local address. g0efilter forwards to that address and pasta to the host resolver, so host-only names resolve.
- Network on macOS: no network args. g0efilter forwards to the resolver that stillsuit read at start.
- g0efilter does not read the resolver from the container. stillsuit passes it.
- Alerts and decision export are off. Both send traffic past the filter.
- It refuses any policy that would stop blocking. stillsuit never writes one, this is a second guard.
- The session container and the install step run with `--network container:<holder>`. Their own run settings stay: `--cap-drop=ALL`, `no-new-privileges`, `keep-id` and the developer's uid. They have no pasta args and no `--add-host`. Both come from the holder.
- g0efilter holds one port inside the namespace, its DNS port. A server in the container cannot bind it and gets "address in use".
- The health check of g0efilter uses an abstract unix socket, which is shared by the namespace. Code in the session can reach it or bind it first. This is harmless: stillsuit checks health only before anything joins the holder.

## Adapter boundary

stillsuit talks to g0efilter through one package. A swap replaces that package and its tests.

stillsuit owns:

- the `egress` and `auto_egress` keys, the entry rules and every config error
- the list of the session and the automatic entries
- the host address and the resolver of the platform, the ports of its own services, and the translation of loopback entries
- the holder lifecycle: run, wait for ready, stop, sweep, and the role label
- the deny log dir and its name
- the join args of the session container and the install step

The adapter owns, and nothing outside it knows:

- the image digest and the run args of the holder, the user namespace included
- the policy file format and the env of g0efilter
- how a change is applied: file rewrite and `SIGHUP`
- how ready is detected: `g0efilter healthcheck` run in the holder
- the names of the log files

The adapter takes a list of entries, each a name or address with an optional TCP port, plus the network args and the resolver of the platform. It returns the holder name to join. g0efilter owns the kernel rules, DNS, matching, the reload and the log format. stillsuit never reads the deny log.

## Start

The listeners of the stillsuit services open early in every session. One order, one code path. The holder steps do not apply with open egress. The steps are those of [session.md](session.md#start):

- Step 4, preflight, before the Claude login and the image build. Each failure is one preflight line, exit 1:
  - podman must be rootless and at least version 4.9, also with open egress. The line says to upgrade podman or to switch to rootless.
  - With `auto_egress` `false` the list must have an entry. Any entry is enough. The line is:

    ```
    the egress list is missing or empty and auto_egress is false, so Claude could not reach its API. Add "egress": ["api.anthropic.com:443"] to <path>, or remove "auto_egress". With an upstream proxy, add its HOST:PORT instead
    ```

- Step 9, after the image check:
  1. Open the listeners of the GitHub proxy, the SSH agent filter and, with an offered MCP server, the MCP proxy. Each takes its port now, so the policy at start holds them. This runs in every session.
  2. On macOS, read the resolver and the host address, see [Platforms](#platforms).
  3. Create the deny log dir and write the policy: the list with loopback entries translated to the host address, the automatic entries, plus the host address with the port of each service.
  4. Start the holder. It pulls the filter image by digest if it is missing. The holder is registered for removal before it runs.
  5. Run `g0efilter healthcheck` in the holder until it passes, at most 10 seconds. The `startup.ready` log line comes too early, before the DNS proxy listens.
  6. A failed pull, a holder that fails or a holder that is not ready in time ends the start with exit 1. The message names the deny log dir, which holds the filter log. No container joins the holder before it is ready.
- Step 10: the install step joins the holder. If `mise install` fails, here or in the session container, the error says that the filter can be the cause and names the deny log dir.
- Steps 12 to 14: the MCP proxy, the GitHub proxy and the SSH agent filter start to serve on the listeners from step 9.
- Step 17: the session container joins the holder.

## Stop

- Stop step 2 removes the session container. After step 3, the install step container goes, then the mise volume lock is released, then the holder. Podman refuses to remove the holder while a container uses its namespace.
- The sweep removes the containers of dead sessions first, then their holders, known by the role label.
- The deny log dir stays, like the session log.

## Logging

Session log:

```
egress: list localhost:3128 git.example.com db.example.com:5432
egress: auto api.anthropic.com:443 build.example.com:22
egress: filter stillsuit-4f2a91 ready
```

- `egress: list` holds the whole list at start, in lower case, or `(empty)`. The entries stillsuit adds for its own services are not in it.
- `egress: auto` holds the automatic entries at start, and again when they change. It is `(empty)` with `auto_egress` `false`. An entry that is listed and automatic is on both lines.
- One line when the filter is ready.
- `control: add egress ENTRY...` and `control: remove egress ENTRY...` for each change, and `control: fail ... reason=...` for a refused one. A `remove egress` of an entry that is only automatic has `reason=automatic`.
- `control: fail add ssh reason=egress` for a policy write that failed after a change of `ssh` or `tfc`. It comes after the line of the change itself.
- `egress: list ...` again with the whole list after each change, or `(empty)`.
- Refused GitHub proxy tunnels are logged by the GitHub proxy, as before.

Deny log:

- The dir `~/.local/state/stillsuit/logs/<time>-<random>-egress/`, next to the session log `<time>-<random>.log` of the same run. Mode 0700. The files are owned by the developer, mode 0600.
- It holds the decision log and the own log of g0efilter, in g0efilter's format. Blocked lookups carry the name. Blocked direct connections carry the address and port.
- An unlisted name resolves to `0.0.0.0`, which is the loopback of the container, so the connection fails at once. A direct connection to a blocked address, or to a name whose address is open on another port, is dropped and the client waits for its timeout. Blocked UDP fails at once.
- It is never mounted into the session container.

## Platforms

| Topic | Linux | macOS |
| --- | --- | --- |
| Works | rootless podman 4.9 or later with pasta | rootless podman machine |
| Holder network args | the pasta args and `--add-host` of the session, plus IPv4 only and a pasta DNS forward | none |
| Host address | fixed, set by stillsuit in the pasta args | read at start: the address of `host.containers.internal` |
| Resolver of the filter | fixed, the pasta DNS forward that stillsuit sets | read at start: the first `nameserver` of the container |

The bypass tests run on Linux only. The `egress` session test runs on Linux and macOS. What no test covers is listed in [testing.md](../testing.md#egress-filter).

On macOS the read is one short run of the session image with the default network, after the image check. It reads `/etc/resolv.conf` and `/etc/hosts`. Each value must be an IPv4 address, else the start ends with exit 1. The holder then gets the same values from podman, because it runs with the same network.

## Not supported

| Case | Why | What happens |
| --- | --- | --- |
| Wildcards, regular expressions, CIDR ranges, IPv6 entries, protocol prefixes, a loopback entry without a port | Out of scope by decision. Each form makes a swap harder | The bad entry error that names the entry. Exit 1 at config load, exit 2 at `add egress` |
| An automatic entry for AWS endpoints | They differ per service and region, and the filter has no wildcards | They stay blocked until listed |
| An automatic entry for other Terraform provider hosts, package registries and module sources | stillsuit does not know them | They stay blocked until listed |
| An automatic entry for the upstream proxy | A listed entry by decision | Without its entry nothing goes through it, and the failure shows in the session, not at start |
| An automatic entry for an SSH host on a loopback, link-local, unspecified or multicast address, or `host.containers.internal` or `host.docker.internal` | Loopback and these two names are the developer's machine, the filter refuses the others | No automatic entry, see [Automatic entries](#automatic-entries) |
| Closing the Claude API or the GitLab host in a running session | It needs a "blocked by hand" state | An error, exit 2 |
| Automatic entries per service, or a flag for them | One key covers the need | An unknown key or flag is an error |
| A GitHub proxy tunnel to any other host | The proxy password is readable in the container | Refused in every session, logged by the GitHub proxy |
| Rootful podman, podman before 4.9 | Not tested. Only rootless podman was tried | Exit 1 at start |
| A server in the container on the DNS port of g0efilter | g0efilter holds that port | Bind fails with "address in use" |
| A listed name that resolves to a link-local address | g0efilter refuses link-local answers | The name stays blocked |

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| A listed upstream proxy is a way through. The filter sees only the proxy address. Anything the upstream proxy reaches stays reachable. | The upstream proxy is the gate beyond the list. It is one entry by decision. |
| An upgrade from a version without automatic entries opens hosts of configured services that were left off the list on purpose. | The release text says it. `"auto_egress": false` prevents it. |
| An SSH host that is only reached through a jump host gets a direct entry too. | stillsuit cannot see jump hosts. The developer allowed logins there. |
| The TFC hosts can sit on shared addresses, such as a CDN. More sites on those addresses open. | The same risk as for a listed name. It needs a TFC team. |
| Behind an upstream proxy the services are also open directly. | The network decides whether a direct connection works. `"auto_egress": false` leaves only the listed proxy open. |
| After a failed policy write, a service can be in the session with its host closed, or gone with its host open. | It needs a failed file write or `podman kill`. The command exits 1, `list egress` keeps the old entries, and the next `add` or `remove` of `ssh` or `tfc` repairs it. |
| An SSH or GitLab host in the local network opens there, also when a DNS answer points to it. An SSH entry with the LAN address of the developer's machine, or another name for it, opens that port on the machine. | The developer configured the host. The same risk as for a listed name. `"auto_egress": false` prevents it. |
| Everyone who does not set `["*"]` depends on g0efilter. | Safe by default is worth it. |
| `["*"]` runs no filter. The session reaches the local network, every service on the host loopback and, on cloud VMs, the metadata service. | The developer chose it. The reach comes from pasta (Linux) and gvproxy (macOS). |
| A listed name whose DNS answer points into the local network opens that address. | The resolver decides. List names you trust. |
| A listed name on a shared address, such as a CDN, opens every site on that address. A connection to an allowed host can name another site behind it. | The kernel matches addresses. |
| A failed change may still take effect. The policy file is written before the reload signal and the filter rereads it within 5 seconds, while `list egress` keeps showing the old list. | The next successful change rewrites the full policy from the list. |
| DNS query names leave the session. g0efilter forwards the query of an unlisted name to the upstream resolver, then answers with a blocked address. Code in the session can encode data in query names and reach a DNS server it controls. | g0efilter has no switch for it. The filter makes leaks harder, it is not a complete guard. See the [roadmap](../roadmap.md). |
| An unlisted name whose answer is an address that a listed entry opens gets the real answer. It connects only on the ports open there. | It matters only for shared addresses, such as a CDN. |
| `add egress` does not wait for the filter. A policy that g0efilter rejects keeps the old one in force and shows only in the filter log. | stillsuit checks each entry first. A rejection is a bug. |
| g0efilter is young and from one author. A bug in it can open egress. | Pinned by digest, behind an adapter. The holder has no secret and no mount beyond its policy and log. No agent code runs in it. |
| The holder runs with `NET_ADMIN`. | It acts only on its own network namespace. |
| Old filter images stay after a digest bump. stillsuit never removes them. | A bump is rare. `podman rmi` removes an old image. |
| The deny log also holds allowed connections, about 400 bytes each. It is kept after the session. | g0efilter rotates it at 100 MB with three old files. The log is on the developer's own machine, like the session log. |
| Traffic of stillsuit on the host is not filtered: GitHub calls, GitLab token calls, TFC token calls, MCP calls and their refresh. The image build is not filtered either. | It runs outside the boundary, to configured services only. The GitHub proxy reaches only the fixed GitHub hosts and, for [Actions downloads](github-proxy.md#actions-downloads), the host that GitHub names in the redirect. |
| If the holder dies, the session keeps running without network. | The filter fails closed. Start a new session. |

## Rejected ideas

| Idea | Why not |
| --- | --- |
| The egress proxy design: a stillsuit `CONNECT` proxy plus fixed kernel rules | Only proxy clients and ssh work. Each new protocol needs its own path. About 1250 lines. |
| Own design: kernel address rules fed by a stillsuit DNS responder | About 1200 lines of DNS and kernel code to maintain, brittle, and g0efilter already does it. |
| dnsmasq with nftset in the holder | A name also matches its subdomains, and every change needs a restart. |
| Kernel rules from names resolved on the host | Addresses drift and are shared, the log shows no names, and every change is a live rules update. |
| g0efilter in https mode | It checks only ports 80 and 443, and only the name the client sends. |
| g0efilter in dns mode | Direct addresses go around it. |
| A podman pod for the holder and the session | A pod has one user namespace. The session needs `keep-id`, the filter its own user. |
| Open egress by default, with the list as an opt-in | A session without a config would reach the local network, the host loopback and every other host. |
| Words in the list such as `claude` or `gitlab` | The developer still has to remember them. |
| Undo the service change when its policy write fails | An undo per kind, with a TFC token delete that can fail as well. |
| Refuse `add egress` of an automatic entry | Listing it is useful, it keeps the host open when the service goes. |
| An error for a host that is listed and automatic | It breaks configs that list the hosts by hand. |
| An error or a warning for SSH hosts on a loopback address | They are valid behind a jump host. |
| A start error without a config file | It would need a rule of its own. The defaults work. |
| A list that must hold the GitHub hosts | git and gh do not need them. Direct access to GitHub is a choice like any other host. |
| The g0efilter grants file for `add egress` | Names with a port only, no addresses, at most 24 hours, and a writer that must keep it fresh. |
| Copying deny lines into the session log | A follower and a format of our own. The deny log is kept anyway. |
| A separate list file | A second file format and parser. The config file has strict loading and `--config`. |
| GitHub proxy tunnels checked against the egress list | A second matcher in the proxy, and open tunnels in sessions with open egress. Only gh uses tunnels, to a few GitHub hosts. |
| Refusing all GitHub proxy tunnels | Breaks release and archive downloads through gh. |

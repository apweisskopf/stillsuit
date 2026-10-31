# SSH

The agent can use SSH to a fixed list of `user@host` pairs. It signs with the keys of the host ssh-agent. No key enters the container.

stillsuit serves a filtering agent to the container. The filter runs inside `stillsuit` on the host. It passes only allowed requests on to the host agent. It stops when `stillsuit` exits.

- The host agent is the one in `SSH_AUTH_SOCK` on the host. It can be a local agent or an agent forwarded from another machine.
- No key is created, copied or added.
- Without any SSH host configured there is no filter, no `SSH_AUTH_SOCK` and no stillsuit ssh config or known_hosts in the container.

## Allowlist

The list comes from `ssh_hosts` in the config file or from `--ssh-host` flags, see [cli.md](cli.md). Flags replace the config list.

```json
{
  "ssh_hosts": [
    "deploy@build.example.com",
    "git@git.example.com:2222"
  ]
}
```

- Each entry is `user@host` or `user@host:port`.
- The host is a real host name or an IPv4 address. `~/.ssh/config` is not copied, so host aliases from it do not work. The agent must use the name as written in the entry.
- The port only picks the known_hosts entry and the name form in the container, see [Host keys](#host-keys). The filter cannot see the port. `user@host` and `user@host:2222` allow the same thing.
- There are no wildcards. Each pair is written out.
- An entry for GitHub lets ssh reach GitHub with the developer's own key and skips the [GitHub rules](github-proxy.md#access-rules). stillsuit does not refuse it, see [overview.md](overview.md#accepted-risks).
- A jump host needs its own entry. The client in the container logs in to each hop itself, so each hop is a separate sign request.
- The host is compared without case. The user is compared exactly.

## Host keys

The filter knows hosts by their host key, not by name. The keys come from the host `~/.ssh/known_hosts`, read once at start.

Lookup:

- The name form is `host` for port 22 or no port, and `[host]:port` for any other port. This is the form ssh itself writes.
- A line counts when one of its names equals the name form, compared without case, or when a hashed name (`|1|salt|hash`) matches it.
- Names with `*`, `?` or `!` are not matched.
- `@cert-authority` lines are skipped. Hosts that only have a host certificate cannot be allowed.
- An `@revoked` line removes that key from every host.
- Any key type counts. Comments, blank lines and lines that do not parse are skipped, like ssh does.
- A host can have several keys. All of them count.

A host that offers a host certificate works when its plain key is in `~/.ssh/known_hosts`. The filter uses the key inside the certificate, see [Binds](#binds). To add the plain key, check its fingerprint and run:

```
ssh-keyscan -t ed25519 HOST >> ~/.ssh/known_hosts
```

An allowed host with no usable key is a startup error with exit code 1. The message names the entry and says to connect once on the host to add the key. A missing `~/.ssh/known_hosts` is the same error for every entry.

The key set is fixed for the session. Later changes to `~/.ssh/known_hosts` have no effect.

Two allowed hosts with the same host key count as one host for the filter. A user allowed for one name is allowed for every name with that key.

## Listener and access

podman machine on macOS cannot pass a host unix socket into the container. So the filter listens on TCP, the same way the GitHub proxy does. Linux uses the same path, so there is one transport to build and test. The Linux mapping of the host loopback already exists for the GitHub proxy, see [container.md](container.md#linux).

- Listens on `127.0.0.1` on a random port. Never on another address.
- Needs a per-session password: 32 random bytes, sent as 64 lowercase hex characters and a newline. This is the first thing on each connection.
- The password is compared in constant time.
- A wrong or missing password, or none within 10 seconds, closes the connection. Nothing is sent back. The log gets an `auth-fail` line.
- The password keeps out other host processes and other containers. Any process in the container can read it and use the filter. The allowlist is the only limit.
- After the password, the connection speaks the plain agent protocol.
- There is no limit on concurrent connections, the same as for the GitHub proxy. A container that opens many connections can use up the fd limit of the host agent, see [overview.md](overview.md#accepted-risks).

## In the container

A relay in the image turns the TCP port into a unix socket for `SSH_AUTH_SOCK`, see [image.md](image.md#the-ssh-relay).

- The socket is `/tmp/stillsuit-ssh/agent.sock`. It appears only when it accepts connections. The dir is mode 0700 and the socket mode 0600. A fixed short path stays under the unix socket path limit, whatever the home path is.
- For each client connection the relay opens one TCP connection to the filter, sends the password and then copies bytes both ways.
- `SSH_AUTH_SOCK` points to the socket. The env vars are in [container.md](container.md#environment).

stillsuit writes a session `ssh/` dir. The dir holds:

| File | Content |
| --- | --- |
| `known_hosts` | one line per allowed name form and key, unhashed, with only that name. Nothing else from the host file. |
| `config` | `Host *` with `StrictHostKeyChecking yes`, `UserKnownHostsFile /etc/stillsuit/ssh/known_hosts`, `GlobalKnownHostsFile /dev/null`, `UpdateHostKeys no` and `HashKnownHosts no` |

Files are mode 0600 in a dir with mode 0700.

Mounts, both read-only:

- the dir at `/etc/stillsuit/ssh`
- `config` at `/etc/ssh/ssh_config.d/stillsuit.conf`. The image's `/etc/ssh/ssh_config` includes that dir before its own settings, see [image.md](image.md#the-ssh-relay).

Nothing is mounted at `~/.ssh`, and the host `~/.ssh` is never mounted. ssh finds `~/.ssh` through the passwd entry, which podman writes and which can differ from `HOME`.

- ssh in the container connects only to hosts in `known_hosts`. Any other host fails at once with a host key error. There is no prompt.
- The agent can override this with `-o` options. That gains nothing. The filter checks the host key on its own, see [Binds](#binds).
- ssh connects directly. stillsuit sets no `ProxyCommand`. Behind an upstream proxy that blocks direct connections, ssh fails.

## Agent messages

The filter handles one request at a time per connection. Each client connection gets its own connection to the host agent.

| Message | Decision |
| --- | --- |
| list identities (`REQUEST_IDENTITIES`) | passed on. The answer comes back unchanged. |
| `session-bind@openssh.com` extension | checked by the filter, see [Binds](#binds) |
| sign (`SIGN_REQUEST`) | checked by the filter, see [Sign requests](#sign-requests). Flags pass unchanged. |
| add identity, add constrained identity, remove, remove all | denied |
| add or remove smartcard key | denied |
| lock, unlock | denied |
| any other extension | denied |
| any other or unknown message type | denied |

A denied request gets `SSH_AGENT_FAILURE`. It never reaches the host agent. The agent protocol has no room for a reason, so the reason goes to the session log only. A client sees what any refusing agent gives, for example:

```
sign_and_send_pubkey: signing failed for ED25519 "key comment" from agent: agent refused operation
Permission denied (publickey).
```

A message longer than 256 KiB closes the connection. This is the limit of OpenSSH's own agent. It applies to messages from the client and to replies from the host agent. For a client message the log gets a `too-long` line.

### Binds

OpenSSH 8.9 and later send `session-bind@openssh.com` after the key exchange. It holds the server host key, the session id, the server's signature over the session id and a forwarding flag.

A bind is checked in this order. The first check that fails denies it with the reason shown.

1. It parses with nothing left over, and the session id is at most 128 bytes, like OpenSSH's own agent (`parse`).
2. The signature over the session id verifies with the host key in the bind (`bind-signature`). Any signature algorithm that is valid for the key type counts. This check stops the container from claiming an allowed host key for a session with another host.
3. The host key belongs to an allowed host (`host-unknown`).
4. No earlier bind on the connection is a bind for login (`bind-after-login`). This also holds for a bind equal to an earlier one.
5. A bind equal to an earlier one, with the same session id and host key, is accepted and changes nothing. It is not passed on to the host agent.
6. No earlier bind has the same session id with another host key (`bind-conflict`).
7. The connection has fewer than 16 binds (`bind-limit`).

Host keys are compared as exact key blobs.

A host key that is a certificate counts as the plain key inside it, for every check here and for sign requests. The signature must verify with that key. That key is compared in its canonical form. No field of the certificate is checked. It grants nothing. Only `@revoked` plain keys count. An `@revoked` line that names a certificate has no effect, since no field of the certificate is checked. Proper certificate revocation comes with `@cert-authority` support. OpenSSH sends the certificate when it negotiated a certificate algorithm, even when it then falls back to the plain key in known_hosts.

An accepted bind gets `SSH_AGENT_SUCCESS`. The filter also passes it on to the host agent. The answer of the host agent does not change the reply to the client. A failure from the host agent gets an `agent-bind-fail` line. The reasons:

- Host agents without session-bind support must work. They answer the extension with a failure.
- The filter does its own check, so the answer of the host agent adds nothing to it.
- Passing the bind on still matters for keys with destination constraints on the host. The host agent refuses those on a connection without a bind.

A denied bind leaves the chain as it was.

### Sign requests

A sign request is allowed when all of these hold:

- the connection has at least one accepted bind
- the last bind is a bind for login, not a forwarding bind
- the data to sign is an SSH user auth request with nothing left over: message 50, service `ssh-connection`, method `publickey` or `publickey-hostbound-v00@openssh.com`, and the signature flag set
- the session id in the data equals the session id of the last bind
- for `publickey-hostbound-v00@openssh.com`, the host key in the data equals the host key of the last bind, as exact blobs. A certificate counts as the plain key inside it.
- the user in the data and the host of the last bind form an allowed pair

Binds for other hosts are denied, so every hop in the chain is an allowed host.

Everything else is denied. This includes a sign request on a connection without a bind, and data that is not a user auth request, such as `ssh-keygen -Y sign` and SSH commit signing for git.

The filter checks only the user and the host. The key, the algorithm and the sign flags are left to the client and the server. The filter does not choose the key. Any key the host agent holds can be used for an allowed pair. The host agent may still refuse, for example for a locked agent or a key that needs a confirmation.

### Agent forwarding and jump hosts

Agent forwarding (`ssh -A`) from the container is allowed. Every hop in the chain is checked.

- The client in the container sends a forwarding bind for the first hop on the forwarded connection.
- The ssh on that hop sends a bind for the next host, for login or for forwarding again.
- The filter checks the last bound host and the user against the allowlist. Every forwarding hop before it must be an allowed host too.
- A remote client that sends no bind is denied. The last bind is then the forwarding bind. This covers OpenSSH before 8.9 and clients that do not use session-bind at all, for example libssh or Go based clients.

A jump host (`ssh -J`) needs no forwarding. The client logs in to each hop on its own agent connection, and each login needs its own entry.

Accepted risk: root on a forwarding hop can use the forwarded agent while the connection is open. It can only get signatures for allowed pairs. See [overview.md](overview.md#accepted-risks).

## Host agent

Checked in the preflight, only when SSH hosts are set, see [cli.md](cli.md#preflight):

- `SSH_AUTH_SOCK` is unset or empty: error.
- The agent does not answer a list request within 5 seconds: error. The message names the socket path.
- The agent holds no keys: a warning only. A key can be added on the host later.

The socket path is read once at start. A new forwarded login on the host with a new path does not reach a running session.

During the session:

- The filter connects to the host agent once per client connection. If that fails, the client connection is closed and the log gets an `agent-error` line. ssh in the container then goes on without an agent.
- If the host agent closes the connection or sends a reply that does not parse, the client connection is closed.
- There is no timeout on a host agent answer. The host agent may wait for a confirmation.
- Idle connections are kept. A forwarded agent connection can stay open for a long time.

## Logging

One line per request goes to the session log, see [session.md](session.md#logs). It holds the decision, the message kind and the reason. Keys show as SHA256 fingerprints. A bind with a host certificate shows the plain key inside it. Sign data, signatures, session ids and the password are never logged.

The user name in a sign line comes from container data. It is written in double quotes when it has a character outside letters, digits, `.`, `_` and `-`. Inside the quotes, `"`, `\`, bytes outside printable ASCII and spaces are written as `\xNN`. The raw name is cut to 64 bytes first, then escaped. A cut name gets `...` right after it. An empty user shows as `""`.

The container can fill the log with requests. This is accepted, the same as for the GitHub proxy log.

```
sshagent: host build.example.com keys=2
sshagent: allow list
sshagent: allow bind build.example.com fwd=no key=SHA256:...
sshagent: deny bind key=SHA256:... reason=host-unknown
sshagent: allow sign deploy@build.example.com key=SHA256:...
sshagent: allow sign git@[git.example.com]:2222 key=SHA256:...
sshagent: deny sign root@build.example.com key=SHA256:... reason=user-not-allowed
sshagent: deny sign build.example.com key=SHA256:... reason=not-userauth
sshagent: deny add-identity reason=message
sshagent: deny message reason=too-long
```

The `host` lines come once at start, one per allowed host with the number of keys found. A sign or bind line names the first allowed host, in config order, that has that host key. A sign line names the host whenever the connection has a bind, also when it is denied. A sign through forwarding hops adds `via=<hop>,<hop>`.

Reasons:

| Reason | Cause |
| --- | --- |
| `message` | the message type is not in the allowed list |
| `too-long` | a client message is longer than 256 KiB |
| `parse` | the message does not parse |
| `bind-signature` | the bind signature does not verify |
| `host-unknown` | the host key of a bind belongs to no allowed host |
| `bind-limit` | the connection already has 16 binds |
| `bind-after-login` | a bind after a bind for login |
| `bind-conflict` | a known session id with another host key |
| `no-bind` | a sign request on a connection without a bind |
| `forwarding-hop` | a sign request whose last bind is a forwarding bind |
| `not-userauth` | the data to sign is not a user auth request, for example a wrong message number, service or method, a missing signature flag, or data left over |
| `session-mismatch` | the session id or the host key in the data differs from the last bind |
| `user-not-allowed` | the user and the host do not form an allowed pair |

Other line kinds: `auth-fail`, `agent-error` and `agent-bind-fail`.

## Out of scope

- trust through host certificates (`@cert-authority`)
- IPv6 address literals as host
- SSH signatures that are not a login, such as git commit signing
- adding keys from the container

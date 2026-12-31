# SSH

The agent can use SSH to a list of `user@host` pairs. The developer can change the list of a running session, see [Changes during a session](#changes-during-a-session). It signs with the keys of the host ssh-agent. No key enters the container.

stillsuit serves a filtering agent to the container. The filter runs inside `stillsuit` on the host. It passes only allowed requests on to the host agent. It stops when `stillsuit` exits.

- The host agent is the one in `SSH_AUTH_SOCK` on the host. It can be a local agent or an agent forwarded from another machine.
- No key is created, copied or added.
- Every session starts the filter, the relay, the env vars and the mounts, also without any SSH host. The allowlist is then empty, and the filter denies every request, also the list of keys. ssh in the container refuses unknown hosts by default. The filter is the real limit. A login with a password and `-o` options that override the host key check stays possible. All of this is set up in every session because the env of a running container cannot change. Without it, `add ssh` could only work in sessions that started with SSH hosts.

## Allowlist

The list comes from `ssh_hosts` in the config file or from `--ssh-host` flags, see [cli.md](cli.md). Flags replace the config list. `stillsuit add ssh` and `remove ssh` change it during the session. Added entries go to the end of the list. List order is the order of the live list.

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

The filter knows hosts by their host key, not by name. The keys come from the known_hosts files that ssh uses on the host, read once at start, see [Known hosts files](#known-hosts-files). Two kinds of lines count:

- A plain line holds a host key of the hosts it names.
- An `@cert-authority` line holds a CA key. A host certificate signed by that CA counts for the hosts the line names, when the certificate is valid for the host, see [Host certificates](#host-certificates).

The name form is `host` for port 22 or no port, and `[host]:port` for any other port. This is the form ssh itself writes. Only the name forms of allowed hosts are looked up.

Plain lines:

- A line counts when one of its names equals the name form, compared without case, or when the whole name field is one hashed name (`|1|salt|hash`) that matches it. A hashed name is the hash of the name form in lowercase.
- Names without `!` that contain `*` or `?` are not matched. Full OpenSSH matching would widen trust.
- A name without `!` that is not a hashed name and contains `|` is not matched.
- A name with a leading `!` is negated, like on `@cert-authority` lines. A line where a negated name matches does not count, whatever else matches. A negated name is matched as a pattern with `*` and `?`, so it can only rule a line out. Other names with `!` are not matched.
- When the name field starts with `|`, the whole field is one hashed name. A field that mixes a hashed name with other names never matches. When the field does not start with `|`, a hashed name never matches, like OpenSSH.
- A line whose key is a certificate is skipped.

`@cert-authority` lines match names like OpenSSH:

- Each name is a pattern. `*` matches any run of characters, `?` matches one character. Patterns are compared without case.
- A pattern is matched against the whole name form. `*` matches every name form, also `[host]:2222`. `*.example.com` matches `build.example.com` but not `[build.example.com]:2222`. That needs `[*.example.com]:2222` or `[*.example.com]:*`.
- A pattern with a leading `!` is negated. A line where a negated pattern matches does not count, whatever else matches. A line needs at least one matching pattern without `!`.
- When the name field starts with `|`, the whole field is one hashed name. It matches the same way as on plain lines. A field that mixes a hashed name with other names never matches.
- When the field does not start with `|`, a hashed name is a pattern. It never matches, also with a leading `!`.
- A CA line for `*` makes the CA trusted for every allowed host, and only for those.
- A line whose key is itself a certificate is skipped.

Revocation:

- An `@revoked` line revokes its key for every host. The names on the line do not matter.
- An `@revoked` line that holds a certificate revokes the plain key inside it, like OpenSSH.
- A revoked key is neither a host key nor a CA key of any host.
- A host certificate is revoked when its plain key or its CA key is revoked.

For all lines:

- Case is folded for ASCII letters only, like OpenSSH.
- Any key type that x/crypto supports counts. DSA is not supported, like in recent OpenSSH releases. Comments, blank lines, unknown markers and lines that do not parse are skipped, like ssh does.
- A host can have several keys and several CA keys. All of them count.

A host that offers a host certificate works in two ways:

- An `@cert-authority` line names the host and holds the CA key that signed the certificate. For example `@cert-authority *.example.com ssh-ed25519 AAAA...`.
- The plain key inside the certificate is in a known_hosts file. The filter then uses that key, see [Host certificates](#host-certificates). To add the plain key, check its fingerprint and run:

```
ssh-keyscan -t ed25519 HOST >> ~/.ssh/known_hosts
```

An allowed host with no usable key and no usable CA key is a startup error with exit code 1, see [Known hosts files](#known-hosts-files).

The keys and the CA keys of an entry are fixed from the time the entry is added, at start or later. The revoked keys only grow, see [Changes during a session](#changes-during-a-session).

Two allowed hosts with the same host key count as one host for the filter. A user allowed for one name is allowed for every name with that key. A host certificate that is valid for several allowed hosts through a CA follows a stricter rule, see [Host certificates](#host-certificates).

### Known hosts files

The filter reads the same known_hosts files as ssh on the host. stillsuit asks `ssh -G` which files those are, once for each allowed entry, at start:

```
ssh -G -l USER -p PORT -- HOST
```

- USER, HOST and PORT come from the entry. PORT is 22 when the entry has none. So `Host` and `Match user` blocks and the `%r`, `%h` and `%p` tokens resolve as for a login to that entry.
- `ssh -G` runs in the home dir, not in the project dir.
- `ssh -G` reads the host ssh config the usual way: `~/.ssh/config` and the system config, with `Include` and `Match`. A `Match exec` command runs, as it does for a login on the host.
- The entries run `ssh -G` in parallel. Each call has its own timeout of 10 seconds.
- Output on stderr is ignored when `ssh -G` exits with 0.
- Only two values of the output count: `userknownhostsfile` and `globalknownhostsfile`. Other options, such as `HostName`, `HostKeyAlias`, `Port` or `CheckHostIP`, do not change the lookup name. The lookup name is always the name form of the entry.
- A `HostName` in the config can still change a file path through `%h`, the same as for the host ssh.
- Without a setting in the config, OpenSSH resolves `~/.ssh/known_hosts ~/.ssh/known_hosts2` for the user files and `/etc/ssh/ssh_known_hosts /etc/ssh/ssh_known_hosts2` for the global files.

Paths:

- Each value can name several files. stillsuit splits it at spaces. A path with a space is not supported, it reads as two paths.
- `none` means no file for that option.
- `ssh -G` prints the user files with `~` and the `%` tokens expanded. It prints the global files as written in the config. stillsuit expands a leading `~/` in a global file to the home dir. It takes `%` and `$` literally.
- A user file or a global file whose path is still not absolute is a startup error that names the entry and the path. A relative path would resolve against the dir stillsuit runs in.
- With host OpenSSH before 8.4, `%` tokens in `UserKnownHostsFile` stay unexpanded, so such a path hits the not-absolute error.
- A path that lies inside a dir the container can write, with symlinks resolved, is a startup error that names the entry and the path. These dirs are the project dir, every added dir and `~/.claude/projects/<this project>/` on the host, see [container.md](container.md#mounts). A `ro` added dir counts too, because a `rw` dir can lie inside it.
- stillsuit follows each symlink on the way, also one whose target does not exist yet, and checks every place it passes. A target that does not exist could be created later from a writable dir.

How the files combine:

- Each path is read once at start, also when several entries name it.
- An entry gets the host keys and CA keys of all files read for it together. A key found in several files counts once.
- A file read only for another entry gives no keys to this entry.
- The `@revoked` keys of every file read, for any entry, apply to every allowed host. A revoked key never counts as a host key or a CA key, wherever it was found.
- A missing file is skipped, like ssh does.
- A path that exists but is not a regular file is a startup error that names the file. `/dev/null` is allowed and reads as empty.
- A file that exists but cannot be read is a startup error that names the file. It could hold `@revoked` lines.

The files are read at start for the entries of the start, and at `add ssh` for the new entries. Later changes to them or to the ssh config have no effect on entries that are already allowed.

Startup errors, all in the preflight with exit code 1, see [cli.md](cli.md#preflight):

- `ssh` is not on `PATH`. One line for all entries.
- `ssh -G` exits with an error. One line per entry, with the last line of its error output.
- `ssh -G` does not finish within 10 seconds. One line per entry.
- `ssh -G` exits, but a child such as a `Match exec` command keeps its output open. One line per entry.
- A path is not absolute. One line per entry and path.
- A path lies inside the project dir, an added dir of any mode or `~/.claude/projects/<this project>/` on the host. One line per entry and path.
- A path cannot be checked, for example a symlink loop, a part that is not a dir, or a dir that cannot be read. One line per entry and path.
- A path exists but is not a regular file, other than `/dev/null`. One line per file.
- A file exists but cannot be read. One line per file.
- The output of `ssh -G` lacks `userknownhostsfile` or `globalknownhostsfile`. One line per entry.
- An entry has no usable key and no usable CA key in its files. One line per entry. The line names the entry and every file read for it, user files first, then global files, in the order `ssh -G` prints them. A missing file is marked `(missing)`. The line says to connect once on the host to add the key.
- Both values of an entry are `none`. One line per entry that says no known_hosts file is set.

```
ssh host deploy@build.example.com: no usable host key or CA key in /home/user/.ssh/known_hosts (missing), /home/user/.ssh/known_hosts2 (missing), /etc/ssh/ssh_known_hosts, /etc/ssh/ssh_known_hosts2 (missing). Connect once on the host to add it
```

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
| `known_hosts` | one line per allowed name form and key, unhashed, with only that name. One `@cert-authority` line per allowed name form and CA key, in the same way. Every `@revoked` line that parses, from every host file read, as `@revoked *` and the public key only. Nothing else from the host files. |
| `config` | `Host *` with `StrictHostKeyChecking yes`, `UserKnownHostsFile /etc/stillsuit/ssh/known_hosts`, `GlobalKnownHostsFile /dev/null`, `UpdateHostKeys no` and `HashKnownHosts no` |

Files are mode 0600 in a dir with mode 0700.

Mounts, both read-only:

- the dir at `/etc/stillsuit/ssh`
- `config` at `/etc/ssh/ssh_config.d/stillsuit.conf`. The image's `/etc/ssh/ssh_config` includes that dir before its own settings, see [image.md](image.md#the-ssh-relay).

Nothing is mounted at `~/.ssh`, and the host `~/.ssh` is never mounted. ssh finds `~/.ssh` through the passwd entry, which podman writes and which can differ from `HOME`.

- ssh in the container connects only to hosts in `known_hosts`. Any other host fails at once with a host key error. There is no prompt.
- The agent can override this with `-o` options. That gains no key login. The filter checks the host key on its own, see [Binds](#binds).
- ssh in the container refuses a revoked key or certificate with a host key error, before it asks the agent.
- ssh in the container checks a host certificate on its own too. Its checks can differ from the filter's, for example in an older OpenSSH. A certificate that ssh accepts and the filter denies ends in a failed login, with the reason in the session log.
- ssh connects directly. stillsuit sets no `ProxyCommand`. Behind an upstream proxy that blocks direct connections, ssh fails.
- The egress filter opens the host and port of each SSH entry on its own, also of one added with `add ssh`. It does not for loopback and similar hosts, or with `auto_egress` `false`, see [egress.md](egress.md#automatic-entries).

## Agent messages

The filter handles one request at a time per connection. Each client connection gets its own connection to the host agent.

| Message | Decision |
| --- | --- |
| list identities (`REQUEST_IDENTITIES`) | passed on. The answer comes back unchanged. Denied while the allowlist is empty. |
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
3. The host key belongs to at least one allowed host (`host-unknown`). For a host certificate see [Host certificates](#host-certificates), which adds the reasons `cert-revoked` and `cert-invalid`.
4. No earlier bind on the connection is a bind for login (`bind-after-login`). This also holds for a bind equal to an earlier one.
5. A bind equal to an earlier one, with the same session id and host key, is accepted and changes nothing. It is not passed on to the host agent. The allowed hosts of the earlier bind stay, with their key hosts and CA hosts, see [Host certificates](#host-certificates). This holds even when a certificate in the new bind is valid for other hosts.
6. No earlier bind has the same session id with another host key (`bind-conflict`).
7. The connection has fewer than 16 binds (`bind-limit`).

Host keys are compared as exact key blobs. A host key that is a certificate counts as the plain key inside it for these comparisons: equal binds, `bind-conflict` and the host key in sign data. The signature must verify with that plain key. That key is compared in its canonical form.

An accepted bind gets `SSH_AGENT_SUCCESS`. The filter also passes it on to the host agent. The answer of the host agent does not change the reply to the client. A failure from the host agent gets an `agent-bind-fail` line. The reasons:

- Host agents without session-bind support must work. They answer the extension with a failure.
- The filter does its own check, so the answer of the host agent adds nothing to it.
- Passing the bind on still matters for keys with destination constraints on the host. The host agent refuses those on a connection without a bind.

A denied bind leaves the chain as it was.

### Host certificates

OpenSSH sends a host certificate in the bind when it negotiated a certificate algorithm. It does so even when it then falls back to the plain key in known_hosts.

A bind with a host certificate belongs to these allowed hosts:

- every allowed host that has the plain key inside the certificate. The certificate must parse, see below. No other field of the certificate is checked for these. OpenSSH does the same: when no CA matches or the certificate fails a check, it falls back to the plain key. A certificate that does not parse fails before that, in OpenSSH too.
- every allowed host that has the CA key of the certificate, when the certificate is valid for that host

A revoked certificate is always denied with `cert-revoked`, even when its plain key is listed for a host. This also holds when no allowed host has its plain key or its CA key. OpenSSH does not fall back to the plain key for a revoked certificate either.

A certificate is valid for an allowed host when all of these hold. They are checked in this order. The name in brackets is the `check` shown in the log.

1. It is a host certificate, not a user certificate (`type`).
2. The CA signature algorithm is one of `ssh-ed25519`, `ecdsa-sha2-nistp256`, `ecdsa-sha2-nistp384`, `ecdsa-sha2-nistp521`, `sk-ssh-ed25519@openssh.com`, `sk-ecdsa-sha2-nistp256@openssh.com`, `ssh-mldsa44-ed25519`, `rsa-sha2-512` or `rsa-sha2-256` (`ca-algorithm`). This is the OpenSSH default for `CASignatureAlgorithms` without `webauthn-sk-ecdsa-sha2-nistp256@openssh.com`. x/crypto does not support that one, so the filter denies it. A real signature of this kind already fails to parse, see the table below. `ssh-rsa` with SHA-1 is not in the default.
3. An RSA CA key has at least 1024 bits (`ca-key`), like OpenSSH.
4. The CA signature verifies with the CA key (`ca-signature`). For a security key CA the user presence flag is not required, like OpenSSH.
5. The host clock at bind time is at or after valid after (`not-yet-valid`) and before valid before (`expired`). A valid before with all bits set means forever. Any other valid before of 2^63 or more counts as expired.
6. The certificate has at least one principal (`no-principals`). Older OpenSSH releases accept a host certificate without principals for any host. Recent releases deny it, and so does the filter.
7. A principal matches the host of the entry in lowercase (`principal`). A principal is a pattern with `*` and `?`, like in OpenSSH. It is compared with case. The port plays no part. A principal `*` matches every host.
8. The certificate has no critical options (`critical-option`). Extensions are ignored.

A certificate with more than 256 principals does not parse (`parse`), like in OpenSSH.

A certificate that is valid for no allowed host, and whose plain key no allowed host has, is denied:

- with `cert-invalid` when an allowed host has its CA key. The log shows the first failed check for the first such host in list order.
- with `host-unknown` otherwise

The certificate is checked once, when the bind arrives. An accepted bind stays accepted on its connection after the certificate expires. OpenSSH also checks only at key exchange.

A bind with a host certificate can belong to several allowed hosts, for example with several principals or a wildcard principal. The allowed hosts of every bind with a host certificate form two groups. A host can be in both.

- key hosts: allowed hosts that have the plain key inside the certificate
- CA hosts: allowed hosts the certificate is valid for through a CA key

A sign request on any bind with a host certificate is allowed when one of these holds:

- The user is allowed on at least one key host. Key hosts count as one host, like two hosts with the same host key.
- There is at least one CA host, and the user is allowed on every CA host.

Otherwise it is denied. The reason is `user-not-on-all-hosts` when the user is allowed on some CA hosts but not on all. The log then names the CA hosts where the user is missing. In all other cases the reason is `user-not-allowed`.

A server that holds the certificate can claim to be any host the certificate is valid for. Without this rule, a user allowed on one of those hosts could log in to all of them. To fix a `user-not-on-all-hosts` deny, do one of these:

- allow the user on the missing hosts too
- narrow the principals of the certificate to the hosts the user is allowed on
- narrow the name patterns of the `@cert-authority` line, so the missing hosts no longer match
- add the plain key inside the certificate to a known_hosts file of the host. The host then is a key host.

Accepted risk: the CA path is stricter than the plain key path. Take one machine under two allowed names, with a different user on each. Through the CA path, a login to either name is denied. With the plain key in a known_hosts file, both are allowed. See [overview.md](overview.md#accepted-risks).

Accepted risk: the container picks the certificate it binds. The bind signature covers only the plain key, and the filter cannot see which certificate the server sent. So the container can bind another certificate for the same host key, issued by a trusted CA for other allowed hosts. This changes the CA hosts of the bind. See [overview.md](overview.md#accepted-risks).

The filter follows OpenSSH where the Go library `golang.org/x/crypto/ssh` differs:

| Point | OpenSSH | x/crypto | Filter |
| --- | --- | --- | --- |
| `@cert-authority` patterns | compared without case | compared with case | OpenSSH |
| patterns and ports | pattern matched against the whole name form | port split off and compared exactly, so `*` covers port 22 only | OpenSSH |
| hashed names | hash of the name in lowercase | hash of the name as given | OpenSSH |
| a line that does not parse | skipped | skipped, but a file with no valid line fails | OpenSSH |
| certificate that parses but fails a check or has no matching CA | falls back to the plain key | denied | OpenSSH |
| CA signature with `ssh-rsa` (SHA-1) | denied by default | accepted | OpenSSH |
| CA signature with `webauthn-sk-ecdsa-sha2-nistp256@openssh.com` | accepted by default | not supported | denied |
| certificate with such a CA signature, or with a DSA CA key | falls back to the plain key | the certificate does not parse | denied with `parse`, no plain key fallback |
| RSA CA key under 1024 bits | denied | denied, Go `crypto/rsa` refuses the key | both |
| more than 256 principals | denied | accepted | OpenSSH |
| wildcard principals | patterns | exact match | OpenSSH |
| no principals | denied in recent releases | denied | denied |
| valid before from 2^63, not forever | valid | expired | x/crypto |
| `@revoked` names | apply to matching hosts only | ignored, the key is revoked for every host | x/crypto |

### Sign requests

A sign request is allowed when all of these hold:

- the connection has at least one accepted bind
- the last bind is a bind for login, not a forwarding bind
- the data to sign is an SSH user auth request with nothing left over: message 50, service `ssh-connection`, method `publickey` or `publickey-hostbound-v00@openssh.com`, and the signature flag set
- the session id in the data equals the session id of the last bind
- for `publickey-hostbound-v00@openssh.com`, the host key in the data equals the host key of the last bind, as exact blobs. A certificate counts as the plain key inside it.
- the user in the data and an allowed host of the last bind form an allowed pair. The allowed hosts of a bind are those its host key belongs to, see [Binds](#binds). A bind that belongs to several hosts through a CA needs the user on all of them, see [Host certificates](#host-certificates).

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

Checked in the preflight, only when SSH hosts are set at start, see [cli.md](cli.md#preflight), and again at each `add ssh`:

- `SSH_AUTH_SOCK` is unset or empty: error.
- The agent does not answer a list request within 5 seconds: error. The message names the socket path.
- The agent holds no keys: a warning only. A key can be added on the host later.

The socket path is read once at start, also without SSH hosts. A new forwarded login on the host with a new path does not reach a running session. `add ssh` uses the path from the start, not the one of the command. If it was unset at start, `add ssh` fails.

During the session:

- The filter connects to the host agent lazily, on the first request the allowlist lets pass. It keeps that connection for the rest of the client connection. If the connect fails, the client connection is closed and the log gets an `agent-error` line. ssh in the container then goes on without an agent.
- If the host agent closes the connection or sends a reply that does not parse, the client connection is closed.
- There is no timeout on a host agent answer. The host agent may wait for a confirmation.
- Idle connections are kept. A forwarded agent connection can stay open for a long time.

## Logging

One line per request goes to the session log, see [session.md](session.md#logs). It holds the decision, the message kind and the reason. Keys show as SHA256 fingerprints. A bind with a host certificate shows the plain key inside it as `key`. It shows the CA key as `ca` only when the bind is accepted through that CA. No other field of a certificate is logged. Sign data, signatures, session ids and the password are never logged.

The user name in a sign line comes from container data. It is written in double quotes when it has a character outside letters, digits, `.`, `_` and `-`. Inside the quotes, `"`, `\`, bytes outside printable ASCII and spaces are written as `\xNN`. The raw name is cut to 64 bytes first, then escaped. A cut name gets `...` right after it. An empty user shows as `""`.

The container can fill the log with requests. This is accepted, the same as for the GitHub proxy log.

```
sshagent: host build.example.com keys=2 cas=1
sshagent: allow list
sshagent: deny list reason=no-hosts
sshagent: allow bind build.example.com fwd=no key=SHA256:...
sshagent: deny bind key=SHA256:... reason=host-unknown
sshagent: allow bind build.example.com fwd=no key=SHA256:... ca=SHA256:...
sshagent: deny bind key=SHA256:... reason=cert-invalid check=expired
sshagent: deny bind key=SHA256:... reason=cert-revoked
sshagent: allow sign deploy@build.example.com key=SHA256:...
sshagent: allow sign git@[git.example.com]:2222 key=SHA256:...
sshagent: deny sign root@build.example.com key=SHA256:... reason=user-not-allowed
sshagent: deny sign deploy@build.example.com key=SHA256:... reason=user-not-on-all-hosts missing=test.example.com,web.example.com
sshagent: deny sign build.example.com key=SHA256:... reason=not-userauth
sshagent: deny add-identity reason=message
sshagent: deny message reason=too-long
```

The `host` lines come at start and at each `add ssh`, one per new allowed host with the number of keys and CA keys found. Changes get `control:` lines, see [control.md](control.md#logging). A sign or bind line names the first allowed host, in list order, that the bind belongs to. A `cert-invalid` line adds `check=<check>`, see [Host certificates](#host-certificates). A `user-not-on-all-hosts` line adds `missing=<host>,<host>`, the CA hosts where the user is not allowed, in list order. A sign line names the host whenever the connection has a bind, also when it is denied. A sign through forwarding hops adds `via=<hop>,<hop>`.

Reasons:

| Reason | Cause |
| --- | --- |
| `message` | the message type is not in the allowed list |
| `too-long` | a client message is longer than 256 KiB |
| `parse` | the message does not parse |
| `no-hosts` | a list request while the allowlist is empty |
| `bind-signature` | the bind signature does not verify |
| `host-unknown` | the host key of a bind belongs to no allowed host |
| `cert-revoked` | the host certificate of a bind, its plain key or its CA key is in an `@revoked` line |
| `cert-invalid` | the host certificate of a bind is signed by the CA of an allowed host, fails a check and its plain key is not listed |
| `bind-limit` | the connection already has 16 binds |
| `bind-after-login` | a bind after a bind for login |
| `bind-conflict` | a known session id with another host key |
| `no-bind` | a sign request on a connection without a bind |
| `forwarding-hop` | a sign request whose last bind is a forwarding bind |
| `not-userauth` | the data to sign is not a user auth request, for example a wrong message number, service or method, a missing signature flag, or data left over |
| `session-mismatch` | the session id or the host key in the data differs from the last bind |
| `user-not-allowed` | the user and the host do not form an allowed pair |
| `user-not-on-all-hosts` | the bind belongs to several hosts through a CA, and the user is allowed on some of them but not on all, and on no key host |

A sign request whose last bind or a forwarding hop belongs to no allowed host after a remove is denied with `host-unknown`.

Other line kinds: `auth-fail`, `agent-error` and `agent-bind-fail`.

## Changes during a session

`stillsuit add ssh`, `remove ssh` and `list ssh` change and show the allowlist of a running session, see [control.md](control.md#ssh).

- A new entry goes through the same checks as an entry at start: `ssh -G`, the known_hosts paths and files, and a usable key. A failed check changes nothing.
- The keys and CA keys of a new entry come from the files read for it at the add. Other entries keep their keys.
- `@revoked` keys of every file read at an add apply to every allowed host from then on. A remove never drops a revoked key.
- The filter checks every bind and sign request against the allowlist as it is when the request arrives. A bind accepted before a remove counts only for hosts that are still allowed. The CA host rule uses the current list too.
- The session `ssh/known_hosts` is rewritten in place for each change. The mounted dir shows the change at once. A connection during the rewrite can fail with a host key error. A retry works. This is accepted.
- A remove does not close an open ssh connection. ssh connection sharing (`ControlMaster`) can open new sessions over it without a new signature. Changes on the remote host stay, for example a new key in `authorized_keys`. These are accepted risks.
- With no SSH host at start, a relay that did not start only gave a warning, see [container.md](container.md#command). A later `add ssh` then changes the allowlist, but the relay is not started again, so every login with a key fails. Nothing more is exposed. stillsuit on the host cannot see the failure, so `add ssh` does not warn. Start a new session to use SSH.
- The egress entries of the hosts follow each change, see [egress.md](egress.md#changes-of-ssh-and-tfc).
- Nothing is written back to the config file.

## Out of scope

- revocation lists (KRL) as with `RevokedHostKeys`
- keys from a command as with `KnownHostsCommand`
- IPv6 address literals as host
- SSH signatures that are not a login, such as git commit signing
- adding keys from the container

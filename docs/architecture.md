# Architecture

stillsuit is one Go binary. It runs on the host, starts a rootless podman container and serves that container. The spec files in [spec/](spec/overview.md) hold the rules per part. This page shows the whole and how the parts work together.

## Components

The parts below are packages inside the `stillsuit` binary. All of them run on the host, except the SSH relay, the tools in the last row and, on macOS, the dir mount helper.

| Component | What it does | Runs on |
| --- | --- | --- |
| GitHub proxy | Holds the GitHub token. Checks each GitHub request against the rules and adds the token to the ones a rule allows. Sends a clone or fetch without a rule on without the token. See [github-proxy.md](spec/github-proxy.md). | host |
| GitLab token | With a `gitlab` section: reads the host token from `glab`, turns the rules, placeholder rules for the current repo included, into project ids, mints the session token, swaps it for a new one when the rules change during the session, revokes it at exit and revokes leftovers of dead sessions. Writes the session token into the session dir for git and `glab` in the container, and sets `STILLSUIT_GITLAB_HOST`. With a context root it also sets `STILLSUIT_GITLAB_ROOT`. GitLab enforces the scope, there is no GitLab proxy. See [gitlab.md](spec/gitlab.md). | host |
| SSH agent filter | Serves a filtered ssh-agent to the container over TCP. Checks binds and sign requests against the `user@host` allowlist and passes allowed ones to the host agent. See [ssh.md](spec/ssh.md). | host |
| CA | Creates and loads the stillsuit CA. Issues short-lived leaf certificates for the proxy. The private key stays on the host. | host |
| Image build | Builds the image from an embedded Containerfile. Bakes in the stillsuit CA, the optional upstream proxy CA, the `gh` wrapper and the `glab` wrapper. Installs `glab` from its release `.deb` with a checksum check. See [image.md](spec/image.md). | host (podman build) |
| Claude dir prep | Builds the Claude config the container sees: read-only mounts of shared config, a generated `claude.json` and managed settings. See [container.md](spec/container.md). | host |
| MCP login | `stillsuit login mcp NAME`. Discovers the authorization server of a remote MCP server, checks its metadata, registers a new client, opens the browser and waits for the code on a loopback callback or as a pasted URL. Exchanges the code and writes the token file. See [mcp.md](spec/mcp.md#login). | host |
| MCP tokens | Reads and writes the token file of each remote MCP server, takes its refresh lock and refreshes the access token. Builds the HTTP client for the server and its authorization server. See [mcp.md](spec/mcp.md). | host |
| MCP proxy | One reverse proxy per session for every offered remote MCP server. Checks the session key, adds the access token and streams each request to the server. Never passes a 401, a redirect or an auth challenge to the container. See [mcp.md](spec/mcp.md#mcp-proxy). | host |
| Claude token | Gets the dedicated Claude Code token from a file. Creates it with `claude setup-token` on the first run. See [credentials.md](spec/credentials.md). | host |
| AWS credential writer | Exports role credentials for the chosen profiles and writes them into the session dir. See [credentials.md](spec/credentials.md). | host |
| Container run | Builds the podman arguments from the ordered mount list of the project dir and the added dirs (planned by `internal/app`, `ro` dirs as plain `ro` binds) and the merged mounts, env and claude args, and runs the container. See [container.md](spec/container.md). | host starts it, `claude` runs in the container |
| Egress filter | In every session, except with the `egress` list `["*"]`: runs g0efilter in a holder container per session, writes its policy, waits for its health check and reloads it with `SIGHUP` after a change. The session container and the install step join its network namespace. g0efilter owns the kernel rules, DNS, the matching and the decision log. See [egress.md](spec/egress.md). | host starts it, g0efilter runs in the holder |
| Control channel | Serves `control.sock` in the session dir. The stillsuit commands on the host use it to change a running session. Checks the uid of each peer and answers one request at a time. Writes the session record `session.json`. See [control.md](spec/control.md). | host |
| Dir mount helper | Attaches and detaches added dirs in the running container, for `stillsuit add dir` and `remove dir`. Runs under `podman unshare`, clones the host dir there and attaches it in the mount namespace of the container. Pure Go. On Linux it is the stillsuit binary itself. On macOS it is a Linux build embedded in the binary and copied into the podman machine. Rootless podman only. See [container.md](spec/container.md#dirs-in-a-running-session). | host on Linux, the podman machine on macOS |
| Session | Owns the session dir, the lock, the log and the sweep of dead sessions. Defines the types that all parts share. See [session.md](spec/session.md). | host |
| SSH relay | Turns the TCP port of the agent filter into the unix socket in `SSH_AUTH_SOCK`. Runs in every session, also with no SSH host. See [image.md](spec/image.md#the-ssh-relay). | container |
| Claude Code, git, gh, aws | The agent and its tools. They see only the mounts, the env and the proxy. | container |

## Main flows

### A git or gh request

The container never holds the GitHub token. It sends traffic to the proxy, and the proxy adds the real token after the rules allow the request. The rules start as the `github` section of the config and change with `stillsuit add github` and `remove github`. Placeholder rules name the current repo. Their sets are fixed at start. Each request is checked against the rules as they are when it arrives. A clone or fetch of a repo with no rule goes out without the token, so it works for public repos. Every other request with no rule is denied.

```
container                      GitHub proxy (host)                 GitHub
---------                      -------------------                 ------
git / gh
 placeholder token (gh only)
 CONNECT github.com:443 ---->  check password
 (with proxy password)         github.com, api.github.com
                               or uploads.github.com?
                                 yes: end TLS with a leaf
                                      from the stillsuit CA
 <---- TLS (stillsuit CA) ---->
 GET /owner/repo/info/refs --> check the rules: host,
                               method, path, query, body,
                               then the first repo rule
                               that matches and its
                               permission
                                 deny:  403 to the container
                                 allow: drop client auth,
                                        add the real token ------>  real TLS,
                                                                    verified
                                 clone or fetch, no rule:
                                        drop client auth,
                                        add no token ------------>  public repo?
 <---------------------------  stream the response <-------------
```

- git reaches the proxy through a per-URL `http.proxy` setting. SSH remotes are rewritten to HTTPS.
- The `gh` wrapper in the image sets `HTTPS_PROXY` for `gh` only and a dummy `GH_TOKEN`.
- The `glab` wrapper in the image sets `GITLAB_TOKEN` from the session token file for `glab` only. It also sets `GITLAB_SUBFOLDER` from `STILLSUIT_GITLAB_ROOT` when that is set. There is no GitLab proxy, see [gitlab.md](spec/gitlab.md#glab).
- A GraphQL query is tied to a repo by each root field. For node ids the proxy asks GitHub for their repos in one call before it decides, see [github-proxy.md](spec/github-proxy.md).
- `codeload.github.com:443` and `release-assets.githubusercontent.com:443` get a plain TCP tunnel. There is no TLS termination and no token. Any other `CONNECT` target is refused. The fixed host list lives in `internal/ghproxy/rules`.
- GitHub answers Actions log and artifact downloads with a redirect to a signed URL on another host. The proxy fetches that URL itself, without the token, and streams the answer in place of the redirect. See [github-proxy.md](spec/github-proxy.md#actions-downloads).

### A write

Writes take the same path. They need a repo rule with `write`.

- git push: the proxy reads the ref commands at the start of the receive-pack body. It refuses ref deletes, moved tags and refs outside branches and tags, then streams the pack. A force push of a branch cannot be detected and passes.
- Release: `gh release create` creates the release on `api.github.com` and uploads assets to `uploads.github.com`.
- GraphQL mutation: the body names a node id, not a repo. The proxy asks GitHub which repo the node belongs to, then checks the rule for that repo. It caches the answer only for Repository and PullRequest ids.

See [github-proxy.md](spec/github-proxy.md#write-rules) for the full list.

### An SSH login

The private key stays in the host agent. The filter knows the target by its host key, or by the CA key that signed its host certificate. Both come from the known_hosts files that `ssh -G` resolves on the host for each allowed entry, at start or at `add ssh`. The filter checks each request against the list as it is when the request arrives.

```
container                       agent filter (host)              host ssh-agent
---------                       -------------------              --------------
ssh user@host
 key exchange with the host
 agent socket --> SSH relay
   TCP + password ----------->  check password
 session-bind --------------->  verify the host signature,
                                host key or CA allowed?  ------>  bind passed on
 sign request --------------->  user auth for this session,
                                user@host allowed?
                                  deny:  failure to the client
                                  allow: ---------------------->  signs
 <----------------------------  signature <----------------------
```

- With `ssh -A`, each hop is a forwarding bind and must be an allowed host. The last bind names the login target.
- Other agent messages, such as adding or removing keys, are denied and never reach the host agent.

### Session start and stop

The cheap checks come first, so a missing login fails before the slow image build. `internal/app` owns the order. See [session.md](spec/session.md) for the full list.

```
start                                       stop (also after a failed start)
-----                                       ----
1. checks: not root, project dir            1. create `stopping`, finish or undo a running
2. open the log                                change, close the control channel
3. read the remotes and check the pins,    2. remove the container
   preflight (GitLab host token from glab,
   podman storage dirs, ro dir mounts,
   rootless podman 4.9, egress list),
   write the pin,
   print the start lines,
   sweep dead sessions                      3. stop the GitHub proxy, the MCP proxy and the SSH agent filter, then the
                                               egress filter holder
4. create the session dir,                  4. revoke the GitLab session tokens
   write `session.json`                     5. delete the session dir, `stopping` last
5. GitHub token, GitLab cleanup and mint,      before the lock is released
   Claude token, MCP logins (skip a server      6. close the log
   without a valid login)
6. load CA, ensure image, note its ID,
   after a build remove old images and
   stale mise volumes, open the listeners
   of the GitHub proxy, the SSH agent
   filter and the MCP proxy, start the
   egress filter holder and wait until it
   is ready
7. read the host global mise tools, write
   their files, with a mise config or
   global tools: lock the mise
   volume, check use and stamp, wipe if
   needed, run the install step (joins
   the holder)
8. AWS files, empty with no profile
9. start the MCP proxy if a server is offered,
   Claude dir (needs the proxy port and key)
10. start the GitHub proxy
11. SSH dir, start the SSH agent filter, also with no SSH host
12. write `info/list.txt` (failure exits 1), start the control channel
13. merge the contributions, check nested mounts on NFS
14. run the container by image ID (joins
    the holder), release the mise lock
    once it runs, and wait
```

Each start step that sets something up registers its undo step. A failure undoes only what ran before it. Stop step 1 always runs first, once the session dir exists. Stop step 3 also removes the install step container, releases the mise volume lock and removes the egress filter holder, in this order. The mise volume stays.

### A command on a running session

A stillsuit command such as `stillsuit add` runs on the host in another terminal. It finds the session by its dir and `session.json`, and talks to the session over the control channel.

Before the transport, `cmd/stillsuit` does the work that needs no session:

1. `run` sends a reserved word in the first argument to the command code. Everything else starts a session.
2. `parseCommand` turns the words into a `Command`. A bad line is exit 2 with the usage, `-h` prints the usage. No config is read, except by `login`.
3. The command refuses to run as root.
4. It picks the session from `control.Sessions`: `-s`, the only running one, or a menu.
5. `add` and `remove` ask for the kind and the values, or take them from the line. The `kindCmd` of the kind checks the values and builds the payload.
6. After the answer, the `kindCmd` prints the result. `list` and `ps` print on stdout, everything else on stderr.

`exec` is the one command that runs a process. It sends one request with the first word and gets the container name back. It then runs `podman exec` itself on the terminal, so the shell is not part of the request and the exit code is the one of podman.

```
command (host)                          session (host)
--------------                          --------------
find the session dir with session.json
check owner and mode of the dir
check the socket path length
check owner and mode of control.sock
connect to control.sock --------------> check the peer uid
  nothing listens: lock probe and
  `stopping`
send one request (version, op, kind) -> check the version
                                        wait for the turn, one request at a time
                                        apply or undo the change as a whole
<------------------------------------- one answer
```

- One connection carries one request and one answer, each one line of JSON.
- The command waits at most 30 seconds, its wait for the turn included.
- A record with no listener is a session that is starting, or ending when `stopping` exists. A free lock means the session is not running.

### An MCP login

`stillsuit login mcp NAME` runs on the host and acts on no session. It is the one command that reads the config file. `internal/mcplogin` runs the OAuth flow. See [mcp.md](spec/mcp.md#login).

```
login (host)                          MCP server / authorization server     browser
------------                          ---------------------------------     -------
initialize without a token ---------> 401, resource_metadata link
read the resource metadata ---------> resource, authorization server
check resource == url
read the authorization server
metadata (RFC 8414, OIDC) ----------> endpoints, S256
check endpoints, https, issuer
listen on 127.0.0.1 and ::1, port P
register the client ----------------> client_id (secret, auth method)
print the authorization URL
open it ------------------------------------------------------------------->  consent page
                                                                              redirect to
wait for the callback <---------------------------------------------------  localhost:P/callback
  or a pasted URL, 10 minutes
check state, close the listener
exchange code + verifier + resource -> tokens
take the lock, write <name>.json
```

- Every call uses the client of `internal/mcptoken`: host `HTTPS_PROXY` and `NO_PROXY`, system store plus `proxy_ca_file`, no redirects, 30 s per call.
- The state check comes before anything else in a callback or a pasted URL. A wrong one gets 400 or a new prompt and the login keeps waiting.
- Errors never quote a raw answer of the token or registration endpoint, only the error code, the description of an OAuth error and the status. So no code or secret reaches stderr.

### A proxied MCP request

claude in the container sends each MCP request to the MCP proxy on the host. See [mcp.md](spec/mcp.md#mcp-proxy).

```
claude (container)
   |  http://host.containers.internal:<port>/mcp/<name>
   |  X-Stillsuit-Key: <session key>
   v
MCP proxy (host, 127.0.0.1)
   |-- missing or wrong key ------------> 403
   |-- not exactly /mcp/<name> ---------> 404
   |-- not POST, GET or DELETE ---------> 405
   v
token source of the server (see "An MCP token refresh")
   |-- logged out, refresh failed,
   |   lock wait ran out ---------------> 502
   v
drop client auth, cookie, forwarding, proxy and hop-by-hop headers
set Authorization: Bearer <access token> and Host
   |
   |  HTTPS_PROXY / NO_PROXY of the host
   |  TLS verified against the system store plus proxy_ca_file
   v
configured url of the server
   |-- 401 ----> drop the token, 502 (the next request refreshes)
   |-- 3xx ----> 502, no follow
   |-- other --> drop WWW-Authenticate and Set-Cookie,
   v             stream the answer, flush each write
claude
```

- One log line per request with the server name, the method and the upstream status or the deny reason.
- A failure answer is `text/plain` and starts with `stillsuit: MCP proxy`. It holds no token, no key and no error text of the server.

### An MCP token refresh

Each remote MCP server has a token file in the state dir. A session hands out the access token from memory and refreshes it under a file lock. See [mcp.md](spec/mcp.md#refresh).

```
request needs a token
   |
   v
token in memory with 5 minutes left? ---- yes ---> use it
   | no, or missing, or rejected
   v
lock <name>.lock (wait up to 60 s, no lock without file locks)
   |
   v
read <name>.json again
   |-- another token with 5 minutes left ---> use it, unlock
   v
refresh at token_endpoint
(host HTTPS_PROXY, system store plus proxy_ca_file)
   |-- rejected grant ---> logged out in this session
   |                       until the file has a newer login_at
   |-- other failure ----> this request fails, the next one tries again
   v
one log line, write <name>.json (temp file and rename), unlock
```

- Only one refresh at a time runs in a session. Other requests wait for it.
- The lock lets only one process at a time use a refresh token. The next one reads the result.
- A login takes the same lock for its write only.
- Each new token goes to the log scrubber before it is used.

### CA trust

Two CAs matter. Each trust relation has one direction.

```
stillsuit CA                          upstream proxy CA (optional)
  signs leaf certs                      file set by proxy_ca_file
     |                                     |
     v                                     +--> GitHub proxy trusts it
  GitHub proxy presents a leaf              |    (TLS to GitHub, host)
     |                                     +--> image trusts it
     v                                          (build and run, container)
  container trusts the CA
  (public cert baked into the image)
```

- The container trusts the stillsuit CA, so it accepts the proxy leaf for `github.com`, `api.github.com` and `uploads.github.com`.
- The GitHub proxy trusts the host system store plus the upstream proxy CA when talking to GitHub.
- The container trusts the upstream proxy CA too, for traffic that goes through an inspecting upstream proxy.
- The CA private key never leaves the host.

### Upstream proxy chain

Without an upstream proxy, the GitHub proxy dials GitHub directly. With one, it goes through the upstream proxy.

```
container
   |
   |-- git / gh to GitHub -------> GitHub proxy (host, 127.0.0.1)
   |                                   |
   |                                   |  HTTPS_PROXY / NO_PROXY of the host
   |                                   v
   |                               upstream proxy ----> GitHub
   |
   '-- all other traffic ---------> egress filter ---> upstream proxy ----> internet
       HTTP_PROXY / HTTPS_PROXY      (listed targets)     (container env, from the host)
```

- GitHub entries are removed from `NO_PROXY` in the container, so git always uses the GitHub proxy.
- Tunnels from the GitHub proxy go through the upstream proxy with their own `CONNECT`.
- Without an upstream proxy, other traffic keeps its normal path.
- The egress filter passes only the listed targets. The upstream proxy needs an `egress` entry, see [egress.md](spec/egress.md#the-list).

## Logging

Design note for future work. This is not implemented. Today the GitHub proxy logs one line per request, see [github-proxy.md](spec/github-proxy.md).

Intended direction:

Four levels:

| Level | Logs |
| --- | --- |
| `error` | proxy failures, such as upstream errors and token problems |
| `warn` | denied requests, with the reason and the matching rule or missing permission |
| `info` | allowed requests, one line each with method, host, path (no query) and the matching rule. This is the default level. |
| `debug` | extra detail per request, for example rule trace, timings, upstream status, tunnel open and close, and header names |

- Each level includes the levels above it.
- The query can hold secrets, so it is never logged.
- Token values never appear at any level. Debug logs header names only. The token and its Basic form stay scrubbed.

## Trust boundaries

The container is the boundary. The agent is untrusted. See the threat model in [overview.md](spec/overview.md).

```
host (trusted)                          container (untrusted)
--------------                          ---------------------
GitHub token (memory only)              project dir (rw)
GitLab host token (memory only)         GitLab session token (ro mount)
CA private key                          proxy URL and password (env)
SSO session, gh login data              AWS dir with role credentials (ro mount, every session, empty files with no profile)
SSH private keys (host ssh-agent)       agent filter address and password (env, every session)
host ssh config and known_hosts files   ssh config, known_hosts with keys and CA keys of allowed hosts and all @revoked keys (ro mounts, every session, empty known_hosts with no SSH host)
host Claude config, other projects      Claude token (env)
GitHub proxy and its rules              stillsuit CA cert (public)
SSH agent filter and its allowlist
control channel, session.json
session log                             shared Claude config (ro mounts)
mise stamps and locks (state dir)       transcripts of this project (rw)
MCP token files (state dir)
MCP proxy and the access tokens
                                        mise volume of this project (overlay, writes end with the container)
```

- Sees and reads: the mounts listed in [container.md](spec/container.md) and the env set at run time. Nothing else from the host.
- Writes: the project dir, the transcripts of this project and its own `HOME` volume. Shared Claude config and the AWS dir are read-only. Writes to `/opt/mise` go to an overlay layer and end with the container.
- Reaches: the GitHub proxy, the SSH agent filter and the MCP proxy. Also the targets on the `egress` list, see [egress.md](spec/egress.md). With the list `["*"]` egress is open, the host loopback included. Without the proxy, GitHub requests carry no token.
- Read by the host: host git reads the remotes from the `.git/config` of the current dir, which the agent can write. git runs no hook or filter there. The pins file on the host catches a changed remote. Remote names and URLs are escaped before they are printed. For the SSH remote check, host git runs the two `get-url` calls a second time, like git in the container, with `safe.directory=*`. This is safe: it runs only after the calls with the full host config accepted the repo, `get-url` starts no hook, filter or `core.fsmonitor`, and its output is escaped before it is printed. Its failure only skips the check. See [current-repo.md](spec/current-repo.md).
- Stays on the host: the GitHub token, the GitLab host token, the SSH private keys, the CA private key, the SSO session, `gh` login data, the Claude login, the MCP tokens and client secrets and the session log.

The control channel has its own boundary, the file system:

- The container runs under the developer's uid on the host. A uid check cannot tell it from the host.
- The socket and `session.json` are in the session dir, which is never mounted. A unix socket can only be reached through a path, so the container cannot reach it. Never a TCP port, the container reaches the host loopback on listed ports, or with `["*"]`.
- The state dir and the session dir are 0700, the socket is 0600. The command checks the owner and the mode before it connects.
- The session checks the uid of each peer with the kernel, a second layer against other users.
- Accepted risk: every process of the developer's user on the host can use the channel, also code the agent planted in the project dir. Such code can do more harm directly.

The dir mount helper crosses into the container:

- It is started by the session, never by a process in the container. It runs with the rights of the developer's rootless podman, through `podman unshare`. It reads no podman state file such as `pause.pid`.
- It enters only the mount namespace of the container init. It does not join the user namespace, so dirs it creates belong to the developer. It does not join the PID namespace, so processes in the container cannot see or signal it.
- It checks that it entered the mount namespace the session recorded at start. A reused pid cannot point it at another namespace.
- It walks the path in the container without following symlinks, because the agent controls that file system. It attaches onto the fd from that walk and detaches through it. The path is never resolved twice.
- It detaches only a mount whose mount id the session recorded, checked on that fd.
- It makes the clone of a `ro` dir read-only, recursively, before the attach. If that fails, the dir is not attached.
- Over the project dir it clones the project mount by its recorded mount id, with the checks of a detach, and attaches the clone on top of the new dir.
- On macOS it runs in the podman machine. The agent has no access to the machine, and no mount of the container reaches the copy of the helper. The session checks the SHA-256 of the copy before each run.

The MCP token file has its own boundary, the state dir:

- The token file holds the access token, the refresh token and the client secret. It is 0600 in a dir with mode 0700, written through a temp file and a rename.
- The state dir is a refused dir, so no session can mount it. The container never sees the file.
- A session keeps the access token in memory. The refresh sends the refresh token and the secret only to the `token_endpoint` of the file, over TLS verified against the system store plus `proxy_ca_file`. The client follows no redirect.
- No token, code or secret reaches an error text or the log. The log writer scrubs them too.
- Accepted risk: every process of the developer's user on the host can read the file, also code the agent planted in the project dir. See [mcp.md](spec/mcp.md#accepted-risks).

The MCP proxy has its own boundary, the session key:

- The proxy listens on `127.0.0.1` only. The container reaches it through the host loopback, like the GitHub proxy.
- Each request needs the session key, 32 random bytes, compared in constant time. The key keeps out other host processes and other containers.
- The access token never enters the container. The proxy adds it on the way out and sends it only to the origin of the configured `url`, over verified TLS. It follows no redirect.
- The container never sees a 401 or an auth challenge, so Claude Code never starts its own OAuth flow.
- The key is written to the generated `~/.claude.json` in the session dir, which only the container mounts, and to no env var. It goes to the log scrubber. No token or key reaches an answer body or the log.
- Accepted risk: any process in the container can use the proxy with the key for the length of the session. See [mcp.md](spec/mcp.md#accepted-risks).

The egress filter holder is a third container, next to the session container and the install step. Its run settings are in [egress.md](spec/egress.md#the-filter). Its trust boundary:

- It runs g0efilter from the pinned image. No agent code runs in it.
- It has `NET_ADMIN` and no other capability. It mounts only its policy and its log dir and gets no session env and no secret.
- The session container and the install step join its network namespace, not its capabilities. They cannot change its kernel rules.
- Accepted risk: a bug in g0efilter can open egress. See [egress.md](spec/egress.md).

The mise install step is a second container, before the session container:

- It runs `mise install` from the project config, which the agent can write. So it is as untrusted as the session.
- It gets no session secret: no Claude token, no GitHub proxy, no GitLab token, no SSH agent filter, no git config. None of them is passed to it. The listeners of the GitHub proxy and the SSH agent filter are open, but they do not serve yet.
- It mounts the project dir read-only and only the mise volume of this project dir read-write. With global tools it also mounts a generated copy of the `[tools]` table and the global lockfile read-only. The host mise dir is never mounted. A planted binary reaches only later sessions of the same project dir. So the volume content is untrusted, even though it lives in a podman storage dir on the host.
- The session sees the volume only through an overlay, so the session, which has the secrets, never writes it.
- The stamp that says the volume is current lives on the host, outside every mount. The install step cannot forge it.
- The podman storage dirs, graphroot and the volume path, hold every volume. They are refused dirs, so no session can mount one and write a volume directly.

The accepted risks that follow from this are in [overview.md](spec/overview.md).

## Code structure

Each component is a package under `internal/`. `cmd/stillsuit` parses arguments and calls `internal/app`.

Naming: the code, the docs and the CLI use `tfc` and TFC, the old name Terraform Cloud, not HCP Terraform. `hcp` alone names the whole HashiCorp Cloud Platform. `hcp-terraform` is long and would be the only kind name with a hyphen.

| Package | Component |
| --- | --- |
| `cmd/stillsuit` | entry point, argument parsing and the session commands: the grammar, prompts, session choice, `ps`, `list`, `add`, `remove`, `exec`, `prune`, `login` and `init`. A `kindCmd` per kind holds the values and the output of that kind |
| `internal/app` | start and stop order, preflight, the mise volume step of the start (read of the host global tools and their generated files, lock, in-use and stamp check, wipe, install step, lock release once the container runs) and the volume prune after a build, the pin check, the placeholder sets and the start lines of the current repo (read once, handed to `ghproxy/rules` and `gitlab`), project and added dir guard, the mode suffix of `--add-dir` and of `add dir` (`ParseDirMode`) and the overlap planner that gives each dir its mode and mount and orders the mounts, the preflight check that refuses a `ro` added dir with a mount below it (the host mounts from `/proc/self/mountinfo` on Linux, the shares from the podman machine config on macOS), finding the known_hosts files with `ssh -G` |
| `internal/config` | optional config file, including the `github` rule list (parsed and validated, no matching logic), the placeholder names, the `mcp_servers` list and the `egress` list |
| `internal/currentrepo` | the repo in the current dir: reads its remotes with the host `git`, parses remote URLs into forge repos, picks the remote that messages name per repo, builds the `@origin` and `@remotes` sets, escapes remote names and URLs for output, strips the user and password from URLs, reads, checks and writes the pins file under its lock |
| `internal/session` | session dir, lock, log, sweep, shared types |
| `internal/control` | control channel: server, client transport, session record, kind registry |
| `internal/ghproxy` | GitHub proxy |
| `internal/ghproxy/rules` | request rules, the GitHub name rules and the fixed GitHub host list, no I/O |
| `internal/ghproxy/fakegithub` | fake GitHub for tests |
| `internal/sshagent` | SSH agent filter, host agent connection, known_hosts lookup, the `ssh` kind of the control channel |
| `internal/sshagent/rules` | bind and sign checks, no I/O |
| `internal/ca` | stillsuit CA |
| `internal/image` | image build and embedded files |
| `internal/claudedir` | Claude dir prep, including the `mcpServers` entries of `~/.claude.json` |
| `internal/nfs` | tells whether a path is on NFS, shared by `app` and `claudedir` |
| `internal/claudetoken` | Claude token |
| `internal/filelock` | the `flock` lock file with its wait and the no-lock fallback, shared by the pins file and the MCP token files |
| `internal/mcptoken` | MCP tokens: the token file, the refresh lock, the token source of a session with the refresh, and the HTTP client for the MCP server and its authorization server |
| `internal/mcplogin` | MCP login: discovery and the metadata checks, the callback listener on `127.0.0.1` and `::1`, the browser opener, paste-back, registration, the authorization URL, the code exchange and the write of the token file |
| `internal/mcptoken/fakeoauth` | fake OAuth authorization server for tests: metadata, registration, authorize redirect and token endpoint, with switches for the error cases |
| `internal/mcpproxy` | MCP proxy: the listener, the session key, paths and methods, header handling, streaming and the failure answers |
| `internal/mcpproxy/fakemcp` | fake remote MCP server for tests: streamable HTTP with server-sent events, bearer check against the fake authorization server, switches for 401, 3xx, 101, other statuses, echo, delay, a trailer and a broken stream |
| `internal/awscreds` | AWS credential writer and the `aws` kind of the control channel |
| `internal/gitlab` | GitLab token: host token from `glab`, host API calls, token records, cleanup, mint, the start lines of the current repo projects, revoke, the `gitlab/` dir and the git config, the `gitlab` kind that swaps the token on `add` and `remove` |
| `internal/gitlab/rules` | project path matching and the permission sets, no I/O |
| `internal/hostclient` | HTTP client of the host API calls, shared by `gitlab` and `tfc`: upstream proxy, CA roots, no redirects, timeout per call, body cap |
| `internal/tfc` | TFC team tokens: personal token read, account check, team lookup, mint, the files of the `tfc/` dir and the default rule, remove, deletes at exit |
| `internal/container` | container run, with the read-only mount and env for the global mise config in the install step and the session |
| `internal/egress` | egress filter adapter: the pinned g0efilter image, the holder run args and env, the policy file, the health check and the reload with `SIGHUP`. No other package knows g0efilter |
| `internal/misevol` | mise volume store: the volume name from the project dir, label, create, wipe, the in-use check, the stamp files, the volume lock and prune with the stale rule. Runs no container. The podman calls are behind the `misevol.Podman` interface |
| `internal/miseglobal` | host global mise tools: finds the host mise dir, the host file and its lockfile from the host env and the home dir, with symlinks resolved, and returns the refused dirs. Reads the `[tools]` table of the host file with a TOML library and runs no mise. Writes `mise/` and `mise-install/` into the session dir |
| `internal/dirmount` | dir mount helper: the request and result types, the helper mode with the Linux mount calls, the runner that starts the helper under `podman unshare` on Linux, and the runner that copies it into the podman machine and starts it there on macOS. `cmd/dirhelper` is the helper alone. The mise task `build-helper` cross-compiles it for Linux amd64 and arm64 into `internal/dirmount/helpers/`, which git ignores. The macOS build embeds both |
| `internal/proxyenv` | proxy helpers shared by `container`, `image`, `ghproxy`, `hostclient` and `mcptoken`: the loopback rewrite and the safe upstream proxy lookup |
| `internal/logscrub` | session log writer that scrubs every known token |
| `internal/picker` | inline menu for the interactive prompts, built on `bubbletea` v2 and `bubbles` v2: title, header lines, items, live filter, arrow keys. Returns the index of the chosen item, or an abort (exit 1) or an interrupt (exit 130). Ctrl-C, SIGTERM, SIGHUP and a cancel of the context are all an interrupt. Drops input pending before it opens, puts the terminal back on every exit and draws the collapsed line after a pick. Takes the terminal as files, so tests feed messages to the model and need no terminal |

Import rules:

- `internal/session` imports no other stillsuit package. This keeps it free of import cycles.
- Packages that add to the container return a `session.Contribution`.
- `internal/app` owns the start and stop order. `cmd/stillsuit` only calls it.
- `cmd/stillsuit` passes its list render func into `internal/app` as `Options.FormatList`, because `internal/app` cannot import `cmd/stillsuit`. `stillsuit list` and the grants mirror use the same func.
- `internal/ghproxy` may import `internal/ca`, `internal/proxyenv` and `internal/control`. It implements the `github` kind of the control channel.
- `internal/ghproxy` imports `internal/config` for the rule list and its checks, and converts it into the rule type that `internal/ghproxy/rules` defines. `rules` imports no other stillsuit package, not even `config`.
- The placeholder sets reach `internal/ghproxy/rules` in its own `rules.Config`, as plain lists of repos per placeholder. `internal/ghproxy` passes them through and keeps them when the rules change during the session. Neither imports `internal/currentrepo`.
- `internal/ghproxy/rules` is pure. For a GraphQL mutation, or a query with node ids (`node`, `nodes`, `isRequired`), it returns "needs lookup" with the node ids and types. `internal/ghproxy` does the upstream lookup, owns the cache, and calls `rules` again with the repo.
- `internal/container` imports only `internal/session` and `internal/proxyenv`. It takes the merged `Contribution` and knows nothing about the other components.
- `internal/egress` imports no other stillsuit package. It takes the entries, the network args, the resolver, the dirs, the session label and the holder name as plain values. A swap of the filter replaces this package and its tests.
- `internal/misevol` imports only `internal/session`, for the state dir and `EnsurePrivateDir`. The name prefix, the label key, the image repo of the stale rule and the dir of the lock and stamp files come in its `Config`. Tests use `misevol.TestConfig`, with the `stillsuit-test` names and their own dir. Under the `integration` build tag its tests import `internal/image` for the shared test image.
- `internal/image` imports `internal/proxyenv`. Its tests also import `internal/ca`, `internal/container`, `internal/session` and `internal/gitlab`, to check that the files in the image use the same constants as the Go code. Under the `integration` build tag the package imports `internal/ca` for the test image helpers `TestCA`, `TestProxyCA` and `TestImage`.
- `internal/gitlab` imports `internal/config` for the `gitlab` section and `internal/session` for the session id, the liveness check of the sweep and the `Contribution` it returns. It may import `internal/hostclient` for the host API client and `internal/logscrub` for the log writer. It does not import `internal/ghproxy` or `internal/currentrepo`. It takes the placeholder sets as plain lists and the current repo projects as its own `Repo` list. `internal/gitlab/rules` imports no other stillsuit package.
- `internal/logscrub` and `internal/proxyenv` import no other stillsuit package.
- `internal/hostclient` imports only `internal/proxyenv`. `internal/gitlab` keeps its paths, its 401 reread of `glab` and its error text.
- `internal/tfc` imports `internal/hostclient` and `internal/control`, for the `tfc` kind. It does not import `internal/config` or `internal/logscrub`. `internal/app` passes `config.ParseTFCTeam` in as `tfc.Config.ParseTeam`, so the kind applies the same name rule as the config. The caller passes the home dir, the session dir path and `proxy_ca_file`, and gets each token through a callback for the scrubber.
- `internal/filelock` imports no other stillsuit package. `internal/currentrepo` and `internal/mcptoken` use it for their locks.
- `internal/mcptoken` imports `internal/session` for the state dir, `internal/proxyenv` for the upstream proxy lookup and `internal/filelock` for the refresh lock. It does not import `internal/config`. The caller passes the server name, the url and `proxy_ca_file`. It hands each token to a callback, so it does not import `internal/logscrub` either. It uses `golang.org/x/oauth2` for the refresh.
- `internal/mcplogin` imports `internal/mcptoken` for the HTTP client, the token file and its lock. It does not import `internal/config`, the command passes the name, the url and `proxy_ca_file`. It uses `github.com/modelcontextprotocol/go-sdk` (`oauthex`) for the `WWW-Authenticate` header, the metadata types and the registration, and `golang.org/x/oauth2` for PKCE, the authorization URL and the code exchange. It reads the protected resource metadata itself, because the `resource` check of go-sdk compares exactly. It reads the authorization server metadata itself, because the error texts of go-sdk can quote the answer. Every call goes through the `internal/mcptoken` client and its dialer, so the private address guard of go-sdk never applies.
- `internal/mcptoken/fakeoauth` imports no other stillsuit package. Tests of other packages use it as is.
- `internal/mcpproxy` imports `internal/mcptoken` for the HTTP transport, the token source and its errors. It does not import `internal/config` or `internal/logscrub`. The caller passes the servers and hands the session key to the scrubber through a callback.
- `internal/app` wires the MCP part of a session: it builds the token sources and the proxy, reads each login at start and skips a server without one. It hands every access token, refresh token, client secret and the session key to `internal/logscrub` through callbacks. `internal/claudedir` imports neither `internal/mcptoken` nor `internal/mcpproxy`. It gets the offered servers, their container URLs, the key and the header name as plain values.
- `internal/mcpproxy/fakemcp` imports no other stillsuit package. It takes the bearer check as a function, for example `fakeoauth.Server.Valid`.
- `internal/picker` imports no other stillsuit package. It is the only user of `charm.land/bubbletea/v2` and `charm.land/bubbles/v2`. Their import sends no terminal query. The v1 package asked for the background color in its `init`, which would have hit every command on a terminal, so stillsuit uses v2. While a picker runs, `bubbletea` sends a few mode and keyboard queries at start and never waits for the replies. When the picker closes, it sends one DA1 query and waits up to 1 s for the reply. Terminals reply in order, so the late replies are then in and do not leak into the shell. Keys typed in that window are dropped.
- `internal/miseglobal` imports no other stillsuit package. It takes the host env as a function and the home dir as a value, so tests pass fakes and never read the real host config. Its warning holds only the file name and the line, never the error text of the TOML library. `internal/app` calls it for the refused dir check at start and at `add dir`, and at step 10 to read the host file and write the session dir files.
- `internal/dirmount` imports no other stillsuit package. The mount calls are Linux only, behind a build tag. Other builds compile, and their helper mode fails. Under the `integration` build tag its tests import `internal/image` for the shared test image. `cmd/stillsuit` imports it to switch into helper mode on `STILLSUIT_DIR_HELPER`, before any argument parsing.
- `internal/app` owns the `dir` kind and the start record. The kind keeps each dir with its mode and mount id. After a `ro` dir over the project dir, the project dir has the id of its clone, and the outer dir keeps the id below it for its remove. It runs the helper through `dirmount.Runner`. On Linux that is `dirmount.Unshare`. On macOS it is `dirmount.NewMachine`, made at the record step when a helper is embedded. Other builds have no runner, so their dir changes fail. The test binary of `internal/app` also switches into helper mode, because the integration sessions run the start record with it.
- `cmd/stillsuit` imports `internal/control` and `internal/session` for the session commands. It imports `internal/picker` for the menus and `picker.Sanitize` for lines that it writes as is. A kind adds its command side as a `kindCmd` in its own file there, and `internal/control` never knows it. The `github` command side imports `internal/config` for the rule checks and `internal/ghproxy` for its payload types. The `gitlab` command side imports `internal/config` for the rule checks and `internal/gitlab` for its payload types. The `aws` command side imports `internal/awscreds` for the export, the name check and the payload types. The `ssh` command side imports `internal/config` for the entry rules and `internal/sshagent` for its payload types. The `egress` command side imports `internal/config` for the entry rules and `internal/app` for its payload types. The `tfc` command side imports `internal/config` for the team rule and `internal/tfc` for its payload types. `prune` imports `internal/misevol`. `init` imports `internal/config` for the rule types and the GitLab host check. `login` imports `internal/config` to read the config file and `internal/mcplogin` and `internal/mcptoken` for the flow.
- `internal/awscreds` imports `internal/session` and `internal/control`, for the `aws` kind.
- `internal/control` imports only `internal/session`, for the session dir path and the lock probe of the sweep (`session.Running`). The packages that own a kind implement `control.Kind`, and `internal/app` registers them. `internal/control` imports none of them.
- `internal/currentrepo` imports `internal/config` for the `gitlab` host and the placeholder names, `internal/session` for the `insteadOf` rewrites of the container (`GitHubRewrites`, `GitLabRewrites`), which `internal/container` and `internal/gitlab` use too, `internal/ghproxy/rules` for the GitHub owner and repo name rules (`ValidOwner`, `ValidRepo`), so the URL parser and the proxy apply the same rules, and `internal/filelock` for the pins lock. `rules` stays pure and imports no other stillsuit package. `internal/ghproxy/rules`, `internal/gitlab` and `internal/gitlab/rules` do not import `currentrepo`. They take the placeholder sets as plain lists of paths keyed by placeholder, and `internal/gitlab` the current repo projects in its own type. `internal/app` converts. `internal/app` reads the remotes once and builds the sets and the start lines from that read. That read runs the `get-url` calls a second time for the container view of the URLs, which only the SSH remote check uses. The sets never come from that second view.
- `internal/sshagent` imports `internal/config` for the `ssh_hosts` list and `internal/control` for the `ssh` kind. `internal/app` injects the checks of `add ssh`, which reuse the preflight checks. `internal/sshagent/rules` imports no other stillsuit package.
- The SSH relay in the image and `internal/sshagent` share the env names `STILLSUIT_SSH_AGENT` and `STILLSUIT_SSH_AGENT_PASSWORD`, defined in `internal/session`.
- `session.EnvGitHubProxy` is the contract between `internal/ghproxy`, the `gh` wrapper in the image and `internal/container`.
- `session.EnvGitLabHost` and `session.EnvGitLabRoot` are the contract between `internal/gitlab` and the `glab` wrapper in the image.

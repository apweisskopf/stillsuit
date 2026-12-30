# MCP servers

stillsuit gives the agent remote MCP servers that need an OAuth login. The developer logs in once per server on the host. stillsuit keeps the tokens on the host and runs a proxy per session that adds the access token to each request. The container talks to the proxy and never sees a token.

- Any remote MCP server that follows the MCP authorization spec and supports dynamic client registration. The first target is `https://mcp.atlassian.com/v2/mcp`.
- No API tokens, service accounts or admin setup. The developer's own login is enough.
- What the agent can do is what the developer grants on the provider's consent page. stillsuit does not filter tools or requests.
- Only the streamable HTTP transport. The old SSE transport with its own message endpoint is not supported.

## Config

The `mcp_servers` key of the config file is a list of servers. Each entry has `name` and `url` and no other key.

```json
{
  "mcp_servers": [
    { "name": "atlassian", "url": "https://mcp.atlassian.com/v2/mcp" }
  ]
}
```

- `name` is 1 to 40 characters: lowercase letters, digits and `-`. It starts with a letter or digit. It names the token file, the argument of `stillsuit login mcp` and the server in claude.
- `url` is an absolute `https` URL with a host. No user name or password, no query, no fragment.
- Two entries with the same `name` are an error. Two entries with the same `url` are allowed. Each gets its own login.
- A missing key or an empty list means no MCP server. stillsuit then starts no MCP proxy.
- The usual strict rules of the config file apply: unknown keys and keys that appear twice are errors, and the message names the file. A bad entry is an error with exit code 1. See [cli.md](cli.md#config-file).
- There is no flag for MCP servers. The list comes from the config file only.
- An error about a `url` names the entry by its number and never quotes the `url`, as it can hold a secret.

stillsuit does not refuse a `url` on a GitHub host. A GitHub MCP server would reach GitHub past the repo rules of the GitHub proxy. This is an accepted risk, like GitHub in `ssh_hosts`: the user adds the server and logs in on purpose.

## Login

```
stillsuit login [--config PATH] [mcp [NAME]]
```

`login` is a reserved command word. It acts on no session, like `prune`. `mcp` is its only kind. The other kinds are unknown kinds for `login`, exit 2.

- `login` reads the config file to find the server. This is the one command that reads it. `--config PATH` works as at a session start, the `=` form too.
- `--config` is a flag of `login`. Like every command flag it stands anywhere after the command word, see [control.md](control.md#commands). In front of the command word it is a startup flag, so `stillsuit --config x login` is a session start with the stray argument `login`, refused with exit 2.
- `-s` and the other startup flags are unknown flags for `login`, exit 2.
- A missing kind or name follows the prompt rules of [control.md](control.md#prompts). In a terminal the kind menu has one choice and is skipped. A missing name shows a menu of the configured servers, with the name and the `url` of each. With no configured server that menu has nothing to choose, exit 1. Without a terminal a missing value is exit 2.
- A name that is not in the config is exit 2. The message lists the configured names.
- `-h` and `--help` print the usage and exit 0. An unknown flag, a second name or a bare `--` is exit 2.
- It refuses to run as root, like every command.
- A login runs while sessions run. They pick up the new token, see [Refresh](#refresh).

### Steps

1. Discovery, as the MCP authorization spec says. stillsuit sends an MCP `initialize` request without a token to the server URL. A 401 with a `resource_metadata` link in `WWW-Authenticate` names the protected resource metadata. Then stillsuit reads only that link. Otherwise it tries the well-known paths of RFC 9728: with the path of the URL, then at the root. A 4xx there means try the next one. The metadata names the authorization server. stillsuit takes the first one and reads its metadata from the well-known paths of RFC 8414 and OpenID Connect.
2. Checks on the metadata. The `resource` of the protected resource metadata must equal the configured `url`, as RFC 9728 section 3.3 requires. Scheme and host compare without case and a default port `:443` is dropped. Everything else compares exactly. A mismatch ends the login with exit 1 and names both values. The authorization server must have an authorization endpoint, a token endpoint and a registration endpoint. It must list `S256` in its PKCE methods. The issuer must match the URL it was found at. Every endpoint must be an `https` URL in printable ASCII, the `resource_metadata` link and the authorization server too.
3. stillsuit opens the callback listener on a random port, see [Callback listener](#callback-listener).
4. Dynamic client registration with the redirect URI `http://localhost:PORT/callback`, client name `stillsuit`, grant types `authorization_code` and `refresh_token`, and `token_endpoint_auth_method` `none`, so no client secret. If the server returns a secret anyway, stillsuit keeps it and uses it, unless the method is `none`. See [Registration answer](#registration-answer).
5. The authorization URL holds the PKCE challenge (`S256`), a random `state`, `prompt=consent`, the `resource`, and as `scope` the full `scopes_supported` list of the resource metadata. Without that list the request has no `scope`. A subset is never asked for, because providers reject it.
6. stillsuit prints the URL on stderr and opens it in the browser, see [Browser](#browser).
7. It waits for the browser to reach the callback, or for a pasted URL, see [Paste-back](#paste-back). Whichever comes first wins.
8. It checks `state` and exchanges the code with the PKCE verifier and the `resource`.
9. It writes the token file, see [Token file](#token-file), and prints one line: the server name and the file path. A second line says that the consent page choices decide what the agent can do.

Every HTTP call of the login uses the upstream proxy and the CA rules of [Upstream proxy and CA](#upstream-proxy-and-ca). Each call has a timeout of 30 s. No call follows a redirect. A 3xx answer counts as a failure, as for refresh. The wait for the browser ends after 10 minutes with exit 1.

### Registration answer

The token file needs a `token_endpoint_auth_method` that refresh can use. stillsuit takes it from the registration answer:

- `client_secret_basic` or `client_secret_post` with a client secret is kept as is.
- `none` without a client secret is kept as is.
- `none` with a client secret is `none` without the secret. The server declared a public client, so stillsuit never sends or stores the secret. If the server wants it after all, the code exchange fails.
- No method with a client secret is `client_secret_basic`, the default of RFC 7591.
- No method and no client secret is `none`. A public client cannot use `client_secret_basic`.
- Any other method and `client_secret_basic` or `client_secret_post` without a secret end the login with exit 1. stillsuit does not guess a method.

### Callback listener

- It listens on `127.0.0.1` and on `::1`, on the same port. The redirect names `localhost`, and a browser may try `::1` first. When the port is taken on `::1` or the host has no IPv6 loopback, it listens on `127.0.0.1` only. A browser that tries `::1` first then fails, and paste-back covers it.
- It answers only `GET /callback`. Other paths and methods get 404.
- The `state` check comes first, before `code` or `error` is looked at. A callback with the wrong or no `state` gets 400, also one with `error`. A callback with the right `state` but neither `code` nor `error` gets 400 too. The listener keeps waiting, so a stray request cannot end the login.
- A callback with the right `state` and `error`, for example `access_denied` after the developer cancels, ends the login with exit 1. The message holds the error code and the description, cut to printable ASCII.
- After the first valid callback the page says the login is done and the tab can be closed. The listener closes.
- The answers carry `Cache-Control: no-store` and `Referrer-Policy: no-referrer`.

### Browser

- macOS: stillsuit runs `open URL`.
- Linux: stillsuit runs `xdg-open URL`, only when `DISPLAY` or `WAYLAND_DISPLAY` is set. Without them, for example over ssh, it only prints the URL. A terminal browser started by `xdg-open` would take over the terminal.
- A missing opener or a failed start is not an error. The printed URL is the fallback.
- The opener runs in the background with its output discarded. stillsuit does not wait for it.

### Paste-back

The browser may run on another machine than stillsuit, for example when the developer works over ssh. The redirect to `localhost` then fails in the browser.

- In a terminal, stillsuit asks on stderr for the URL of the page the browser ended on. The developer copies it from the address bar and pastes it.
- The line must be a URL with `state` and `code` or `error` in its query. A line without them, an empty line too, or with the wrong `state`, is refused with a message and the prompt comes again. The right `state` with `error` ends the login like the callback.
- The end of input at the prompt aborts the login with exit 1, as at every line prompt.
- The paste is read with echo. The code is useless without the PKCE verifier, which never leaves stillsuit.
- Without a terminal there is no prompt. Only the callback counts.

### Re-login

- `login` always runs the full flow, also when a valid token exists. It registers a new client each time, because the redirect port changes.
- The old token file stays until the new one is written. A failed login keeps it.
- Two logins for the same server at the same time both finish. The last write wins. The other registration stays at the provider.
- stillsuit does not revoke the old grant. It stays in the provider's list of connected apps until the developer revokes it there, see [Logout](#logout).

### Exit codes

| Code | Case |
| --- | --- |
| 0 | logged in, `-h` |
| 1 | config error, no configured server for the name menu, discovery failed, a `resource` that does not match the `url`, missing endpoint or PKCE support, the callback listener cannot start, registration failed, the provider returned an error, the code exchange failed, the wait timed out, the token file cannot be written, an aborted prompt or menu, running as root |
| 2 | bad arguments, an unknown flag or kind, unknown server name, missing kind or name without a terminal |
| 130 | Ctrl-C, SIGTERM or SIGHUP before the token file is written |

Errors start with `stillsuit:` and go to stderr. They never hold a token, a code or the client secret. They never quote a raw answer of the token or registration endpoint.

## Token file

- Path: `~/.local/state/stillsuit/mcp/<name>.json`, mode 0600, in a dir with mode 0700. Loose modes are fixed on read with a warning, like the Claude token file. The fix never follows a symlink.
- Written through a temp file in the same dir and a rename. A reader never sees half a file.
- The refresh lock is `<name>.lock` in the same dir, mode 0600, see [Refresh](#refresh).
- The state dir is a refused dir, so no session can mount it.

Fields:

| Field | Meaning |
| --- | --- |
| `version` | `1` |
| `server_url` | the `url` of the config entry at login |
| `resource` | the resource from the resource metadata |
| `issuer` | the authorization server |
| `token_endpoint` | where refresh goes |
| `client_id` | from the registration |
| `client_secret` | from the registration, empty when none |
| `token_endpoint_auth_method` | from the registration: `client_secret_basic`, `client_secret_post` or `none` |
| `access_token` | the current access token |
| `refresh_token` | the current refresh token, empty when none |
| `expires_at` | RFC 3339 time, empty when the server gave no lifetime |
| `scope` | the `scope` of the token response as given. stillsuit does not use it |
| `login_at` | RFC 3339 time of the login |

- A file whose `server_url` differs from the config `url` counts as no login. The hint says to log in again.
- A file that cannot be parsed, or has another `version`, counts as no login, with a warning that names the file. The same holds for a file without `server_url`, `token_endpoint`, `client_id`, `token_endpoint_auth_method`, `access_token` or `login_at`, with a `token_endpoint` that is not an `https` URL, or with a time that is not RFC 3339. A missing `expires_at` is the same as an empty one.
- A `token_endpoint_auth_method` with another value counts as no login, with a warning. So does `client_secret_basic` or `client_secret_post` without a `client_secret`, and `none` with one. stillsuit does not guess a method. A new login writes a file that works.
- A token file that is a symlink counts as no login, with a warning.
- Neither the warning nor any error shows a value of the file.

## Session start

A session offers every configured server with a valid login. There is no per-session choice.

For each server, at the end of step 8 of [session.md](session.md#start), after the Claude token:

- stillsuit reads the token file. An access token with at least 5 minutes left is used as is. So is an access token without `expires_at`.
- Otherwise stillsuit refreshes it, see [Refresh](#refresh).
- A server with no file, a file that counts as no login, no usable access token and no refresh token, or a failed refresh starts without that server. stillsuit prints one stderr line and logs it:

  ```
  stillsuit: MCP server atlassian has no valid login, starting without it. Run: stillsuit login mcp atlassian
  ```

  A refresh that failed for another reason than a rejected grant, such as a network error, names the reason instead.
- A missing or failed login never ends the start.
- With at least one offered server, stillsuit starts the MCP proxy at the front of step 12, before it prepares the Claude dir. The Claude dir needs its port and key. It prints one line with the offered names.
- A proxy that cannot listen ends the start with exit 1.
- Stop step 3 stops the MCP proxy with the GitHub proxy and the SSH agent filter.

Servers are fixed at start. There is no `mcp` kind for `add`, `remove` or `list`, because claude reads its MCP config only at start. A server that was skipped needs a login and a new session.

## Refresh

The token file is the single source of the tokens. Several sessions and a login can use it at the same time.

- Each session keeps the access token in memory and uses it until 5 minutes before `expires_at`.
- Then, and when the token is missing or was rejected, the session takes an exclusive lock on `~/.local/state/stillsuit/mcp/<name>.lock` and reads the file again.
- When the file holds another access token with at least 5 minutes left, another session or a login has renewed it. The session uses it and does not refresh.
- Otherwise the session sends a refresh request with the `client_id`, the secret if any, the refresh token and the `resource`. A new refresh token in the answer replaces the old one. Without one the old one stays. The session writes the file and releases the lock.
- `token_endpoint_auth_method` says where the client goes. `client_secret_basic` sends the `client_id` and the secret in the `Authorization` header. `client_secret_post` sends both in the form. `none` sends the `client_id` in the form.
- The new `expires_at` is the time of the refresh plus `expires_in` of the answer. stillsuit reads JSON token answers only, as RFC 6749 section 5.1 says. A form-encoded answer with `expires_in` fails a refresh with reason `bad-answer` and fails the code exchange of a login with exit 1.
- The lock makes rotation safe: only one process at a time uses a refresh token, and the next one reads the result.
- Inside one session only one refresh runs at a time. Other requests wait for it.
- Each new token goes to the log scrubber before it is used.
- The lock wait is at most 60 seconds. After that the request fails.
- A login takes the same lock only for its write.
- The lock file is created with mode 0600. A lock file with a looser mode is set to 0600. A lock file that is a symlink fails the request.
- Without working file locks, as in [current-repo.md](current-repo.md#concurrent-starts), the refresh runs without the lock. See [Accepted risks](#accepted-risks).
- A token file that is gone or counts as no login when the session reads it again marks the server as logged out in this session.

Refresh failure:

- A rejected grant (`invalid_grant` or a 400 or 401 from the token endpoint) marks the server as logged out in this session.
- Any other failure, such as a network error or a 5xx, fails only the current request. The next request tries again.
- An access token without `expires_at` is used until the server rejects it.
- The token endpoint gets no redirect. A 3xx answer is a failure of the current request.

Upstream 401:

- An upstream 401 drops the access token. The next request reads the file again and refreshes as above.
- A 401 on that next token marks the server as logged out in this session. This holds for a token from the refresh and for one read from the file. So a server that rejects every token gets no refresh per request.
- An answer other than 401 on that next token ends this. A later 401 counts as the first again. So does a refresh for the 5 minute margin.
- Without a refresh token the first 401 marks the server as logged out.

Logged out:

- The session remembers the `login_at` of the file at that point.
- On each later request it reads the file again. It goes on only when the file has a newer `login_at`. So a `stillsuit login mcp NAME` in another terminal repairs a running session.
- An access token with at least 5 minutes left in that file is used as is, without a refresh. Otherwise the session refreshes as above.

## MCP proxy

One proxy per session serves every offered server.

### Listener and access

- Listens on `127.0.0.1` on a random port. Never on another address.
- The container reaches it as `http://host.containers.internal:<port>`, like the GitHub proxy, see [container.md](container.md#network).
- When the host has an upstream proxy, the container's `NO_PROXY` holds `host.containers.internal`, see [container.md](container.md#upstream-proxy-env). So claude reaches the MCP proxy directly, not through the upstream proxy.
- Plain HTTP between the container and the proxy. TLS starts at the proxy.
- Each request needs the session key in the header `X-Stillsuit-Key`: 32 random bytes as 64 lowercase hex characters. It is compared in constant time.
- A missing or wrong key gets 403. Never 401, see [Header handling](#header-handling). The header twice counts as a wrong key.
- The key is checked before the path and the method. A request without the key learns nothing about the paths.
- The key keeps out other host processes and other containers. Any process in the container can read it and use the proxy for the length of the session.

### Paths and methods

- Each server has the path `/mcp/<name>`. A request goes to the configured `url`, path and all.
- Only that exact path counts. A trailing slash, a deeper path, a query or any other path gets 404. So `/.well-known/` paths get 404 too. The same holds for an absolute URL as the request target and for a percent-encoded name.
- `POST`, `GET` and `DELETE` are forwarded. Other methods get 405.

### Header handling

Request to the server:

- The proxy drops the client `Authorization`, `X-Stillsuit-Key`, `Cookie`, `Forwarded`, `X-Forwarded-*` and `Proxy-*` headers and the hop-by-hop headers. Hop-by-hop are `Connection`, the headers it names, `Keep-Alive`, `TE`, `Trailer`, `Transfer-Encoding` and `Upgrade`.
- It sets `Authorization: Bearer <access token>` and the `Host` of the server.
- Other headers pass as they are, also `Mcp-Session-Id`, `Mcp-Protocol-Version`, `Accept` and `Last-Event-ID`.
- Without a client `User-Agent` the proxy sends none.

Response to the container:

- `WWW-Authenticate` and `Set-Cookie` are dropped. Claude Code starts its own OAuth flow on an auth challenge, so it must never see one.
- The hop-by-hop headers, `Proxy-*` headers and trailers are dropped too.
- An upstream 401 is never passed on. The proxy answers 502, see [Refresh](#refresh).
- The proxy never follows redirects. An upstream 3xx is not passed on either, 304 included. The proxy answers 502. So neither the access token nor the session key goes anywhere but the configured server.
- The proxy never asks for a protocol upgrade. An upstream 101 gets 502.
- Every other status passes as it is, 403 included.
- Each upstream answer other than 401 counts as a pass for the token, see [Refresh](#refresh).

### Streaming

- Request and response bodies are streamed, with no size limit.
- Each response write is flushed at once, so server-sent events arrive as they come. The response headers are flushed before the first body byte.
- The request body may still stream while the response comes.
- A `GET` stream stays open as long as both sides keep it.
- When the server breaks a stream, the proxy breaks the connection to the container. The container never sees a short body as a complete one.

### Upstream proxy and CA

- Requests to the server, discovery, registration and refresh use `HTTPS_PROXY` and `NO_PROXY` of the host, like the GitHub proxy, see [github-proxy.md](github-proxy.md#upstream-proxy). The same scheme rules apply.
- TLS to the server and the authorization server is verified against the host system store plus `proxy_ca_file`.
- The access token goes only to the origin of the configured `url`, over verified TLS. The refresh token and the client secret go only to the `token_endpoint`.

### Proxy failures

The proxy answers with `text/plain` and a body that starts with `stillsuit: MCP proxy`:

| Status | Case |
| --- | --- |
| 403 | missing or wrong session key |
| 404 | unknown path |
| 405 | other method |
| 502 | the server is logged out in this session. The body says to run `stillsuit login mcp <name>` on the host |
| 502 | refresh failed for another reason, the lock wait ran out, the server cannot be reached, upstream TLS failed, the server answered 401, or the server answered with a redirect |
| 503 | the proxy is shutting down at the end of the session |

The body never holds a token or the key. It holds no error text of the server or the network either, only the server name and a short reason. The agent sees the text in the failed tool call and can pass it on.

### Timeouts

| Case | Limit |
| --- | --- |
| Dials and TLS handshake | 15 s |
| Request headers from the container | 30 s |
| Upstream response headers | 5 min |
| Refresh request | 30 s |
| Lock wait | 60 s |
| Close, wait for handlers | 5 s |

An open `GET` stream has no idle limit. Close ends all open connections, which also ends a request that waits for the lock or the server.

## In the container

The generated `~/.claude.json` gets one `mcpServers` entry per offered server, see [container.md](container.md#claudejson):

```json
{
  "mcpServers": {
    "atlassian": {
      "type": "http",
      "url": "http://host.containers.internal:41234/mcp/atlassian",
      "headers": { "X-Stillsuit-Key": "<session key>" }
    }
  }
}
```

- With no offered server there is no `mcpServers` key.
- Nothing comes from the host claude config. MCP servers of the host claude are not in the container.
- The tools show up in claude as `mcp__<name>__<tool>`.
- No env var is added. The key is in this file only.
- These entries are user scope in claude. A project `.mcp.json` with a server of the same name is project scope and wins by claude's scope order. stillsuit does not read or change that file. The configured server is then hidden in that session. The project server never gets the session key, which is only in the entry stillsuit writes.

## Logging

The session log gets:

- one line per offered or skipped server at start, with the reason for a skip
- one line per proxy request: server name, method, upstream status, or the deny reason
- one line per refresh: server name, result, new expiry time

```
mcp: offer atlassian
mcp: skip other no-login
mcp: allow POST atlassian 200
mcp: deny GET atlassian bad-key
mcp: deny POST - not-found
mcp: deny POST atlassian upstream-401
mcp: refresh atlassian ok expires 2026-11-19T02:00:00Z
mcp: refresh atlassian ok no-expiry
mcp: refresh atlassian fail invalid_grant
```

A request line names the server of the path, or `-` for an unknown path. A method other than the standard HTTP methods is logged as `other`. A request that got no upstream answer, or whose answer the proxy did not pass on, gets a deny line. The reason is one word:

- `no-key` and `bad-key` for a missing and a wrong session key
- `not-found` for an unknown path
- `method` for another method
- `logged-out` when the server is logged out in this session
- `refresh-` and the reason of the refresh line, such as `refresh-http-500`
- `lock-timeout` after the lock wait
- `token-error` when the token file or its lock cannot be used for another reason
- `upstream-` and the status for an upstream 401, 3xx or 101
- `upstream-tls`, `upstream-timeout` and `upstream-network` when the server cannot be reached
- `canceled` when the container or the end of the session ended the request first
- `shutting-down` for a request that comes after the proxy started to close

A skip reason is `no-login` for a missing, unusable or rejected login, `refresh-` and the refresh reason below when a refresh failed for another cause, and `token-error` when the file or its lock cannot be used for another reason.

The reason of a refresh failure is one word:

- the OAuth error code of the token endpoint, such as `invalid_grant`
- `http-` and the status, when the answer has no error code
- `network` when the token endpoint cannot be reached or does not answer in time
- `bad-answer` when the answer has no access token or is a form with `expires_in`
- `lock-timeout` after the lock wait
- `no-refresh-token` when the file has no refresh token
- `no-login` when the file is gone or counts as no login

A refresh that cannot write the file adds a `mcp: write NAME fail` line. The session still uses the new token. The next refresh of every session reads the old refresh token from the file. A provider that rotates refresh tokens rejects it, and the sessions count the server as logged out. See [Accepted risks](#accepted-risks).

Tokens, codes, the client secret and the session key are never logged. The log writer scrubs them.

`login` writes no log file.

## Logout

There is no logout command. To log out of a server:

1. Revoke the app in the provider's settings, for example the list of connected apps. Revoke every `stillsuit` entry, also those left by earlier logins.
2. Delete `~/.local/state/stillsuit/mcp/<name>.json`.

A running session keeps its access token in memory until it expires or the server rejects it. Revoking at the provider is what ends access.

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| During a session the agent can use every permission the developer granted on the consent page, on every resource the account can reach. A prompt injection can read, write or delete there. | Scoping comes from the consent page. Untick what the agent does not need. Tool filtering is on the roadmap. |
| The token's `scope` field lists every scope, whatever the developer ticked. stillsuit cannot show what was granted. | The provider enforces the choice server-side. stillsuit stores the field and does not use it. |
| The refresh token and the access token are at rest in a 0600 file in the state dir. Every process of the developer on the host can read it, also code the agent planted in the project dir. | The container cannot reach the state dir. Code on the host can do more harm directly. |
| The refresh token is long-lived. Its lifetime is set by the provider. | Logout at the provider ends it, see [Logout](#logout). |
| Any process in the container can use the MCP proxy with the session key. The key is readable in `~/.claude.json`. | The key ends with the session and keeps out host processes and other containers. The consent page is the limit, as the rules are for the GitHub proxy. |
| All sessions share one login per server. The provider sees them as one app. | One login per server keeps it simple. |
| Each login registers a new client. Old registrations and their grants stay at the provider until the developer revokes them. | The redirect port changes with each login. A logout command with revocation is on the roadmap. |
| The callback listener of a login is on the host loopback. Containers of running sessions reach it only with `["*"]` or a listed port. | A callback needs the random `state` of the login, and the code is useless without the PKCE verifier. A wrong request does not end the login. |
| Anything the agent reads through an MCP server can be sent out, to every host the egress filter opens, listed or automatic. | The same as for every other source, see [overview.md](overview.md#accepted-risks). |
| A running session keeps using its access token after the developer deletes the token file, until it expires or the provider rejects it. | Revoke at the provider, see [Logout](#logout). |
| A refresh whose file write fails loses the new refresh token. A provider that rotates refresh tokens then rejects the next refresh of every session, and they count the server as logged out. | The state dir belongs to the developer, so a failed write is rare. A new login repairs every running session. |
| Without working file locks, two processes can refresh with the same refresh token at once. A provider that rotates refresh tokens rejects the second, and may revoke the whole grant. Both sessions then count the server as logged out. | Rare, as for pins in [current-repo.md](current-repo.md#concurrent-starts). A new login repairs every running session. |
| A project `.mcp.json` can hide a configured server by using its name. | The agent can write that file anyway. It gets no token or key that way. |

## Rejected ideas

| Idea | Why not |
| --- | --- |
| twg CLI | It keeps its OAuth tokens in a plain file next to the CLI, so inside the container. |
| Atlassian API tokens or service account keys | Manual setup per user. |
| Claude Code permission allow and deny rules as the boundary | Enforced inside the container, the agent can bypass them. |
| Reusing host claude's MCP OAuth tokens | Providers rotate refresh tokens, so stillsuit and host claude would log each other out. The token store is undocumented. |
| `headersHelper` handing the access token to the container | The access token enters the container. Claude Code falls into its own OAuth flow after a 401. |
| Passing an upstream 401 or an auth challenge to the container | Claude Code would start its own OAuth flow. The proxy answers 502 and drops `WWW-Authenticate`. |
| Ready-made gateways such as agentgateway, tbxark/mcp-proxy, mcpproxy-go, ContextForge, Docker MCP Gateway and mcp-remote | No upstream user OAuth, too heavy, or extra runtimes on the host. |
| Asking for a subset of `scopes_supported` | Providers reject it after consent with `invalid_request`. Scoping comes from the consent page. |
| Binding the MCP proxy to a non-loopback address | It would expose the proxy to the LAN, as for the GitHub proxy. |

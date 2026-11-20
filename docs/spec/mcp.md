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

### Upstream proxy and CA

- Requests to the server, discovery, registration and refresh use `HTTPS_PROXY` and `NO_PROXY` of the host, like the GitHub proxy, see [github-proxy.md](github-proxy.md#upstream-proxy). The same scheme rules apply.
- TLS to the server and the authorization server is verified against the host system store plus `proxy_ca_file`.
- The access token goes only to the origin of the configured `url`, over verified TLS.

## Logging

The session log gets one line per refresh: server name, result, new expiry time.

```
mcp: refresh atlassian ok expires 2026-11-19T02:00:00Z
mcp: refresh atlassian ok no-expiry
mcp: refresh atlassian fail invalid_grant
```

The reason of a failure is one word:

- the OAuth error code of the token endpoint, such as `invalid_grant`
- `http-` and the status, when the answer has no error code
- `network` when the token endpoint cannot be reached or does not answer in time
- `bad-answer` when the answer has no access token or is a form with `expires_in`
- `lock-timeout` after the lock wait
- `no-refresh-token` when the file has no refresh token
- `no-login` when the file is gone or counts as no login

A refresh that cannot write the file adds a `mcp: write NAME fail` line. The session still uses the new token. The next refresh of every session reads the old refresh token from the file. A provider that rotates refresh tokens rejects it, and the sessions count the server as logged out. See [Accepted risks](#accepted-risks).

Tokens, codes and the client secret are never logged. The log writer scrubs them.

## Logout

There is no logout command. To log out of a server:

1. Revoke the app in the provider's settings, for example the list of connected apps. Revoke every `stillsuit` entry, also those left by earlier logins.
2. Delete `~/.local/state/stillsuit/mcp/<name>.json`.

A running session keeps its access token in memory until it expires or the server rejects it. Revoking at the provider is what ends access.

## Accepted risks

| Risk | Why accepted |
| --- | --- |
| The refresh token and the access token are at rest in a 0600 file in the state dir. Every process of the developer on the host can read it, also code the agent planted in the project dir. | The container cannot reach the state dir. Code on the host can do more harm directly. An OS keychain may come later. |
| The refresh token is long-lived. Its lifetime is set by the provider. | Logout at the provider ends it, see [Logout](#logout). |
| All sessions share one login per server. The provider sees them as one app. | One login per server keeps it simple. |
| A running session keeps using its access token after the developer deletes the token file, until it expires or the provider rejects it. | Revoke at the provider, see [Logout](#logout). |
| A refresh whose file write fails loses the new refresh token. A provider that rotates refresh tokens then rejects the next refresh of every session, and they count the server as logged out. | The state dir belongs to the developer, so a failed write is rare. A new login repairs every running session. |
| Without working file locks, two processes can refresh with the same refresh token at once. A provider that rotates refresh tokens rejects the second, and may revoke the whole grant. Both sessions then count the server as logged out. | Rare, as for pins in [current-repo.md](current-repo.md#concurrent-starts). A new login repairs every running session. |

## Rejected ideas

| Idea | Why not |
| --- | --- |
| twg CLI | It keeps its OAuth tokens in a plain file next to the CLI, so inside the container. |
| Atlassian API tokens or service account keys | Manual setup per user. |
| Claude Code permission allow and deny rules as the boundary | Enforced inside the container, the agent can bypass them. |
| Reusing host claude's MCP OAuth tokens | Providers rotate refresh tokens, so stillsuit and host claude would log each other out. The token store is undocumented. |
| `headersHelper` handing the access token to the container | The access token enters the container. Claude Code falls into its own OAuth flow after a 401. |
| Ready-made gateways such as agentgateway, tbxark/mcp-proxy, mcpproxy-go, ContextForge, Docker MCP Gateway and mcp-remote | No upstream user OAuth, too heavy, or extra runtimes on the host. |

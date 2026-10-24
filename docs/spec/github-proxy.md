# GitHub proxy

The proxy runs inside `stillsuit` on the host. It holds the GitHub token and adds it to allowed requests. The token never enters the container. The proxy stops when `stillsuit` exits.

The agent uses normal `git` and `gh`. Their GitHub traffic goes through the proxy. Everything else keeps its normal path. A request that skips the proxy reaches GitHub without a token. It fails or stays anonymous. Nothing leaks, so egress needs no lockdown.

## Listener and access

- Listens on `127.0.0.1` on a random port. Never on another address.
- Needs a per-session password: user `stillsuit`, 32 random bytes, sent as `Proxy-Authorization: Basic`.
- A wrong or missing password gets 407.
- A request that is not `CONNECT` gets 405. Plain HTTP proxying is not supported.
- The container reaches it as `host.containers.internal:<port>`, see [container.md](container.md) for the Linux mapping.
- The password keeps out other host processes and other containers. Any process in the container can read it and use the proxy. The rules are the only limit.

## Routing in the container

- git: the per-URL setting `http.https://github.com/.proxy` is set at run time through `GIT_CONFIG_*`. Tools that use git (pip `git+https`, npm GitHub deps, `go get`) are covered.
- gh: a wrapper script sets `HTTPS_PROXY` to the GitHub proxy for `gh` only, see [image.md](image.md).
- Not covered: direct API calls such as `curl https://api.github.com`. They fail with a visible auth error.
- SSH remotes (`git@github.com:` and `ssh://git@github.com/`) are rewritten to HTTPS, so they use the proxy too.

## Token

- Read once at start with `gh auth token --hostname github.com`.
- Kept in memory only. Never written, never logged. The log writer also scrubs the token and its Basic form from every line.
- A token with a space or a character outside printable ASCII is refused.
- Header on allowed requests:

| Host | Header |
| --- | --- |
| `github.com` | `Authorization: Basic base64(x-access-token:<token>)` |
| `api.github.com` | `Authorization: token <token>` |

The proxy always overwrites the header. It never swaps a placeholder.

## Rules

These rules apply to requests inside an intercepted `CONNECT` to `github.com:443` or `api.github.com:443`. Every other `CONNECT` target is a plain tunnel with no token, see [Interception and tunnels](#interception-and-tunnels). Inside an intercepted connection, everything not listed here is denied. The decision uses the host, the method, the path, the query and, for GraphQL, the body.

| Host | Request | Decision | Rule name |
| --- | --- | --- | --- |
| `github.com` | `GET /{owner}/{repo}[.git]/info/refs?service=git-upload-pack` | allow | `git-upload-pack-refs` |
| `github.com` | `POST /{owner}/{repo}[.git]/git-upload-pack` with no query | allow | `git-upload-pack` |
| `github.com` | `info/refs` with `service=git-receive-pack`, or any `git-receive-pack` path | deny | `git-receive-pack` |
| `github.com` | any other path or method | deny | `git`, `git-info-refs`, `git-upload-pack` |
| `api.github.com` | `GET` or `HEAD` on any path | allow | `rest-read` |
| `api.github.com` | any other method | deny | `rest-read` |
| `api.github.com` | `POST /graphql` where every operation is a `query` | allow | `graphql-query` |
| `api.github.com` | `POST /graphql` with a `mutation`, a `subscription`, or a document that does not parse | deny | `graphql-query` |
| `api.github.com` | `GET /graphql`, or any path variant of it | deny | `graphql` |
| `api.github.com` | any path whose first segment is `api` (any case, also decoded) | deny | `rest` |

The inner `Host` header must equal the `CONNECT` host, case-insensitive, with an optional `:443`. Another port, a subdomain or a trailing dot is denied with rule `host`.

### Path rules

- git paths must be `/{owner}/{repo}` plus `.git` optional, then `info/refs` or `git-upload-pack`.
  - `info/refs` needs a query of exactly `service=git-upload-pack`. Any other or duplicate key is denied.
  - No `%` is allowed in git paths.
  - Owner and repo names use letters, digits, `-`, `_` and `.`. A repo name may start with one dot (`.github`). An owner may not. Names of only dots or starting with `..` are denied.
- Paths with an empty segment (`//`), a `.` or `..` segment, a backslash, a space, a control byte or a non-ASCII byte are denied.
- REST paths with `%2f`, `%2e`, `%5c` or `%00` are denied, and so are bad escapes. Other escapes (for example `%20`) are allowed.
- On `api.github.com`, a first segment that starts with `graphql` (any case, any suffix, also decoded) is denied unless the request is exactly `POST /graphql`. This closes variants like `/graphql.json` and `/%67raphql`. No real REST endpoint starts that way. Paths under `/api`, such as `/api/graphql`, are denied by the `rest` rule.

### GraphQL rules

- Method `POST` and path exactly `/graphql`. No URL query string.
- Exactly one `Content-Type` header, `application/json`, with at most a `charset=utf-8` parameter. Forms and multipart are denied.
- No `Content-Encoding`.
- The body is at most 1 MiB. The proxy forwards exactly the bytes it checked.
- The body is one JSON object with no duplicate keys, no trailing data and only the fields `query`, `operationName` and `variables`.
- `operationName`, if present, is a string or null.
- `query` is a non-empty string that parses, has at least one operation, and every operation is a `query`. A document with several queries is allowed.

## Deny messages

A denied request gets status 403, `text/plain`, and a body that names the missing rule. The upstream is never contacted. The format:

```
stillsuit: denied by GitHub proxy, no rule allows POST /repos/o/r/issues (read-only MVP)
```

A reason can follow after a colon, for example `git push is not allowed`. Method and path in the text are printable ASCII and cut at 200 bytes.

Other denials have their own text and rule name. They get 403 unless noted:

| Rule name | Cause |
| --- | --- |
| `request-target` | the inner request target is an absolute URL, not a path |
| `host` | the inner `Host` header differs from the `CONNECT` host |
| `upgrade` | an `Upgrade` header is present |
| `method-override` | a header like `X-HTTP-Method-Override`, `X-HTTP-Method` or `X-Method-Override` is present. A `_` in the name counts as `-` |
| `sni` | the client sends a TLS server name that differs from the `CONNECT` host. The connection closes |
| `tunnel-target` | a tunnel to a loopback, link-local, unspecified or multicast address |
| `connect-only` | the request is not `CONNECT`. Status 405 |
| `connect-target` | the `CONNECT` target is not `host:port`. Status 400 |

## Token injection invariants

- The token goes only to `github.com` and `api.github.com`.
- The upstream is always the `CONNECT` target. The inner `Host` header must match it. Absolute request URLs are refused.
- TLS to the upstream is verified. The token is sent only over such a connection. Compression is off.
- Plain HTTP requests are refused.
- The proxy never follows redirects.
- Client `Authorization`, `Cookie`, `Forwarded` and `Proxy-*` headers are dropped, and so are request trailers.
- Method override headers are denied.
- Upgrade requests are denied, so a 101 cannot turn the connection into something the rules do not see.
- ALPN offers only `http/1.1`.

## Interception and tunnels

`CONNECT github.com:443` and `CONNECT api.github.com:443`:

- The proxy ends TLS with a leaf from the stillsuit CA, see [image.md](image.md) for the CA.
- Each inner request is checked as described above and forwarded to the same host.
- Responses are streamed and flushed at once.
- An upstream TLS error (untrusted CA, wrong name) gives a generic 502. Nothing is sent.

Any other `CONNECT` target, including `github.com` on another port, is a plain TCP tunnel with no TLS termination and no token. Examples are release downloads and package registries. Tunnels refuse loopback, link-local (including `169.254.169.254`), unspecified and multicast addresses. The check runs on the dialed IP after DNS, so names that resolve to loopback are refused too. A tunnel through an upstream proxy skips this check, because the upstream proxy resolves the name, see the accepted risks in [overview.md](overview.md).

Out of scope, so failures are expected:

- git LFS
- `raw.githubusercontent.com` for private repos
- GitHub Enterprise hosts

Each git command shows one `auth-fail` log line. curl sends the first `CONNECT` without credentials, gets 407 and retries. This is normal.

## Upstream proxy

When the host is behind an upstream proxy, the GitHub proxy sends its outbound traffic through it.

- GitHub traffic and tunnels use `HTTPS_PROXY` and `NO_PROXY`, like curl. `HTTP_PROXY` alone is not used for them.
- Proxy schemes other than `http` and `https` make the start fail, and so does an unparsable setting. The error text is fixed and never holds the proxy URL.
- Tunnels through the upstream proxy send their own `CONNECT` with Basic auth taken from the proxy URL.
- Upstream TLS trusts the host system store plus the certificates in `proxy_ca_file`. Set the file when the upstream proxy inspects TLS.

## Timeouts

| Case | Limit |
| --- | --- |
| TLS handshake and dials | 15 s |
| Request headers | 30 s |
| Idle HTTP connection | 2 min |
| Upstream response headers | 2 min |
| Idle tunnel | 5 min |
| Close, wait for handlers | 5 s |

## Logging

One line per request goes to the session log, see [session.md](session.md). It holds the decision, the method, the host, the path and the matched rule. The path has no query. The token is never logged.

```
ghproxy: allow GET api.github.com /user rule=rest-read
ghproxy: deny POST api.github.com /repos/o/r/issues rule=rest-read
ghproxy: tunnel example.com:443
```

Other line kinds: `auth-fail`, `upstream-error`, `tunnel-error` and `tls-error`.

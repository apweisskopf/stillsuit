# Egress filter

The `egress` list in the config file names every target the session reaches. This file covers the list, its rules and the fixed GitHub host list. The entries are checked, but nothing enforces the list yet.

## The list

```json
{
  "egress": [
    "api.anthropic.com:443",
    "localhost:3128",
    "git.example.com",
    "db.example.com:5432"
  ]
}
```

- A key `egress` in the config file, a list of strings. There is no flag.
- An entry is `host` or `host:port`.
- The host is a DNS name or an IPv4 address, by the rules of SSH host names, see [cli.md](cli.md#ssh-hosts).
- The port is 1 to 65535 with no leading zero. A port means TCP to that port only. Without a port the entry opens every port of the host, UDP included.
- Names are compared without case. A name entry matches that name only, not its subdomains.
- A name entry opens the addresses the name resolves to, while the DNS answer is valid. An address entry opens that address.
- An entry with the host `localhost` or an address in `127.0.0.0/8` is a loopback entry. It needs a port. It opens that port on the host loopback, for example an upstream proxy. stillsuit translates it to the host address of the platform. All loopback entries with the same port count as the same entry.
- `*` opens everything. It must be the only entry.
- These are config errors with exit code 1. The message names the file and the entry:
  - a value that is not a list of strings
  - a bad entry: anything that breaks the rules above. This covers `*` next to another entry, any other wildcard, a regular expression, a CIDR range, an IPv6 address, a protocol prefix such as `udp/`, a loopback entry without a port, and a link-local, unspecified or multicast address. One error for every form.
  - a duplicate entry: the same host without case and the same port

The list is written by hand. stillsuit adds nothing for a configured service. Not implicit:

- The upstream proxy. Without its entry, nothing goes through it.
- Host loopback services. Each needs a loopback entry with its port.
- SSH hosts. Each needs an entry for its port.
- The Claude API, `api.anthropic.com:443`. Claude Code needs only this host at run time, because the session logs in with a token. Its [network docs](https://code.claude.com/docs/en/network-config#network-access-requirements) list the hosts of optional features.
- The GitLab host, the TFC host, AWS endpoints and package registries. Each host the session uses needs an entry, unless it goes through a listed upstream proxy.
- GitHub for tools that connect to it directly, see [GitHub hosts](#github-hosts).

What stillsuit adds itself, never shown as entries:

- the host address with the port of the GitHub proxy, the MCP proxy and the SSH agent filter of this session

## GitHub hosts

The GitHub proxy serves a fixed list of hosts, in every session:

- intercepted, port 443: `github.com`, `api.github.com`, `uploads.github.com`
- tunnels, port 443: `codeload.github.com` (archives) and `release-assets.githubusercontent.com` (release assets). gh reaches them through redirects from the intercepted hosts.

Every other tunnel target is refused with the rule `tunnel-target`, `github.com` on another port included. The other tunnel rules stay: the address check after DNS, and the upstream proxy path for these hosts. See [github-proxy.md](github-proxy.md#interception-and-tunnels).

git and gh need no `egress` entry. They go through the GitHub proxy, which runs on the host, as MCP servers go through the MCP proxy. A tool that connects to GitHub directly, such as a mise download, needs entries for the hosts it uses, for example `github.com:443`, `api.github.com:443` and `release-assets.githubusercontent.com:443`. Such a connection has no token, so it reads only public data and writes nothing.

Out of scope, so failures are expected in every session: gh downloads from other hosts, such as Actions artifacts and run logs.

## Not supported

| Case | Why | What happens |
| --- | --- | --- |
| Wildcards, regular expressions, CIDR ranges, IPv6 entries, protocol prefixes, a loopback entry without a port | Out of scope by decision. Each form makes a swap harder | The bad entry error that names the entry. Exit 1 at config load |
| A GitHub proxy tunnel to any other host | The proxy password is readable in the container | Refused in every session, logged by the GitHub proxy |

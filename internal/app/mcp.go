package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"stillsuit/internal/mcpproxy"
	"stillsuit/internal/mcptoken"
)

// mcpProxy is the part of mcpproxy.Proxy that app uses.
type mcpProxy interface {
	Key() string
	URL(name string) string
	Close() error
}

// offerMCP returns the configured servers with a usable login, in config
// order. A server without one is skipped with one stderr line and one log
// line. A missing or failed login never ends the start, only a canceled
// context does. See "Session start" in docs/spec/mcp.md.
func offerMCP(ctx context.Context, o Options, log io.Writer, onSecret func(string)) ([]mcpproxy.Server, error) {
	if len(o.MCPServers) == 0 {
		return nil, nil
	}
	client, err := mcptoken.NewClient(mcptoken.HTTPConfig{ProxyCAFile: o.ProxyCAFile})
	if err != nil {
		return nil, fmt.Errorf("mcp: %w", err)
	}
	store := mcptoken.NewStore(o.Home, o.Stderr)
	var offered []mcpproxy.Server
	var names []string
	for _, s := range o.MCPServers {
		src := mcptoken.NewSource(mcptoken.SourceConfig{
			Name: s.Name, URL: s.URL, Store: store, Client: client, Log: log, OnSecret: onSecret,
		})
		// A token with less than the margin left is refreshed now.
		if _, err := src.Token(ctx); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			reason, text := mcpSkip(s.Name, err)
			fmt.Fprintf(log, "mcp: skip %s %s\n", s.Name, reason)
			fmt.Fprintln(o.Stderr, text)
			continue
		}
		fmt.Fprintf(log, "mcp: offer %s\n", s.Name)
		offered = append(offered, mcpproxy.Server{Name: s.Name, URL: s.URL, Source: src})
		names = append(names, s.Name)
	}
	if len(names) > 0 {
		fmt.Fprintf(o.Stderr, "stillsuit: MCP servers: %s\n", strings.Join(names, ", "))
	}
	return offered, nil
}

// mcpSkip returns the log reason and the stderr line for a server that
// cannot be offered. A failure that is not a missing or rejected login
// names its reason.
func mcpSkip(name string, err error) (reason, text string) {
	var re *mcptoken.RefreshError
	switch {
	case errors.As(err, &re):
		reason = "refresh-" + re.Reason
	case errors.Is(err, mcptoken.ErrNoLogin), errors.Is(err, mcptoken.ErrLoggedOut):
		return "no-login", fmt.Sprintf("stillsuit: MCP server %s has no valid login, starting without it. Run: stillsuit login mcp %s", name, name)
	default:
		reason = "token-error"
	}
	return reason, fmt.Sprintf("stillsuit: MCP server %s has no usable login (%s), starting without it", name, reason)
}

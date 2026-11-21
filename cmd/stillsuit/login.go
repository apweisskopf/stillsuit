package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"stillsuit/internal/config"
	"stillsuit/internal/mcplogin"
	"stillsuit/internal/mcptoken"
)

// loginKind is the only kind of login.
const loginKind = "mcp"

// runLogin logs in to a remote MCP server, see docs/spec/mcp.md. It is the
// one command that reads the config file.
func (e *cmdEnv) runLogin(ctx context.Context, c Command) error {
	if c.Kind == "" {
		if !e.Interactive {
			return usagef("login needs a kind, give %s", loginKind)
		}
		// The kind menu has one choice, so it is not shown.
		if _, err := e.pick(ctx, "kind", "Log in to which kind?", []string{loginKind}); err != nil {
			return err
		}
	}
	cfg, err := loadConfig(filepath.Join(e.Home, ".config", "stillsuit"), c.Config)
	if err != nil {
		return failf("%v", err)
	}
	server, err := e.chooseMCPServer(ctx, cfg.MCPServers, c.Values)
	if err != nil {
		return err
	}
	var paste = e.Stdin
	if !e.Interactive {
		paste = nil
	}
	login := e.Login
	if login == nil {
		login = mcplogin.Run
	}
	err = login(ctx, mcplogin.Options{
		Name:   server.Name,
		URL:    server.URL,
		HTTP:   mcptoken.HTTPConfig{ProxyCAFile: cfg.ProxyCAFile},
		Store:  mcptoken.NewStore(e.Home, e.Stderr),
		Stderr: e.Stderr,
		Paste:  paste,
	})
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, mcplogin.ErrAborted):
		return errAborted
	}
	return failf("%v", err)
}

// chooseMCPServer finds the server named in values, or asks for it in a
// terminal.
func (e *cmdEnv) chooseMCPServer(ctx context.Context, servers []config.MCPServer, values []string) (config.MCPServer, error) {
	names := make([]string, len(servers))
	for i, s := range servers {
		names[i] = s.Name
	}
	if len(values) > 0 {
		for _, s := range servers {
			if s.Name == values[0] {
				return s, nil
			}
		}
		if len(servers) == 0 {
			return config.MCPServer{}, usagef("unknown mcp server %q, the config file has no mcp_servers", values[0])
		}
		return config.MCPServer{}, usagef("unknown mcp server %q, the config file has %s", values[0], strings.Join(names, ", "))
	}
	if len(servers) == 0 {
		return config.MCPServer{}, failf("there is no mcp server to choose, add one to mcp_servers in the config file")
	}
	if !e.Interactive {
		return config.MCPServer{}, usagef("login mcp needs a server name, give one of %s", strings.Join(names, ", "))
	}
	rows := make([][]string, len(servers))
	for i, s := range servers {
		rows[i] = []string{s.Name, s.URL}
	}
	n, err := e.pick(ctx, "mcp server", "Log in to which MCP server?", columns(rows))
	if err != nil {
		return config.MCPServer{}, err
	}
	return servers[n], nil
}

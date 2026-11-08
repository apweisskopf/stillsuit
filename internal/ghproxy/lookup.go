package ghproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"

	"stillsuit/internal/ghproxy/rules"
)

// nodeQuery is the fixed GraphQL query of a node lookup. It asks for the
// type of the node and the repo name with owner.
const nodeQuery = `query($id: ID!) { node(id: $id) { __typename ` +
	`... on Repository { nameWithOwner } ` +
	`... on PullRequest { repository { nameWithOwner } } ` +
	`... on Issue { repository { nameWithOwner } } ` +
	`... on IssueComment { repository { nameWithOwner } } } }`

// nodesQuery is the fixed GraphQL query of the node lookup of a query
// document. It asks for the same as nodeQuery, for all ids at once. Only
// the types a query accepts are named, any other node answers with its
// type alone.
const nodesQuery = `query($ids: [ID!]!) { nodes(ids: $ids) { id __typename ` +
	`... on PullRequest { repository { nameWithOwner } } ` +
	`... on Issue { repository { nameWithOwner } } } }`

// maxLookupAnswer caps the lookup answer we read.
const maxLookupAnswer = 1 << 20

// nodeKey is a cache key. Node ids are unique, the type is part of the
// key so a hit is only used for a mutation that expects that type.
type nodeKey struct {
	id string
	t  rules.NodeType
}

// nodeCache keeps the repo behind a node for the session. It holds only
// types where NodeType.Cacheable is true.
type nodeCache struct {
	mu sync.Mutex
	m  map[nodeKey]string
}

func newNodeCache() *nodeCache {
	return &nodeCache{m: map[nodeKey]string{}}
}

func (c *nodeCache) get(id string, types []rules.NodeType) (*rules.Node, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, t := range types {
		if !t.Cacheable() {
			continue
		}
		if repo, ok := c.m[nodeKey{id, t}]; ok {
			return &rules.Node{ID: id, Type: t, Repo: repo}, true
		}
	}
	return nil, false
}

func (c *nodeCache) put(n *rules.Node) {
	if !n.Type.Cacheable() || n.Repo == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[nodeKey{n.ID, n.Type}] = n.Repo
}

// lookupNode finds the repo behind the node a mutation names. It uses
// the cache for cacheable types and asks GitHub otherwise. It always
// returns a node. On failure the repo is empty, so rules.Decide denies.
// Every call writes a lookup line.
func (p *Proxy) lookupNode(ctx context.Context, l *rules.Lookup) *rules.Node {
	types := typeNames(l.Types)
	if n, ok := p.nodes.get(l.ID, l.Types); ok {
		p.log.printf("ghproxy: lookup %s type=%s id=%s repo=%s cached", clean(l.Mutation), n.Type, clean(l.ID), clean(n.Repo))
		return n
	}
	n, why := p.askNode(ctx, l.ID)
	if why != "" {
		p.log.printf("ghproxy: lookup %s type=%s id=%s failed: %s", clean(l.Mutation), types, clean(l.ID), clean(why))
		// An expected type with no repo makes rules.Decide deny with
		// "lookup failed".
		return &rules.Node{ID: l.ID, Type: l.Types[0]}
	}
	if !hasType(l.Types, n.Type) {
		p.log.printf("ghproxy: lookup %s type=%s id=%s failed: node is a %s", clean(l.Mutation), types, clean(l.ID), clean(string(n.Type)))
		p.nodes.put(n)
		return n
	}
	p.log.printf("ghproxy: lookup %s type=%s id=%s repo=%s", clean(l.Mutation), n.Type, clean(l.ID), clean(n.Repo))
	p.nodes.put(n)
	return n
}

// askNode sends the fixed node query to api.github.com with the host
// token. It goes through the same transport as a forwarded request and
// never follows a redirect. It returns the node, or why it failed.
func (p *Proxy) askNode(ctx context.Context, id string) (*rules.Node, string) {
	raw, why := p.askGraphQL(ctx, nodeQuery, map[string]any{"id": id})
	if why != "" {
		return nil, why
	}
	return parseNode(raw, id)
}

// askGraphQL sends a fixed query with its variables to api.github.com
// as the host token. It returns the answer body, or why it failed.
func (p *Proxy) askGraphQL(ctx context.Context, query string, vars map[string]any) ([]byte, string) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, "could not build the query"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+hostAPI+"/graphql", bytes.NewReader(body))
	if err != nil {
		return nil, "could not build the request"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "stillsuit")
	if a := p.authHdr[hostAPI]; a != "" {
		req.Header.Set("Authorization", a)
	}
	resp, err := p.transport.RoundTrip(req)
	if err != nil {
		return nil, "upstream error: " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "upstream status " + resp.Status
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxLookupAnswer+1))
	if err != nil {
		return nil, "could not read the answer"
	}
	if len(raw) > maxLookupAnswer {
		return nil, "answer is too large"
	}
	return raw, ""
}

// nodeAnswer is the shape of the answer to nodeQuery.
type nodeAnswer struct {
	Data *struct {
		Node *struct {
			Typename      string `json:"__typename"`
			NameWithOwner string `json:"nameWithOwner"`
			Repository    *struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
		} `json:"node"`
	} `json:"data"`
	Errors []json.RawMessage `json:"errors"`
}

// parseNode reads the answer to nodeQuery. It returns the node, or why
// the answer is not usable.
func parseNode(raw []byte, id string) (*rules.Node, string) {
	var a nodeAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, "answer is not JSON"
	}
	if len(a.Errors) > 0 {
		return nil, "answer has errors"
	}
	if a.Data == nil || a.Data.Node == nil {
		return nil, "node not found"
	}
	n := a.Data.Node
	t := rules.NodeType(n.Typename)
	repo := ""
	switch t {
	case rules.NodeRepository:
		repo = n.NameWithOwner
	case rules.NodePullRequest, rules.NodeIssue, rules.NodeIssueComment:
		if n.Repository != nil {
			repo = n.Repository.NameWithOwner
		}
	default:
		// Not a type any mutation accepts. rules.Decide denies it.
		return &rules.Node{ID: id, Type: t}, ""
	}
	if repo == "" {
		return nil, "answer has no repo"
	}
	return &rules.Node{ID: id, Type: t, Repo: repo}, ""
}

// lookupNodes finds the repos behind the node ids of a query document.
// PullRequest ids come from the cache when they are in it. All other ids
// go upstream together in one call. It returns one node per id, in the
// order of ids. On failure the type and repo are empty, so rules.Decide
// denies. Every id writes a lookup line.
func (p *Proxy) lookupNodes(ctx context.Context, ids []string) []*rules.Node {
	types := typeNames(queryNodeTypes)
	out := make([]*rules.Node, len(ids))
	var ask []string
	askAt := map[string]int{}
	for i, id := range ids {
		if n, ok := p.nodes.get(id, queryNodeTypes); ok {
			p.log.printf("ghproxy: lookup nodes type=%s id=%s repo=%s cached", n.Type, clean(id), clean(n.Repo))
			out[i] = n
			continue
		}
		ask = append(ask, id)
		askAt[id] = i
	}
	if len(ask) == 0 {
		return out
	}
	nodes, why := p.askNodes(ctx, ask)
	for j, id := range ask {
		i := askAt[id]
		if why != "" {
			p.log.printf("ghproxy: lookup nodes type=%s id=%s failed: %s", types, clean(id), clean(why))
			out[i] = &rules.Node{ID: id}
			continue
		}
		n := nodes[j]
		switch {
		case n == nil:
			p.log.printf("ghproxy: lookup nodes type=%s id=%s failed: node not found", types, clean(id))
			out[i] = &rules.Node{ID: id}
		case !hasType(queryNodeTypes, n.Type):
			p.log.printf("ghproxy: lookup nodes type=%s id=%s failed: node is a %s", types, clean(id), clean(string(n.Type)))
			out[i] = n
		case n.Repo == "":
			p.log.printf("ghproxy: lookup nodes type=%s id=%s failed: answer has no repo", types, clean(id))
			out[i] = &rules.Node{ID: id}
		default:
			p.log.printf("ghproxy: lookup nodes type=%s id=%s repo=%s", n.Type, clean(id), clean(n.Repo))
			p.nodes.put(n)
			out[i] = n
		}
	}
	return out
}

// queryNodeTypes are the node types a query accepts.
var queryNodeTypes = []rules.NodeType{rules.NodeIssue, rules.NodePullRequest}

// askNodes sends the fixed nodes query for ids. It returns one node per
// id, nil for an id that was not found, or why the call failed.
func (p *Proxy) askNodes(ctx context.Context, ids []string) ([]*rules.Node, string) {
	raw, why := p.askGraphQL(ctx, nodesQuery, map[string]any{"ids": ids})
	if why != "" {
		return nil, why
	}
	return parseNodes(raw, ids)
}

// nodesAnswer is the shape of the answer to nodesQuery.
type nodesAnswer struct {
	Data *struct {
		Nodes []*struct {
			ID         string `json:"id"`
			Typename   string `json:"__typename"`
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
		} `json:"nodes"`
	} `json:"data"`
	Errors []json.RawMessage `json:"errors"`
}

// parseNodes reads the answer to nodesQuery. It returns one node per id,
// or why the answer is not usable. A node of a type the query does not
// name has no repo.
func parseNodes(raw []byte, ids []string) ([]*rules.Node, string) {
	var a nodesAnswer
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, "answer is not JSON"
	}
	if len(a.Errors) > 0 {
		return nil, "answer has errors"
	}
	if a.Data == nil || len(a.Data.Nodes) != len(ids) {
		return nil, "answer does not match the ids"
	}
	out := make([]*rules.Node, len(ids))
	asked := make(map[string]bool, len(ids))
	for _, id := range ids {
		asked[id] = true
	}
	// The answer is positional. GitHub keeps the order of the asked ids.
	// The answer is not matched by id, because the id format can differ
	// from the one asked. An answered id that equals another asked id
	// shows the order is off, and denies the whole batch. Otherwise a
	// PullRequest id would be cached with the wrong repo.
	for i, n := range a.Data.Nodes {
		if n == nil {
			continue
		}
		if n.ID != ids[i] && asked[n.ID] {
			return nil, "answer does not match the ids"
		}
		node := &rules.Node{ID: ids[i], Type: rules.NodeType(n.Typename)}
		if n.Repository != nil {
			node.Repo = n.Repository.NameWithOwner
		}
		out[i] = node
	}
	return out, ""
}

func hasType(types []rules.NodeType, t rules.NodeType) bool {
	for _, x := range types {
		if x == t {
			return true
		}
	}
	return false
}

func typeNames(types []rules.NodeType) string {
	s := make([]string, len(types))
	for i, t := range types {
		s[i] = string(t)
	}
	return strings.Join(s, ",")
}

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// TopologyNode is one CDN node of the tree, as lcsc writes it into
// streams.json ("topology"). ChainURLs are the node's health chain per
// stream at internal addresses: probed, never sent to browsers.
type TopologyNode struct {
	ID        string            `json:"id"`
	Level     int               `json:"level"`
	Parents   []string          `json:"parents,omitempty"`
	Streams   []string          `json:"streams"`
	Serve     string            `json:"serve,omitempty"`
	State     string            `json:"state,omitempty"`
	Managed   string            `json:"managed,omitempty"`
	ChainURLs map[string]string `json:"chain_urls,omitempty"`
}

// NodeStatus is what the page shows of a node.
type NodeStatus struct {
	ID      string   `json:"id"`
	Level   int      `json:"level"`
	Parents []string `json:"parents,omitempty"`
	Streams []string `json:"streams"`
	Serve   string   `json:"serve"`
	State   string   `json:"state"`
	Managed string   `json:"managed"`
	// Health per stream: "ok" (a health chain through the node reached the
	// live stream), "down" (its own chain failed) or "unknown" (not
	// reachable from here, e.g. it serves only the next level, and no chain
	// through it worked).
	Health map[string]string `json:"health"`
	// Path per stream, for nodes probed directly: the nodes the chain went
	// through, up to the origin ("e1", "s1", "core").
	Path map[string][]string `json:"path,omitempty"`
}

type TopologyStatus struct {
	Nodes       []NodeStatus `json:"nodes"`
	LastChecked string       `json:"last_checked,omitempty"`
}

const chainHeader = "X-LCS-Chain"

type chainResult struct {
	ok   bool
	path []string
}

func validateTopology(nodes []TopologyNode) error {
	ids := map[string]bool{}
	for i, n := range nodes {
		if !validID.MatchString(n.ID) || ids[n.ID] {
			return fmt.Errorf("topology node %d: id must be unique and only have a-z, 0-9, -", i)
		}
		ids[n.ID] = true
		if n.Level < 1 {
			return fmt.Errorf("topology node %s: level must be >= 1", n.ID)
		}
		for s, u := range n.ChainURLs {
			if p, err := url.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") {
				return fmt.Errorf("topology node %s: invalid chain URL for %s", n.ID, s)
			}
		}
	}
	for _, n := range nodes {
		for _, p := range n.Parents {
			if !ids[p] {
				return fmt.Errorf("topology node %s: unknown parent %s", n.ID, p)
			}
		}
	}
	return nil
}

// parseChain turns "e1, s1, core" into its node names. A push receiver
// calls itself "<id> (push)"; a core that refuses a node adds a note in
// parentheses too.
func parseChain(h string) []string {
	var path []string
	for _, part := range strings.Split(h, ",") {
		part = strings.TrimSpace(part)
		if i := strings.Index(part, " ("); i >= 0 {
			part = strings.TrimSpace(part[:i])
		}
		if part != "" {
			path = append(path, part)
		}
	}
	return path
}

func (c *Checker) probeChain(ctx context.Context, u string) chainResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return chainResult{}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return chainResult{}
	}
	resp.Body.Close()
	return chainResult{ok: resp.StatusCode == http.StatusOK, path: parseChain(resp.Header.Get(chainHeader))}
}

// UpdateTopology probes the health chain of every node that has chain URLs
// and derives the health of the others from the chains that pass through
// them.
func (c *Checker) UpdateTopology(ctx context.Context) {
	c.cfgMu.RLock()
	nodes := c.cfg.Topology
	enabled := c.cfg.ShowTopology != nil && *c.cfg.ShowTopology
	c.cfgMu.RUnlock()
	if !enabled || len(nodes) == 0 {
		c.mu.Lock()
		c.topology = TopologyStatus{Nodes: []NodeStatus{}}
		c.mu.Unlock()
		return
	}

	type key struct{ node, stream string }
	results := map[key]chainResult{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range nodes {
		for s, u := range n.ChainURLs {
			wg.Add(1)
			go func(k key, u string) {
				defer wg.Done()
				r := c.probeChain(ctx, u)
				mu.Lock()
				results[k] = r
				mu.Unlock()
			}(key{n.ID, s}, u)
		}
	}
	wg.Wait()

	// Every node on a working chain works for that stream.
	works := map[key]bool{}
	for k, r := range results {
		if r.ok {
			for _, id := range r.path {
				works[key{id, k.stream}] = true
			}
		}
	}
	st := TopologyStatus{Nodes: make([]NodeStatus, 0, len(nodes)), LastChecked: time.Now().Format(time.RFC3339)}
	for _, n := range nodes {
		ns := NodeStatus{
			ID: n.ID, Level: n.Level, Parents: n.Parents, Streams: n.Streams,
			Serve: or(n.Serve, "any"), State: or(n.State, "active"), Managed: or(n.Managed, "local"),
			Health: map[string]string{},
		}
		for _, s := range n.Streams {
			k := key{n.ID, s}
			r, probed := results[k]
			switch {
			case works[k]:
				ns.Health[s] = "ok"
			case probed:
				ns.Health[s] = "down"
			default:
				ns.Health[s] = "unknown"
			}
			if probed {
				if ns.Path == nil {
					ns.Path = map[string][]string{}
				}
				ns.Path[s] = r.path
			}
		}
		st.Nodes = append(st.Nodes, ns)
	}
	c.mu.Lock()
	c.topology = st
	c.mu.Unlock()
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// Topology returns the last result, or false if the page does not show it.
func (c *Checker) Topology() (TopologyStatus, bool) {
	if !c.showTopology() {
		return TopologyStatus{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.topology, true
}

func (c *Checker) showTopology() bool {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	return c.cfg.ShowTopology != nil && *c.cfg.ShowTopology && len(c.cfg.Topology) > 0
}

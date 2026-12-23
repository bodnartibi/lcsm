package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// chainNode answers /<stream>/health/chain like an lccdn node.
func chainNode(t *testing.T, status int, chain string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/health/chain") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set(chainHeader, chain)
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func topologyChecker(t *testing.T, show bool, nodes []TopologyNode) *Checker {
	t.Helper()
	cfg := Config{Streams: []StreamConfig{{ID: "one", Name: "One", URL: "http://127.0.0.1:1/playlist.m3u8"}},
		CheckIntervalSeconds: 30, Topology: nodes, ShowTopology: &show}
	data, _ := json.Marshal(cfg)
	parsed, err := parseConfig(data)
	if err != nil {
		t.Fatal(err)
	}
	return NewChecker(parsed)
}

func TestTopologyHealthFromChains(t *testing.T) {
	ok := chainNode(t, http.StatusOK, "e1, s1, core")
	broken := chainNode(t, http.StatusBadGateway, "e2, s2,")
	c := topologyChecker(t, true, []TopologyNode{
		{ID: "s1", Level: 1, Streams: []string{"one"}, Serve: "allow"},
		{ID: "s2", Level: 1, Streams: []string{"one"}, Serve: "allow"},
		{ID: "s3", Level: 1, Streams: []string{"one"}, Serve: "allow"},
		{ID: "e1", Level: 2, Parents: []string{"s1"}, Streams: []string{"one"}, ChainURLs: map[string]string{"one": ok.URL + "/one/health/chain"}},
		{ID: "e2", Level: 2, Parents: []string{"s2"}, Streams: []string{"one"}, ChainURLs: map[string]string{"one": broken.URL + "/one/health/chain"}},
	})
	c.UpdateTopology(context.Background())
	st, shown := c.Topology()
	if !shown || len(st.Nodes) != 5 {
		t.Fatalf("topology not shown or wrong: %v %+v", shown, st)
	}
	want := map[string]string{"s1": "ok", "e1": "ok", "e2": "down", "s2": "unknown", "s3": "unknown"}
	for _, n := range st.Nodes {
		if n.Health["one"] != want[n.ID] {
			t.Errorf("%s: health %q, want %q", n.ID, n.Health["one"], want[n.ID])
		}
	}
	e1 := st.Nodes[3]
	if strings.Join(e1.Path["one"], ">") != "e1>s1>core" || e1.Serve != "any" || e1.State != "active" || e1.Managed != "local" {
		t.Errorf("e1: %+v", e1)
	}
}

func TestParseChain(t *testing.T) {
	for in, want := range map[string]string{
		"e1, s1, core":                        "e1>s1>core",
		"e1, s1,":                             "e1>s1",
		"lccdn, one-cdn1 (push)":              "lccdn>one-cdn1",
		"s1, core (does not trust this node)": "s1>core",
		"":                                    "",
	} {
		if got := strings.Join(parseChain(in), ">"); got != want {
			t.Errorf("parseChain(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTopologyIsHiddenByDefault(t *testing.T) {
	n := []TopologyNode{{ID: "s1", Level: 1, Streams: []string{"one"}}}
	c := topologyChecker(t, false, n)
	srv := httptest.NewServer(newMux(context.Background(), c, nil))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/topology")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || c.Status().Topology {
		t.Errorf("hidden topology: status %d, flag %v", resp.StatusCode, c.Status().Topology)
	}
}

func TestTopologyDoesNotLeakAddresses(t *testing.T) {
	node := chainNode(t, http.StatusOK, "e1, core")
	c := topologyChecker(t, true, []TopologyNode{
		{ID: "e1", Level: 1, Streams: []string{"one"}, ChainURLs: map[string]string{"one": node.URL + "/one/health/chain"}},
	})
	c.UpdateTopology(context.Background())
	srv := httptest.NewServer(newMux(context.Background(), c, nil))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/topology")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		body.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if resp.StatusCode != http.StatusOK || strings.Contains(body.String(), "127.0.0.1") || strings.Contains(body.String(), "chain_urls") ||
		!strings.Contains(body.String(), `"health":{"one":"ok"}`) || !c.Status().Topology {
		t.Errorf("topology answer: %d %s", resp.StatusCode, body.String())
	}
}

func TestTopologyIsValidated(t *testing.T) {
	for name, cfg := range map[string]string{
		"duplicate id":   `{"streams":[],"topology":[{"id":"a","level":1,"streams":[]},{"id":"a","level":1,"streams":[]}]}`,
		"bad id":         `{"streams":[],"topology":[{"id":"A b","level":1,"streams":[]}]}`,
		"level 0":        `{"streams":[],"topology":[{"id":"a","level":0,"streams":[]}]}`,
		"unknown parent": `{"streams":[],"topology":[{"id":"a","level":2,"parents":["x"],"streams":[]}]}`,
		"bad chain url":  `{"streams":[],"topology":[{"id":"a","level":1,"streams":["one"],"chain_urls":{"one":"ftp://x"}}]}`,
	} {
		if _, err := parseConfig([]byte(cfg)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

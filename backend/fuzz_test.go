package main

import (
	"strings"
	"testing"
)

// streams.json comes from lcsc but may be edited by hand: parseConfig must
// refuse what it cannot use, and what it accepts must hold its promises.
func FuzzParseConfig(f *testing.F) {
	for _, seed := range []string{
		`{"streams": [{"id": "a", "name": "A", "url": "http://x/a.m3u8"}]}`,
		`{"streams": [{"id": "a", "name": "A", "play_urls": ["https://c/a.m3u8"], "check_urls": ["http://10.0.0.2/a.m3u8"],
		  "player": {"live_sync_segments": 2, "max_latency_segments": 5, "catch_up_rate": 1.2}}], "check_interval_seconds": 3}`,
		`{"streams": [{"id": "a"}, {"id": "a"}]}`,
		`{"streams": [{"player": {"live_sync_segments": 0, "catch_up_rate": 9}}]}`,
		`{"show_viewers": false, "chat": true, "show_topology": true, "streams": []}`,
		`[]`, `null`, `{`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		cfg, err := parseConfig(data)
		if err != nil {
			return
		}
		if cfg.CheckIntervalSeconds <= 0 {
			t.Fatal("no check interval")
		}
		ids := map[string]bool{}
		for _, s := range cfg.Streams {
			if s.ID != "" {
				if ids[s.ID] || !validID.MatchString(s.ID) {
					t.Fatalf("id %q accepted twice or invalid", s.ID)
				}
				ids[s.ID] = true
			}
			if len(s.PlayURLs) > 0 && s.ID == "" {
				t.Fatal("play_urls without an id")
			}
			if p := s.Player; p != nil {
				if p.validate() != nil {
					t.Fatalf("accepted player settings fail validation: %+v", *p)
				}
				if p.CatchUpRate != 0 && (p.CatchUpRate < 1 || p.CatchUpRate > 2) {
					t.Fatalf("catch_up_rate %v accepted", p.CatchUpRate)
				}
			}
		}
		_ = NewChecker(cfg)
	})
}

// X-LCS-Chain comes from the nodes: any header gives a list of names
// without separators or notes.
func FuzzParseChain(f *testing.F) {
	for _, s := range []string{"e1, s1, core", "e1, l1 (push)", "core (refused: not trusted)", ",,", "", " ( "} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, h string) {
		for _, name := range parseChain(h) {
			if name == "" || strings.Contains(name, ",") || strings.Contains(name, " (") || name != strings.TrimSpace(name) {
				t.Fatalf("parseChain(%q) gave %q", h, name)
			}
		}
	})
}

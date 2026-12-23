package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// hlsServer serves a master playlist and a variant whose media sequence is
// read from seq on each request.
func hlsServer(seq *atomic.Int64, ended *atomic.Bool) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/playlist.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000\nstream_0.m3u8\n")
		case "/stream_0.m3u8":
			fmt.Fprintf(w, "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXTINF:2.0,\nseg.ts\n", seq.Load())
			if ended.Load() {
				fmt.Fprint(w, "#EXT-X-ENDLIST\n")
			}
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestProbe(t *testing.T) {
	var seq atomic.Int64
	var ended atomic.Bool
	srv := hlsServer(&seq, &ended)
	defer srv.Close()

	c := NewChecker(Config{CheckIntervalSeconds: 30})
	s := StreamConfig{Name: "s", URL: "http://public.example/playlist.m3u8", CheckURL: srv.URL + "/playlist.m3u8"}
	ctx := context.Background()

	target := s.CheckURL
	if ok, reason := c.probeURL(ctx, target); !ok {
		t.Fatalf("live stream reported offline: %s", reason)
	}

	// Same sequence, but not for long: still live.
	if ok, _ := c.probeURL(ctx, target); !ok {
		t.Error("stream should stay live within staleAfter")
	}

	// Pretend the sequence was last seen changing long ago.
	c.lastSeq[target] = seqState{seq: "0", changed: time.Now().Add(-2 * staleAfter)}
	if ok, reason := c.probeURL(ctx, target); ok || reason == "" {
		t.Error("stale playlist reported live")
	}

	seq.Store(5)
	if ok, _ := c.probeURL(ctx, target); !ok {
		t.Error("advancing playlist reported offline")
	}

	ended.Store(true)
	if ok, _ := c.probeURL(ctx, target); ok {
		t.Error("ended playlist reported live")
	}

	if ok, _ := c.probeURL(ctx, srv.URL+"/missing.m3u8"); ok {
		t.Error("404 reported live")
	}
}

func TestStatusDoesNotLeakCheckURL(t *testing.T) {
	var seq atomic.Int64
	var ended atomic.Bool
	srv := hlsServer(&seq, &ended)
	defer srv.Close()

	c := NewChecker(Config{Streams: []StreamConfig{{Name: "a", URL: "http://public/x.m3u8", CheckURL: srv.URL + "/playlist.m3u8"}}})
	c.Update(context.Background())

	rec := httptest.NewRecorder()
	newMux(context.Background(), c, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"available":true`) || strings.Contains(body, srv.URL) {
		t.Errorf("unexpected status body: %s", body)
	}
}

func TestRefreshIsRateLimited(t *testing.T) {
	c := NewChecker(Config{})
	mux := newMux(context.Background(), c, nil)
	codes := []int{}
	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/refresh", nil))
		codes = append(codes, rec.Code)
		time.Sleep(20 * time.Millisecond)
	}
	if codes[0] != http.StatusAccepted || codes[1] != http.StatusTooManyRequests || codes[2] != http.StatusTooManyRequests {
		t.Errorf("refresh codes = %v", codes)
	}
}

func TestStreamIsLiveIfAnySourceIsLive(t *testing.T) {
	var seq atomic.Int64
	var ended atomic.Bool
	srv := hlsServer(&seq, &ended)
	defer srv.Close()

	c := NewChecker(Config{})
	s := StreamConfig{
		Name: "s", URL: "http://core.public/playlist.m3u8",
		CheckURLs: []string{srv.URL + "/playlist.m3u8", srv.URL + "/dead-cdn.m3u8"},
	}
	st, _ := c.probe(context.Background(), s)
	if !st.Available || st.SourcesUp != 1 || st.SourcesAll != 2 || st.Reason != "" {
		t.Errorf("one of two CDNs live: got %+v", st)
	}

	ended.Store(true)
	st, _ = c.probe(context.Background(), s)
	if st.Available || st.SourcesUp != 0 || st.Reason == "" {
		t.Errorf("no CDN live: got %+v", st)
	}
	if st.URL != "http://core.public/playlist.m3u8" {
		t.Errorf("played URL must stay the core URL, got %q", st.URL)
	}
}

// lcsc adds a CDN by rewriting streams.json; the backend picks it up
// without a restart and reports the new number of sources.
func TestConfigReloadAddsCDN(t *testing.T) {
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:1\n#EXTINF:2,\nseg.ts\n")
	}))
	defer live.Close()

	write := func(path string, checkURLs ...string) {
		cfg := Config{CheckIntervalSeconds: 30, Streams: []StreamConfig{{Name: "s", URL: "http://public/p.m3u8", CheckURLs: checkURLs}}}
		data, _ := json.Marshal(cfg)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "streams.json")
	write(path, live.URL+"/a.m3u8")
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := NewChecker(cfg)
	c.Update(ctx)
	go watchConfig(ctx, path, 20*time.Millisecond, func(n Config) { c.SetConfig(ctx, n) })

	os.WriteFile(path, []byte("{not json"), 0o644) // ignored
	time.Sleep(100 * time.Millisecond)
	write(path, live.URL+"/a.m3u8", live.URL+"/b.m3u8")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := c.Status(); len(st.Streams) == 1 && st.Streams[0].SourcesAll == 2 {
			if st.Streams[0].SourcesUp != 2 || !st.Streams[0].Available {
				t.Errorf("unexpected status after reload: %+v", st.Streams[0])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("reload not applied: %+v", c.Status())
}

// Push mode: no core to play from. The browser gets /api/play/<id>, which
// redirects viewers round-robin to the CDNs that are live.
func TestPlayRedirectsToLiveCDNs(t *testing.T) {
	var seq atomic.Int64
	var up, down atomic.Bool
	cdn1, cdn2 := hlsServer(&seq, &up), hlsServer(&seq, &down)
	defer cdn1.Close()
	defer cdn2.Close()
	const url1, url2 = "http://cdn.example:8081/playlist.m3u8", "http://cdn.example:8082/playlist.m3u8"

	c := NewChecker(Config{Streams: []StreamConfig{{
		ID: "one", Name: "One",
		PlayURLs:  []string{url1, url2},
		CheckURLs: []string{cdn1.URL + "/playlist.m3u8", cdn2.URL + "/playlist.m3u8"},
	}}})
	h := newMux(context.Background(), c, nil)
	get := func(path string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Header().Get("Access-Control-Allow-Origin") != "*" && w.Code == http.StatusTemporaryRedirect {
			t.Error("redirect has no CORS header")
		}
		return w.Code, w.Header().Get("Location")
	}

	if code, _ := get("/api/play/one"); code != http.StatusNotFound {
		t.Errorf("before the first check: HTTP %d, want 404", code)
	}
	c.Update(context.Background())
	if got := c.Status().Streams[0].URL; got != "/api/play/one" {
		t.Errorf("stream URL = %q", got)
	}
	seen := map[string]int{}
	for i := 0; i < 4; i++ {
		code, loc := get("/api/play/one")
		if code != http.StatusTemporaryRedirect {
			t.Fatalf("HTTP %d, want 307", code)
		}
		seen[loc]++
	}
	if seen[url1] != 2 || seen[url2] != 2 {
		t.Errorf("not round-robin: %v", seen)
	}

	down.Store(true) // the second CDN is no longer live
	c.Update(context.Background())
	for i := 0; i < 3; i++ {
		if _, loc := get("/api/play/one"); loc != url1 {
			t.Errorf("sent to %q, want the live CDN", loc)
		}
	}
	if code, _ := get("/api/play/unknown"); code != http.StatusNotFound {
		t.Errorf("unknown stream: HTTP %d, want 404", code)
	}
}

func TestPlayURLsAreValidated(t *testing.T) {
	for name, streams := range map[string]string{
		"no id":          `{"name":"a","play_urls":["http://x/p"],"check_urls":["http://y/p"]}`,
		"bad id":         `{"id":"../x","name":"a","play_urls":["http://x/p"],"check_urls":["http://y/p"]}`,
		"length differs": `{"id":"a","name":"a","play_urls":["http://x/p","http://z/p"],"check_urls":["http://y/p"]}`,
		"bad scheme":     `{"id":"a","name":"a","play_urls":["javascript:1"],"check_urls":["http://y/p"]}`,
		"nothing":        `{"id":"a","name":"a"}`,
		"duplicate id": `{"id":"a","name":"a","play_urls":["http://x/p"],"check_urls":["http://y/p"]},
			{"id":"a","name":"b","play_urls":["http://x/p"],"check_urls":["http://y/p"]}`,
	} {
		if _, err := parseConfig([]byte(`{"streams":[` + streams + `]}`)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPlayerSettings(t *testing.T) {
	cfg, err := parseConfig([]byte(`{"streams": [
		{"name": "a", "url": "http://x/a.m3u8", "player": {"live_sync_segments": 2, "max_latency_segments": 5, "catch_up_rate": 1.2}},
		{"name": "b", "url": "http://x/b.m3u8"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Streams[0].Player; p == nil || p.LiveSyncSegments != 2 || p.MaxLatencySegments != 5 || p.CatchUpRate != 1.2 {
		t.Errorf("player settings = %+v", p)
	}

	// The page gets them with the stream; a stream without them has none.
	c := NewChecker(cfg)
	a, _ := c.probe(context.Background(), cfg.Streams[0])
	b, _ := c.probe(context.Background(), cfg.Streams[1])
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if !strings.Contains(string(ja), `"player":{"live_sync_segments":2,"max_latency_segments":5,"catch_up_rate":1.2}`) {
		t.Errorf("stream a: %s", ja)
	}
	if strings.Contains(string(jb), "player") {
		t.Errorf("stream b has player settings: %s", jb)
	}

	for name, player := range map[string]string{
		"sync too small":         `{"live_sync_segments": -1}`,
		"sync too large":         `{"live_sync_segments": 11}`,
		"max not above sync":     `{"live_sync_segments": 4, "max_latency_segments": 4}`,
		"max not above default":  `{"max_latency_segments": 3}`,
		"max too large":          `{"max_latency_segments": 61}`,
		"catch up rate too low":  `{"catch_up_rate": 0.5}`,
		"catch up rate too high": `{"catch_up_rate": 2.5}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig([]byte(`{"streams": [{"name": "a", "url": "http://x/a.m3u8", "player": ` + player + `}]}`))
			if err == nil || !strings.Contains(err.Error(), "player.") {
				t.Errorf("not rejected: %v", err)
			}
		})
	}
}

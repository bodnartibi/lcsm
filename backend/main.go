// lcsm-backend checks which HLS streams are live and serves the result to
// the lcsm web UI.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// StreamConfig is one entry of streams.json. URL is what the browser
// plays (in the lcsc cluster: the core, which redirects each viewer to a
// healthy CDN). CheckURLs (optional) are what the backend probes instead,
// e.g. every CDN of the stream at an address that is only reachable inside
// the Docker network. CheckURL is the older single-URL form.
//
// Without a core that viewers can reach (push mode), PlayURLs lists the
// public playlist URLs of the CDNs, in the order of CheckURLs. The browser
// then plays /api/play/<ID>, which redirects each viewer to a live CDN.
type StreamConfig struct {
	ID          string   `json:"id,omitempty"`
	Name        string   `json:"name"`
	URL         string   `json:"url,omitempty"`
	PlayURLs    []string `json:"play_urls,omitempty"`
	CheckURLs   []string `json:"check_urls,omitempty"`
	CheckURL    string   `json:"check_url,omitempty"`
	Description string   `json:"description"`
	// Player: how far behind live the page plays this stream.
	Player *PlayerSettings `json:"player,omitempty"`
}

// PlayerSettings tune the delay of the player (hls.js); unset fields keep
// its defaults. Counted in segments of the stream.
type PlayerSettings struct {
	// LiveSyncSegments: how far behind the newest segment playback starts
	// and stays (hls.js default 3).
	LiveSyncSegments int `json:"live_sync_segments,omitempty"`
	// MaxLatencySegments: falling further behind than this jumps back to
	// the live sync point (default: never).
	MaxLatencySegments int `json:"max_latency_segments,omitempty"`
	// CatchUpRate: up to this playback speed is used to get back to the
	// live sync point after a stall (1 = never faster, the default).
	CatchUpRate float64 `json:"catch_up_rate,omitempty"`
}

func (p *PlayerSettings) validate() error {
	if p == nil {
		return nil
	}
	if p.LiveSyncSegments < 0 || p.LiveSyncSegments > 10 {
		return fmt.Errorf("player.live_sync_segments must be 1-10")
	}
	liveSync := p.LiveSyncSegments
	if liveSync == 0 {
		liveSync = 3
	}
	if p.MaxLatencySegments != 0 && (p.MaxLatencySegments <= liveSync || p.MaxLatencySegments > 60) {
		return fmt.Errorf("player.max_latency_segments must be more than live_sync_segments (%d) and at most 60", liveSync)
	}
	if p.CatchUpRate != 0 && (p.CatchUpRate < 1 || p.CatchUpRate > 2) {
		return fmt.Errorf("player.catch_up_rate must be between 1 and 2")
	}
	return nil
}

// targets returns the URLs to probe for this stream.
func (s StreamConfig) targets() []string {
	t := append([]string(nil), s.CheckURLs...)
	if s.CheckURL != "" {
		t = append(t, s.CheckURL)
	}
	if len(t) == 0 {
		t = []string{s.URL}
	}
	return t
}

// playURL is what the browser plays.
func (s StreamConfig) playURL() string {
	if len(s.PlayURLs) > 0 {
		return "/api/play/" + s.ID
	}
	return s.URL
}

type Config struct {
	Streams              []StreamConfig `json:"streams"`
	CheckIntervalSeconds int            `json:"check_interval_seconds"`
	// ShowViewers: count viewers and show the count to everyone (default true).
	ShowViewers *bool `json:"show_viewers,omitempty"`
	// Chat: one chat per stream that has an id (default true).
	Chat *bool `json:"chat,omitempty"`
	// Topology: the tree of CDN nodes (lcsc cdn_nodes), shown read-only on
	// the page when ShowTopology is true (default false).
	Topology     []TopologyNode `json:"topology,omitempty"`
	ShowTopology *bool          `json:"show_topology,omitempty"`
}

// Stream is the public status of one stream. Check URLs are internal and
// are not sent to browsers; only how many of them are live.
type Stream struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
	Reason      string `json:"reason,omitempty"`
	SourcesUp   int    `json:"sources_up"`
	SourcesAll  int    `json:"sources_total"`
	Viewers     *int   `json:"viewers,omitempty"`
	LastChecked string `json:"last_checked"`
	// Player: the delay settings of the stream, for the page.
	Player *PlayerSettings `json:"player,omitempty"`
}

type StreamStatus struct {
	Streams     []Stream `json:"streams"`
	LastUpdated string   `json:"last_updated"`
	Chat        bool     `json:"chat"`
	// Topology: /api/topology has the tree of CDN nodes.
	Topology bool `json:"topology"`
}

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

type seqState struct {
	seq     string
	changed time.Time
}

const (
	// staleAfter: a live playlist's media sequence advances every segment.
	staleAfter         = 30 * time.Second
	maxPlaylistBytes   = 1 << 20
	minRefreshInterval = 5 * time.Second
)

type Checker struct {
	cfgMu  sync.RWMutex
	cfg    Config
	client *http.Client

	viewers *Viewers
	chat    *Chat

	mu       sync.RWMutex
	status   StreamStatus
	topology TopologyStatus
	// lastSeq remembers the media sequence per probed URL, to tell a live
	// playlist from a stale one that is still being served.
	lastSeq map[string]seqState
	// live lists the play URLs per stream ID whose CDN passed the last
	// check; next is the round-robin position.
	live map[string][]string
	next map[string]int

	refreshing  atomic.Bool
	lastRefresh atomic.Int64
}

func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("failed to read config file: %w", err)
	}
	return parseConfig(data)
}

func parseConfig(data []byte) (Config, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("failed to parse config file: %w", err)
	}
	if cfg.CheckIntervalSeconds <= 0 {
		cfg.CheckIntervalSeconds = 30
	}
	ids := map[string]bool{}
	for i, s := range cfg.Streams {
		if s.ID != "" || len(s.PlayURLs) > 0 {
			if !validID.MatchString(s.ID) || ids[s.ID] {
				return cfg, fmt.Errorf("stream %d (%s): id must be unique and only have a-z, 0-9, - (play_urls need one)", i, s.Name)
			}
			ids[s.ID] = true
		}
		if len(s.PlayURLs) > 0 {
			if len(s.CheckURLs) != len(s.PlayURLs) {
				return cfg, fmt.Errorf("stream %d (%s): play_urls and check_urls must have the same length", i, s.Name)
			}
		}
		for _, u := range append(append([]string{s.URL}, s.PlayURLs...), s.targets()...) {
			if u == "" {
				continue
			}
			if p, err := url.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") {
				return cfg, fmt.Errorf("stream %d (%s): invalid URL %q", i, s.Name, u)
			}
		}
		if s.URL == "" && len(s.PlayURLs) == 0 {
			return cfg, fmt.Errorf("stream %d (%s): url or play_urls is required", i, s.Name)
		}
		if err := s.Player.validate(); err != nil {
			return cfg, fmt.Errorf("stream %d (%s): %w", i, s.Name, err)
		}
	}
	if err := validateTopology(cfg.Topology); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func NewChecker(cfg Config) *Checker {
	return &Checker{
		cfg:     cfg,
		client:  &http.Client{Timeout: 5 * time.Second},
		viewers: NewViewers(),
		chat:    NewChat(),
		lastSeq: map[string]seqState{},
		live:    map[string][]string{},
		next:    map[string]int{},
	}
}

// fetchPlaylist GETs an m3u8 and returns its lines.
func (c *Checker) fetchPlaylist(ctx context.Context, u string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	// Not a viewer: CDN nodes leave it out of their viewer count.
	req.Header.Set("X-LCS-Probe", "lcsm")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var lines []string
	sc := bufio.NewScanner(io.LimitReader(resp.Body, maxPlaylistBytes))
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(lines) == 0 || lines[0] != "#EXTM3U" {
		return nil, errors.New("not an HLS playlist")
	}
	return lines, nil
}

// probe checks all sources of a stream concurrently. The stream is
// available if at least one source is live. The second result lists the
// play URLs of the live sources.
func (c *Checker) probe(ctx context.Context, s StreamConfig) (Stream, []string) {
	targets := s.targets()
	results := make([]string, len(targets)) // "" = live, otherwise reason
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(i int, t string) {
			defer wg.Done()
			if ok, reason := c.probeURL(ctx, t); !ok {
				results[i] = reason
			}
		}(i, t)
	}
	wg.Wait()

	var live []string
	st := Stream{ID: s.ID, Name: s.Name, URL: s.playURL(), Description: s.Description, SourcesAll: len(targets), Player: s.Player}

	for i, r := range results {
		if r == "" {
			st.SourcesUp++
			if i < len(s.PlayURLs) {
				live = append(live, s.PlayURLs[i])
			}
		} else if st.Reason == "" {
			st.Reason = r
		}
	}
	st.Available = st.SourcesUp > 0
	if st.Available {
		st.Reason = ""
	}
	return st, live
}

// Pick returns the play URL of the next live CDN of a stream
// (round-robin), or "" if none is live or the stream is unknown.
func (c *Checker) Pick(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	urls := c.live[id]
	if len(urls) == 0 {
		return ""
	}
	i := c.next[id] % len(urls)
	c.next[id] = i + 1
	return urls[i]
}

// probeURL checks that one playlist is live: the master playlist and its
// first variant must load, the variant must not be ended, and its media
// sequence must have moved within staleAfter.
func (c *Checker) probeURL(ctx context.Context, target string) (bool, string) {
	lines, err := c.fetchPlaylist(ctx, target)
	if err != nil {
		return false, err.Error()
	}

	media := lines
	for i, l := range lines {
		if strings.HasPrefix(l, "#EXT-X-STREAM-INF") && i+1 < len(lines) {
			base, _ := url.Parse(target)
			ref, err := url.Parse(lines[i+1])
			if err != nil {
				return false, "invalid variant URI"
			}
			if media, err = c.fetchPlaylist(ctx, base.ResolveReference(ref).String()); err != nil {
				return false, "variant: " + err.Error()
			}
			break
		}
	}

	seq := ""
	for _, l := range media {
		if l == "#EXT-X-ENDLIST" {
			return false, "stream ended"
		}
		if v, ok := strings.CutPrefix(l, "#EXT-X-MEDIA-SEQUENCE:"); ok {
			seq = v
		}
	}

	now := time.Now()
	c.mu.Lock()
	prev, seen := c.lastSeq[target]
	if !seen || prev.seq != seq {
		c.lastSeq[target] = seqState{seq: seq, changed: now}
	}
	c.mu.Unlock()

	if seen && seq != "" && seq == prev.seq && now.Sub(prev.changed) > staleAfter {
		return false, "playlist is not advancing (stale)"
	}
	return true, ""
}

// Update checks all streams concurrently, then swaps in the result. The
// lock is only held for the swap, so /api/status never waits on network I/O.
func (c *Checker) Update(ctx context.Context) {
	now := time.Now().Format(time.RFC3339)
	c.cfgMu.RLock()
	cfgStreams := c.cfg.Streams
	c.cfgMu.RUnlock()
	streams := make([]Stream, len(cfgStreams))
	liveURLs := make([][]string, len(cfgStreams))

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.UpdateTopology(ctx)
	}()
	for i, s := range cfgStreams {
		wg.Add(1)
		go func(i int, s StreamConfig) {
			defer wg.Done()
			streams[i], liveURLs[i] = c.probe(ctx, s)
			streams[i].LastChecked = now
		}(i, s)
	}
	wg.Wait()

	c.mu.Lock()
	prev := c.status.Streams
	c.status = StreamStatus{Streams: streams, LastUpdated: now}
	c.live = map[string][]string{}
	for i, s := range cfgStreams {
		if len(liveURLs[i]) > 0 {
			c.live[s.ID] = liveURLs[i]
		}
	}
	c.mu.Unlock()
	c.lastRefresh.Store(time.Now().UnixNano())

	for i, s := range streams {
		if i >= len(prev) || prev[i].Available != s.Available || prev[i].SourcesUp != s.SourcesUp {
			log.Printf("Stream %q: available=%v sources=%d/%d %s", s.Name, s.Available, s.SourcesUp, s.SourcesAll, s.Reason)
		}
	}
}

// SetConfig replaces the stream list while running (config reload), e.g.
// when lcsc adds or removes CDNs, and checks the new list right away. The
// check interval only changes on restart.
func (c *Checker) SetConfig(ctx context.Context, cfg Config) {
	c.cfgMu.Lock()
	c.cfg.Streams = cfg.Streams
	c.cfg.ShowViewers = cfg.ShowViewers
	c.cfg.Chat = cfg.Chat
	c.cfg.Topology = cfg.Topology
	c.cfg.ShowTopology = cfg.ShowTopology
	c.cfgMu.Unlock()
	log.Printf("Config reloaded: %d streams", len(cfg.Streams))
	go c.Update(ctx)
}

func (c *Checker) Run(ctx context.Context) {
	c.cfgMu.RLock()
	interval := c.cfg.CheckIntervalSeconds
	c.cfgMu.RUnlock()
	ticker := time.NewTicker(time.Duration(interval) * time.Second)
	defer ticker.Stop()
	for {
		c.Update(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// TriggerRefresh starts an asynchronous update unless one is running or
// one finished less than minRefreshInterval ago.
func (c *Checker) TriggerRefresh(ctx context.Context) bool {
	if time.Since(time.Unix(0, c.lastRefresh.Load())) < minRefreshInterval {
		return false
	}
	if !c.refreshing.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer c.refreshing.Store(false)
		c.Update(ctx)
	}()
	return true
}

// Status returns the result of the last check with the current viewer counts.
func (c *Checker) Status() StreamStatus {
	c.mu.RLock()
	st := c.status
	c.mu.RUnlock()
	st.Chat = c.chatEnabled()
	st.Topology = c.showTopology()
	if !c.showViewers() {
		return st
	}
	counts := c.viewers.Counts()
	st.Streams = append([]Stream(nil), st.Streams...) // c.status is shared
	for i, s := range st.Streams {
		if s.ID != "" {
			n := counts[s.ID]
			st.Streams[i].Viewers = &n
		}
	}
	return st
}

func (c *Checker) showViewers() bool {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	return c.cfg.ShowViewers == nil || *c.cfg.ShowViewers
}

func (c *Checker) chatEnabled() bool {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	return c.cfg.Chat == nil || *c.cfg.Chat
}

func (c *Checker) streamIDs() []string {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	var ids []string
	for _, s := range c.cfg.Streams {
		if s.ID != "" {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

func (c *Checker) hasStream(id string) bool {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	for _, s := range c.cfg.Streams {
		if id != "" && s.ID == id {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newMux(ctx context.Context, c *Checker, metrics []netip.Prefix) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/metrics", handleMetrics(c, metrics))
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, c.Status())
	})
	// Sends a viewer to a live CDN. The player follows the redirect and
	// loads everything else from that CDN.
	mux.HandleFunc("/api/play/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		target := c.Pick(strings.TrimPrefix(r.URL.Path, "/api/play/"))
		if target == "" {
			http.Error(w, "Stream is offline", http.StatusNotFound)
			return
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/api/topology", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		t, ok := c.Topology()
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, t)
	})
	mux.HandleFunc("/api/viewers", handleViewers(c))
	mux.HandleFunc("/api/chat/", handleChat(ctx, c))
	mux.HandleFunc("/api/refresh", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if c.TriggerRefresh(ctx) {
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "refresh initiated"})
		} else {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"status": "refresh already running or too recent"})
		}
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "healthy"})
	})
	return corsMiddleware(mux)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "chat" {
		os.Exit(adminCommand(adminSocket, os.Args[2:], os.Stdout, os.Stderr))
	}
	configPath := os.Getenv("LCSM_CONFIG_PATH")
	if configPath == "" {
		configPath = "/etc/lcsm/streams.json"
	}
	port := os.Getenv("LCSM_PORT")
	if port == "" {
		port = "8090"
	}

	log.Printf("Loading configuration from %s", configPath)
	cfg, err := loadConfig(configPath)
	if err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}
	log.Printf("Loaded %d streams, check interval: %d seconds", len(cfg.Streams), cfg.CheckIntervalSeconds)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	metrics, err := metricsPrefixes()
	if err != nil {
		log.Fatalf("LCSM_METRICS_ALLOW: %v", err)
	}
	checker := NewChecker(cfg)
	go checker.Run(ctx)
	go serveAdmin(ctx, checker, adminSocket)
	go watchConfig(ctx, configPath, 5*time.Second, func(newCfg Config) { checker.SetConfig(ctx, newCfg) })

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           newMux(ctx, checker, metrics),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("Starting LCSM backend on port %s", port)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("Server failed: %v", err)
	}
}

// watchConfig polls the config file and calls onChange when its content
// has changed and reads the same twice in a row (so a file being written is
// not applied half-written). Invalid content is logged and ignored. lcsc
// rewrites the file in place, which keeps it visible through the
// single-file bind mount.
func watchConfig(ctx context.Context, path string, interval time.Duration, onChange func(Config)) {
	applied, _ := os.ReadFile(path)
	var last []byte
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		data, err := os.ReadFile(path)
		if err != nil {
			log.Printf("config reload: %v", err)
			continue
		}
		if bytes.Equal(data, applied) {
			last = nil
			continue
		}
		if !bytes.Equal(data, last) {
			last = data
			continue
		}
		applied = data
		cfg, err := parseConfig(data)
		if err != nil {
			log.Printf("config reload: ignoring invalid config: %v", err)
			continue
		}
		onChange(cfg)
	}
}

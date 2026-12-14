// lcsm-backend checks which HLS streams are live and serves the result to
// the lcsm web UI.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// StreamConfig is one entry of streams.json. URL is what the browser
// plays; CheckURL (optional) is what the backend probes, e.g. an address
// that is only reachable inside the Docker network.
type StreamConfig struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	CheckURL    string `json:"check_url,omitempty"`
	Description string `json:"description"`
}

type Config struct {
	Streams              []StreamConfig `json:"streams"`
	CheckIntervalSeconds int            `json:"check_interval_seconds"`
}

// Stream is the public status of one stream. CheckURL is internal and is
// not sent to browsers.
type Stream struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
	Reason      string `json:"reason,omitempty"`
	LastChecked string `json:"last_checked"`
}

type StreamStatus struct {
	Streams     []Stream `json:"streams"`
	LastUpdated string   `json:"last_updated"`
}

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
	cfg    Config
	client *http.Client

	mu     sync.RWMutex
	status StreamStatus
	// lastSeq remembers the media sequence per stream, to tell a live
	// playlist from a stale one that is still being served.
	lastSeq map[int]seqState

	refreshing  atomic.Bool
	lastRefresh atomic.Int64
}

func loadConfig(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("failed to read config file: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("failed to parse config file: %w", err)
	}
	if cfg.CheckIntervalSeconds <= 0 {
		cfg.CheckIntervalSeconds = 30
	}
	for i, s := range cfg.Streams {
		for _, u := range []string{s.URL, s.CheckURL} {
			if u == "" {
				continue
			}
			if p, err := url.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") {
				return cfg, fmt.Errorf("stream %d (%s): invalid URL %q", i, s.Name, u)
			}
		}
		if s.URL == "" {
			return cfg, fmt.Errorf("stream %d (%s): url is required", i, s.Name)
		}
	}
	return cfg, nil
}

func NewChecker(cfg Config) *Checker {
	return &Checker{
		cfg:     cfg,
		client:  &http.Client{Timeout: 5 * time.Second},
		lastSeq: map[int]seqState{},
	}
}

// fetchPlaylist GETs an m3u8 and returns its lines.
func (c *Checker) fetchPlaylist(ctx context.Context, u string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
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

// probe checks that a stream is live: the master playlist and its first
// variant must load, the variant must not be ended, and its media sequence
// must have moved since the last check.
func (c *Checker) probe(ctx context.Context, idx int, s StreamConfig) (bool, string) {
	target := s.CheckURL
	if target == "" {
		target = s.URL
	}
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
	prev, seen := c.lastSeq[idx]
	if !seen || prev.seq != seq {
		c.lastSeq[idx] = seqState{seq: seq, changed: now}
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
	streams := make([]Stream, len(c.cfg.Streams))

	var wg sync.WaitGroup
	for i, s := range c.cfg.Streams {
		wg.Add(1)
		go func(i int, s StreamConfig) {
			defer wg.Done()
			ok, reason := c.probe(ctx, i, s)
			streams[i] = Stream{
				Name:        s.Name,
				URL:         s.URL,
				Description: s.Description,
				Available:   ok,
				Reason:      reason,
				LastChecked: now,
			}
		}(i, s)
	}
	wg.Wait()

	c.mu.Lock()
	prev := c.status.Streams
	c.status = StreamStatus{Streams: streams, LastUpdated: now}
	c.mu.Unlock()
	c.lastRefresh.Store(time.Now().UnixNano())

	for i, s := range streams {
		if i >= len(prev) || prev[i].Available != s.Available {
			log.Printf("Stream %q: available=%v %s", s.Name, s.Available, s.Reason)
		}
	}
}

func (c *Checker) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(c.cfg.CheckIntervalSeconds) * time.Second)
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

func (c *Checker) Status() StreamStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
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

func newMux(ctx context.Context, c *Checker) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, c.Status())
	})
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

	checker := NewChecker(cfg)
	go checker.Run(ctx)

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           newMux(ctx, checker),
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

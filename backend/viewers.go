package main

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sync"
	"time"
)

// The page reports every viewerBeat that its video is playing. A viewer
// counts until viewerExpiry after the last report: browsers slow down the
// timers of background tabs to one per minute.
const (
	viewerExpiry = 75 * time.Second
	// maxViewers bounds the memory that made-up sessions can take.
	maxViewers = 20000
)

// validSession is the random ID a page makes up when it is opened.
var validSession = regexp.MustCompile(`^[0-9a-f]{32}$`)

type viewer struct {
	stream string
	seen   time.Time
}

// Viewers counts who is watching which stream. It only knows random session
// IDs and keeps them in memory. The count is informational: anyone can send
// made-up sessions.
type Viewers struct {
	mu       sync.Mutex
	sessions map[string]viewer
	now      func() time.Time
}

func NewViewers() *Viewers {
	return &Viewers{sessions: map[string]viewer{}, now: time.Now}
}

// Seen records that a session is watching a stream. A session watches one
// stream at a time, so this also moves it from another one. It returns false
// if there is no room for a new session.
func (v *Viewers) Seen(session, stream string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, known := v.sessions[session]; !known && len(v.sessions) >= maxViewers {
		v.expire()
		if len(v.sessions) >= maxViewers {
			return false
		}
	}
	v.sessions[session] = viewer{stream: stream, seen: v.now()}
	return true
}

func (v *Viewers) Leave(session string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.sessions, session)
}

// Counts returns the number of viewers per stream ID.
func (v *Viewers) Counts() map[string]int {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.expire()
	counts := map[string]int{}
	for _, s := range v.sessions {
		counts[s.stream]++
	}
	return counts
}

func (v *Viewers) expire() {
	limit := v.now().Add(-viewerExpiry)
	for id, s := range v.sessions {
		if s.seen.Before(limit) {
			delete(v.sessions, id)
		}
	}
}

// handleViewers: POST {"session": "...", "stream": "<id>"} while watching,
// {"session": "...", "leave": true} when done. The answer has the current
// counts, so the page needs no extra request to show them.
func handleViewers(c *Checker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !c.showViewers() {
			http.Error(w, "Viewer count is turned off", http.StatusNotFound)
			return
		}
		var req struct {
			Session string `json:"session"`
			Stream  string `json:"stream"`
			Leave   bool   `json:"leave"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil || !validSession.MatchString(req.Session) {
			http.Error(w, "Invalid request", http.StatusBadRequest)
			return
		}
		switch {
		case req.Leave:
			c.viewers.Leave(req.Session)
		case !c.hasStream(req.Stream):
			http.Error(w, "Unknown stream", http.StatusBadRequest)
			return
		case !c.viewers.Seen(req.Session, req.Stream):
			http.Error(w, "Too many viewers", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"viewers": c.viewers.Counts()})
	}
}

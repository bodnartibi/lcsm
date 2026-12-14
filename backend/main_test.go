package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	newMux(context.Background(), c).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `"available":true`) || strings.Contains(body, srv.URL) {
		t.Errorf("unexpected status body: %s", body)
	}
}

func TestRefreshIsRateLimited(t *testing.T) {
	c := NewChecker(Config{})
	mux := newMux(context.Background(), c)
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
	st := c.probe(context.Background(), s)
	if !st.Available || st.SourcesUp != 1 || st.SourcesAll != 2 || st.Reason != "" {
		t.Errorf("one of two CDNs live: got %+v", st)
	}

	ended.Store(true)
	st = c.probe(context.Background(), s)
	if st.Available || st.SourcesUp != 0 || st.Reason == "" {
		t.Errorf("no CDN live: got %+v", st)
	}
	if st.URL != "http://core.public/playlist.m3u8" {
		t.Errorf("played URL must stay the core URL, got %q", st.URL)
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func session(i int) string { return fmt.Sprintf("%032x", i) }

func TestViewersAreCountedPerStream(t *testing.T) {
	now := time.Now()
	v := NewViewers()
	v.now = func() time.Time { return now }

	v.Seen(session(1), "a")
	v.Seen(session(1), "a") // the same viewer again
	v.Seen(session(2), "a")
	v.Seen(session(3), "b")
	if c := v.Counts(); c["a"] != 2 || c["b"] != 1 {
		t.Errorf("counts = %v, want a=2 b=1", c)
	}

	v.Seen(session(2), "b") // switches the channel
	if c := v.Counts(); c["a"] != 1 || c["b"] != 2 {
		t.Errorf("after the switch: %v, want a=1 b=2", c)
	}

	v.Leave(session(3))
	if c := v.Counts(); c["b"] != 1 {
		t.Errorf("after leaving: %v, want b=1", c)
	}

	now = now.Add(viewerExpiry - time.Second)
	v.Seen(session(1), "a")
	now = now.Add(2 * time.Second)
	if c := v.Counts(); c["a"] != 1 || c["b"] != 0 {
		t.Errorf("a silent viewer must expire: %v", c)
	}
}

func TestViewerSessionsAreLimited(t *testing.T) {
	now := time.Now()
	v := NewViewers()
	v.now = func() time.Time { return now }
	for i := 0; i < maxViewers; i++ {
		if !v.Seen(session(i), "a") {
			t.Fatalf("session %d refused", i)
		}
	}
	if v.Seen(session(maxViewers), "a") {
		t.Error("a session above the limit was accepted")
	}
	if !v.Seen(session(0), "b") {
		t.Error("a known session must still be able to report")
	}
	now = now.Add(viewerExpiry + time.Second)
	if !v.Seen(session(maxViewers), "a") {
		t.Error("expired sessions must make room")
	}
}

func viewersMux(t *testing.T, extra string) (*Checker, http.Handler) {
	t.Helper()
	cfg, err := parseConfig([]byte(`{"streams": [
		{"id": "a", "name": "A", "url": "http://127.0.0.1:1/a.m3u8"},
		{"name": "No ID", "url": "http://127.0.0.1:1/b.m3u8"}]` + extra + `}`))
	if err != nil {
		t.Fatal(err)
	}
	c := NewChecker(cfg)
	c.Update(context.Background())
	return c, newMux(context.Background(), c, nil)
}

func request(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestViewersAPI(t *testing.T) {
	c, h := viewersMux(t, "")
	s := session(1)

	for name, tc := range map[string]struct {
		method, body string
		want         int
	}{
		"GET":            {"GET", "", 405},
		"no JSON":        {"POST", "x", 400},
		"bad session":    {"POST", `{"session":"<b>","stream":"a"}`, 400},
		"unknown stream": {"POST", `{"session":"` + s + `","stream":"nope"}`, 400},
		"empty stream":   {"POST", `{"session":"` + s + `"}`, 400},
		"too long":       {"POST", `{"session":"` + s + `","stream":"` + strings.Repeat("a", 2000) + `"}`, 400},
	} {
		if rec := request(h, tc.method, "/api/viewers", tc.body); rec.Code != tc.want {
			t.Errorf("%s: HTTP %d, want %d", name, rec.Code, tc.want)
		}
	}
	if n := len(c.viewers.Counts()); n != 0 {
		t.Errorf("rejected requests were counted: %d", n)
	}

	rec := request(h, "POST", "/api/viewers", `{"session":"`+s+`","stream":"a"}`)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"viewers":{"a":1}}` {
		t.Errorf("report: HTTP %d %s", rec.Code, rec.Body)
	}

	status := request(h, "GET", "/api/status", "").Body.String()
	var st StreamStatus
	if err := json.Unmarshal([]byte(status), &st); err != nil {
		t.Fatal(err)
	}
	if st.Streams[0].ID != "a" || st.Streams[0].Viewers == nil || *st.Streams[0].Viewers != 1 {
		t.Errorf("status has no viewer count: %s", status)
	}
	if st.Streams[1].Viewers != nil {
		t.Errorf("a stream without id cannot be counted: %s", status)
	}
	if strings.Contains(status, s) {
		t.Error("status leaks a session ID")
	}

	if rec := request(h, "POST", "/api/viewers", `{"session":"`+s+`","leave":true}`); rec.Code != 200 ||
		strings.TrimSpace(rec.Body.String()) != `{"viewers":{}}` {
		t.Errorf("leave: HTTP %d %s", rec.Code, rec.Body)
	}
}

func TestViewerCountCanBeTurnedOff(t *testing.T) {
	c, h := viewersMux(t, `, "show_viewers": false`)
	if rec := request(h, "POST", "/api/viewers", `{"session":"`+session(1)+`","stream":"a"}`); rec.Code != 404 {
		t.Errorf("HTTP %d, want 404", rec.Code)
	}
	if s := request(h, "GET", "/api/status", "").Body.String(); strings.Contains(s, "viewers") {
		t.Errorf("status shows viewers: %s", s)
	}

	// Turned on again by a config reload.
	cfg := c.cfg
	cfg.ShowViewers = nil
	c.SetConfig(context.Background(), cfg)
	if rec := request(h, "POST", "/api/viewers", `{"session":"`+session(1)+`","stream":"a"}`); rec.Code != 200 {
		t.Errorf("after reload: HTTP %d, want 200", rec.Code)
	}
}

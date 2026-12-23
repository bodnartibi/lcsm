package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetrics(t *testing.T) {
	c, _ := viewersMux(t, "")
	prefixes, err := metricsAllow(defaultMetricsAllow)
	if err != nil {
		t.Fatal(err)
	}
	h := newMux(context.Background(), c, prefixes)
	c.viewers.Seen(session(1), "a")
	c.viewers.Seen(session(2), "a")

	get := func(remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	rec := get("172.20.0.9:5555")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("metrics: %d %v", rec.Code, rec.Header())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"lcsm_up 1\n",
		"# TYPE lcsm_stream_available gauge\nlcsm_stream_available{stream=\"a\"} 0\nlcsm_stream_available{stream=\"No ID\"} 0\n",
		"lcsm_stream_sources{stream=\"a\"} 1\n",
		"lcsm_stream_sources_up{stream=\"a\"} 0\n",
		"lcsm_viewers{stream=\"a\"} 2\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics miss %q:\n%s", want, body)
		}
	}
	for remote, want := range map[string]int{"127.0.0.1:1": 200, "[::1]:1": 200, "203.0.113.4:1": 403, "[2001:db8::2]:1": 403} {
		if got := get(remote).Code; got != want {
			t.Errorf("%s: %d, want %d", remote, got, want)
		}
	}

	c2, _ := viewersMux(t, `, "show_viewers": false`)
	h2 := newMux(context.Background(), c2, prefixes)
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "10.0.0.1:1"
	h2.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "lcsm_viewers") {
		t.Error("viewer counts without show_viewers")
	}
}

func TestMetricsAllowList(t *testing.T) {
	p, err := metricsAllow("198.51.100.7, 10.9.0.0/16,2001:db8::/32")
	if err != nil || len(p) != 3 {
		t.Fatalf("%v %v", p, err)
	}
	for remote, want := range map[string]bool{"198.51.100.7:1": true, "10.9.1.1:1": true, "[2001:db8::5]:1": true, "10.8.1.1:1": false} {
		if allowed(p, remote) != want {
			t.Errorf("%s: want %v", remote, want)
		}
	}
	for _, bad := range []string{"nonsense", "10.0.0.0/33", "1.2.3.4/x"} {
		if _, err := metricsAllow(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestChecksAreMarkedAsProbes(t *testing.T) {
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case got <- r.Header.Get("X-LCS-Probe"):
		default:
		}
		w.Write([]byte("#EXTM3U\n"))
	}))
	defer srv.Close()
	c := NewChecker(Config{})
	if _, err := c.fetchPlaylist(context.Background(), srv.URL+"/a.m3u8"); err != nil {
		t.Fatal(err)
	}
	if h := <-got; h != "lcsm" {
		t.Errorf("X-LCS-Probe = %q: CDN nodes would count the check as a viewer", h)
	}
}

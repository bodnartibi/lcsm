package main

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"sort"
	"strings"
)

// defaultMetricsAllow: who may read /metrics without LCSM_METRICS_ALLOW:
// this machine and private networks (the cluster's Prometheus), not
// viewers. The page's nginx does not pass /metrics on (only /api/).
const defaultMetricsAllow = "127.0.0.0/8,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,fc00::/7"

// metricsAllow parses a comma-separated list of IPs and CIDR ranges.
func metricsAllow(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, item := range strings.Split(list, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !strings.Contains(item, "/") {
			a, err := netip.ParseAddr(item)
			if err != nil {
				return nil, fmt.Errorf("metrics allow: %q is not an IP address or CIDR range", item)
			}
			out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(item)
		if err != nil {
			return nil, fmt.Errorf("metrics allow: %q is not an IP address or CIDR range", item)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func allowed(prefixes []netip.Prefix, remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// handleMetrics: per stream (its id, or its name), whether it is live, how
// many of its sources are, and how many people watch it on the page.
func handleMetrics(c *Checker, prefixes []netip.Prefix) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed(prefixes, r.RemoteAddr) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		st := c.Status()
		counts := c.viewers.Counts()
		var b strings.Builder
		head := func(name, kind, help string) {
			fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
		}
		label := func(s Stream) string {
			id := s.ID
			if id == "" {
				id = s.Name
			}
			return fmt.Sprintf("{stream=%q}", id)
		}
		head("lcsm_up", "gauge", "The backend is running.")
		b.WriteString("lcsm_up 1\n")
		head("lcsm_stream_available", "gauge", "1 while at least one source of the stream is live.")
		for _, s := range st.Streams {
			v := 0
			if s.Available {
				v = 1
			}
			fmt.Fprintf(&b, "lcsm_stream_available%s %d\n", label(s), v)
		}
		head("lcsm_stream_sources", "gauge", "Sources (CDNs, edges) the backend checks for the stream.")
		for _, s := range st.Streams {
			fmt.Fprintf(&b, "lcsm_stream_sources%s %d\n", label(s), s.SourcesAll)
		}
		head("lcsm_stream_sources_up", "gauge", "Of these, the ones that serve it live.")
		for _, s := range st.Streams {
			fmt.Fprintf(&b, "lcsm_stream_sources_up%s %d\n", label(s), s.SourcesUp)
		}
		if c.showViewers() {
			head("lcsm_viewers", "gauge", "People watching the stream on the page (the page reports every 15 s).")
			ids := make([]string, 0, len(st.Streams))
			for _, s := range st.Streams {
				if s.ID != "" {
					ids = append(ids, s.ID)
				}
			}
			sort.Strings(ids)
			for _, id := range ids {
				fmt.Fprintf(&b, "lcsm_viewers{stream=%q} %d\n", id, counts[id])
			}
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(b.String()))
	}
}

// metricsPrefixes reads LCSM_METRICS_ALLOW (or the default).
func metricsPrefixes() ([]netip.Prefix, error) {
	list := os.Getenv("LCSM_METRICS_ALLOW")
	if list == "" {
		list = defaultMetricsAllow
	}
	return metricsAllow(list)
}

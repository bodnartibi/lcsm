package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testChat() (*Chat, *time.Time) {
	now := time.Unix(1_800_000_000, 0)
	c := NewChat()
	c.now = func() time.Time { return now }
	return c, &now
}

func mustPost(t *testing.T, c *Chat, stream string, s int, name, text string) Message {
	t.Helper()
	m, err := c.Post(stream, session(s), name, text)
	if err != nil {
		t.Fatalf("post %q: %v", text, err)
	}
	return m
}

func postCode(c *Chat, stream string, s int, name, text string) int {
	if _, err := c.Post(stream, session(s), name, text); err != nil {
		return err.(chatError).code
	}
	return 200
}

func TestChatRoomsAreSeparate(t *testing.T) {
	c, _ := testChat()
	a := mustPost(t, c, "a", 1, "Anna", "hello")
	b := mustPost(t, c, "b", 2, "Anna", "hi")
	if a.Tag == b.Tag || len(a.Tag) != 4 {
		t.Errorf("two people with the same name need different tags: %q %q", a.Tag, b.Tag)
	}
	if m := c.Messages("a"); len(m) != 1 || m[0].Text != "hello" {
		t.Errorf("room a = %v", m)
	}
}

func TestChatLimits(t *testing.T) {
	c, now := testChat()
	for name, tc := range map[string]struct{ name, text string }{
		"short name":     {"A", "x"},
		"blank name":     {" \t ", "x"},
		"long name":      {strings.Repeat("á", chatMaxName+1), "x"},
		"empty text":     {"Anna", " \n "},
		"invisible text": {"Anna", "\u202e\u2066"},
		"long text":      {"Anna", strings.Repeat("x", chatMaxText+1)},
	} {
		if got := postCode(c, "a", 1, tc.name, tc.text); got != 400 {
			t.Errorf("%s: %d, want 400", name, got)
		}
	}
	mustPost(t, c, "a", 1, strings.Repeat("á", chatMaxName), strings.Repeat("ű", chatMaxText))
	if got := postCode(c, "b", 1, "Anna", "again"); got != 429 {
		t.Errorf("second message at once: %d, want 429", got)
	}
	*now = now.Add(chatInterval)
	mustPost(t, c, "a", 1, "Anna", "again")

	*now = now.Add(time.Second)
	for i := 0; i < chatRoomRate; i++ {
		mustPost(t, c, "a", 100+i, "Bot", "spam")
	}
	if got := postCode(c, "a", 200, "Bot", "spam"); got != 429 {
		t.Errorf("flooding with many sessions: %d, want 429", got)
	}
	if got := postCode(c, "b", 200, "Béla", "hi"); got != 200 {
		t.Errorf("another room must not be affected: %d", got)
	}
	for i := 0; i < chatHistory+10; i++ {
		*now = now.Add(time.Second)
		mustPost(t, c, "a", 300+i, "Anna", "x")
	}
	if n := len(c.Messages("a")); n != chatHistory {
		t.Errorf("history has %d messages, want %d", n, chatHistory)
	}
}

func TestCleanText(t *testing.T) {
	for in, want := range map[string]string{
		"  a \n\n b\t c ":         "a b c",
		"evil\u202etxt":           "eviltxt",
		"\x1b[31mred":             "[31mred",
		"<b>árvíztűrő</b>":        "<b>árvíztűrő</b>",
		"👨\u200d👩\u200d👧 ❤\ufe0f": "👨\u200d👩\u200d👧 ❤\ufe0f",
	} {
		if got := cleanText(in); got != want {
			t.Errorf("cleanText(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChatModeration(t *testing.T) {
	c, h := viewersMux(t, "")
	_ = h
	m1 := mustPost(t, c.chat, "a", 1, "Troll", "one")
	m2 := mustPost(t, c.chat, "a", 2, "Anna", "two")
	m3 := mustPost(t, c.chat, "a", 3, "Béla", "three")

	run := func(args ...string) string {
		out, err := moderate(c, args)
		if err != nil {
			return "error: " + err.Error()
		}
		return out
	}
	if out := run("list", "a"); !strings.Contains(out, "Troll #"+m1.Tag+": one") || strings.Contains(out, session(1)) {
		t.Errorf("list: %s", out)
	}
	run("mute", jsonNumber(m1.ID))
	if got := postCode(c.chat, "a", 1, "Other name", "back"); got != 403 {
		t.Errorf("a muted author can write: %d", got)
	}
	run("delete", jsonNumber(m3.ID))
	if m := c.chat.Messages("a"); len(m) != 1 || m[0].ID != m2.ID {
		t.Errorf("after mute and delete: %v", m)
	}
	run("unmute")
	run("off", "a")
	if got := postCode(c.chat, "a", 4, "Cili", "x"); got != 403 {
		t.Errorf("a chat that is off accepts messages: %d", got)
	}
	run("on", "a")
	if got := postCode(c.chat, "a", 1, "Troll", "sorry"); got != 200 && got != 429 {
		t.Errorf("after unmute and on: %d", got)
	}
	for _, args := range [][]string{{}, {"nope"}, {"delete"}, {"delete", "x"}, {"delete", "999"}, {"off", "nope"}, {"list", "nope"}} {
		if out := run(args...); !strings.HasPrefix(out, "error: ") {
			t.Errorf("chat %v accepted: %s", args, out)
		}
	}
}

func jsonNumber(n uint64) string { b, _ := json.Marshal(n); return string(b) }

// nextEvent reads one server-sent event.
func nextEvent(t *testing.T, r *bufio.Reader) (event, data string) {
	t.Helper()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("event stream: %v", err)
		}
		line = strings.TrimSuffix(line, "\n")
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			event = v
		} else if v, ok := strings.CutPrefix(line, "data: "); ok {
			data = v
		} else if line == "" && event != "" {
			return event, data
		}
	}
}

func TestChatOverHTTP(t *testing.T) {
	c, h := viewersMux(t, "")
	srv := httptest.NewServer(h)
	defer srv.Close()

	post := func(stream, body string) int { return request(h, "POST", "/api/chat/"+stream, body).Code }
	msg := func(s int, text string) string {
		b, _ := json.Marshal(map[string]string{"session": session(s), "name": "Anna", "text": text})
		return string(b)
	}
	if got := post("a", msg(1, "<script>alert(1)</script>")); got != 200 {
		t.Fatalf("post: HTTP %d", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/chat/a/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	if ev, data := nextEvent(t, r); ev != "state" || !strings.Contains(data, "alert(1)") || !strings.Contains(data, `"enabled":true`) {
		t.Errorf("first event must be the history: %s %s", ev, data)
	}
	post("a", msg(2, "live\ndata: fake"))
	ev, data := nextEvent(t, r)
	if ev != "message" || !strings.Contains(data, `"text":"live data: fake"`) || strings.Contains(data, session(2)) {
		t.Errorf("message event: %s %s", ev, data)
	}
	if _, err := moderate(c, []string{"off", "a"}); err != nil {
		t.Fatal(err)
	}
	if ev, data := nextEvent(t, r); ev != "state" || !strings.Contains(data, `"enabled":false`) {
		t.Errorf("turning the chat off: %s %s", ev, data)
	}

	for name, got := range map[string]int{
		"unknown stream": post("nope", msg(3, "x")),
		"stream no id":   post("", msg(3, "x")),
	} {
		if got != 404 {
			t.Errorf("%s: HTTP %d, want 404", name, got)
		}
	}
	for name, body := range map[string]string{"no JSON": "x", "bad session": `{"session":"1","name":"Anna","text":"x"}`, "huge": msg(3, strings.Repeat("x", 9000))} {
		if got := post("a", body); got != 400 {
			t.Errorf("%s: HTTP %d, want 400", name, got)
		}
	}
	if got := request(h, "GET", "/api/chat/a", "").Code; got != 405 {
		t.Errorf("GET: HTTP %d, want 405", got)
	}

	// A viewer who leaves is removed.
	cancel()
	for i := 0; ; i++ {
		c.chat.mu.Lock()
		n := c.chat.subs
		c.chat.mu.Unlock()
		if n == 0 {
			break
		}
		if i > 100 {
			t.Fatalf("%d subscribers left after disconnect", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSlowChatViewerIsDropped(t *testing.T) {
	c, now := testChat()
	slow, unsubscribe, _ := c.Subscribe("a")
	for i := 0; i < 100; i++ {
		*now = now.Add(time.Second)
		mustPost(t, c, "a", i, "Anna", "x")
	}
	n := 0
	for range slow { // ends because it was closed
		n++
	}
	if n != cap(slow) || c.subs != 0 {
		t.Errorf("got %d events, %d subscribers left", n, c.subs)
	}
	unsubscribe() // must not panic
}

func TestChatCanBeTurnedOff(t *testing.T) {
	_, h := viewersMux(t, `, "chat": false`)
	if got := request(h, "GET", "/api/chat/a/events", "").Code; got != 404 {
		t.Errorf("HTTP %d, want 404", got)
	}
	if s := request(h, "GET", "/api/status", "").Body.String(); !strings.Contains(s, `"chat":false`) {
		t.Errorf("status: %s", s)
	}
}

func TestAdminSocket(t *testing.T) {
	c, h := viewersMux(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(t.TempDir(), "s")
	go serveAdmin(ctx, c, path)
	mustPost(t, c.chat, "a", 1, "Anna", "hello there")

	var out, errOut bytes.Buffer
	for i := 0; i < 50 && adminCommand(path, []string{"list"}, &out, &errOut) != 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(out.String(), "hello there") {
		t.Errorf("list: %q %q", out.String(), errOut.String())
	}
	if code := adminCommand(path, []string{"off", "nope"}, &out, &errOut); code == 0 || !strings.Contains(errOut.String(), "unknown channel") {
		t.Errorf("error is not reported: %d %q", code, errOut.String())
	}
	// Nothing of it is reachable over the public API.
	if got := request(h, "GET", "/?arg=off&arg=a", "").Code; got != 404 {
		t.Errorf("public port: HTTP %d, want 404", got)
	}
}

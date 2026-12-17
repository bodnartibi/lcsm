package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	chatHistory   = 50              // messages a new viewer gets
	chatInterval  = 2 * time.Second // per author
	chatRoomRate  = 10              // messages per second in one room
	chatMaxText   = 300
	chatMinName   = 2
	chatMaxName   = 20
	chatMaxSubs   = 5000
	chatMaxMuted  = 10000
	chatKeepAlive = 25 * time.Second
)

// Message is what viewers get. Tag tells apart people with the same name: it
// is derived from the author's session, which itself is never shown.
type Message struct {
	ID   uint64    `json:"id"`
	Name string    `json:"name"`
	Tag  string    `json:"tag"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`

	session string
}

type room struct {
	off      bool
	messages []Message
	subs     map[chan []byte]bool

	second   int64 // for chatRoomRate
	inSecond int
}

// Chat has one room per stream ID. Everything is in memory only: the
// messages are gone after a restart.
type Chat struct {
	mu     sync.Mutex
	rooms  map[string]*room
	nextID uint64
	subs   int
	last   map[string]time.Time // last message per session
	muted  map[string]bool      // sessions
	now    func() time.Time
}

func NewChat() *Chat {
	return &Chat{rooms: map[string]*room{}, last: map[string]time.Time{}, muted: map[string]bool{}, now: time.Now}
}

// room returns the room of a stream; the caller holds the lock.
func (c *Chat) room(stream string) *room {
	r := c.rooms[stream]
	if r == nil {
		r = &room{subs: map[chan []byte]bool{}}
		c.rooms[stream] = r
	}
	return r
}

type chatError struct {
	code int
	text string
}

func (e chatError) Error() string { return e.text }

func sessionTag(session string) string {
	sum := sha256.Sum256([]byte(session))
	return hex.EncodeToString(sum[:])[:4]
}

// cleanText makes one line of plain text: no control characters and no
// invisible ones, which could reverse the text or fake a name. The joiner
// inside emoji stays.
func cleanText(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\u200d':
			return r
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r) && !unicode.Is(unicode.Variation_Selector, r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// Post adds a message and sends it to everyone in the room.
func (c *Chat) Post(stream, session, name, text string) (Message, error) {
	name, text = cleanText(name), cleanText(text)
	if n := utf8.RuneCountInString(name); n < chatMinName || n > chatMaxName {
		return Message{}, chatError{400, fmt.Sprintf("The name must be %d-%d characters long", chatMinName, chatMaxName)}
	}
	if n := utf8.RuneCountInString(text); n < 1 || n > chatMaxText {
		return Message{}, chatError{400, fmt.Sprintf("The message must be 1-%d characters long", chatMaxText)}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	r := c.room(stream)
	if r.off {
		return Message{}, chatError{403, "The chat is turned off"}
	}
	if c.muted[session] {
		return Message{}, chatError{403, "You were muted by a moderator"}
	}
	if now.Sub(c.last[session]) < chatInterval {
		return Message{}, chatError{429, "Too fast, wait a moment"}
	}
	if s := now.Unix(); s != r.second {
		r.second, r.inSecond = s, 0
	}
	if r.inSecond >= chatRoomRate {
		return Message{}, chatError{429, "The chat is busy, try again"}
	}
	r.inSecond++
	if len(c.last) > 1000 {
		for s, t := range c.last {
			if now.Sub(t) >= chatInterval {
				delete(c.last, s)
			}
		}
	}
	c.last[session] = now

	c.nextID++
	m := Message{ID: c.nextID, Name: name, Tag: sessionTag(session), Text: text, Time: now.UTC(), session: session}
	r.messages = append(r.messages, m)
	if n := len(r.messages) - chatHistory; n > 0 {
		r.messages = append([]Message(nil), r.messages[n:]...)
	}
	c.send(r, sseEvent("message", m))
	return m, nil
}

// send passes an event to all subscribers. One that cannot keep up is
// disconnected; its browser reconnects and gets the history again.
func (c *Chat) send(r *room, e []byte) {
	for ch := range r.subs {
		select {
		case ch <- e:
		default:
			c.drop(r, ch)
		}
	}
}

func (c *Chat) drop(r *room, ch chan []byte) {
	if r.subs[ch] {
		delete(r.subs, ch)
		c.subs--
		close(ch)
	}
}

func sseEvent(event string, data any) []byte {
	b, _ := json.Marshal(data)
	return []byte("event: " + event + "\ndata: " + string(b) + "\n\n")
}

// state is the whole room: what a viewer gets first, and again whenever
// something other than a new message happens.
func (r *room) state() []byte {
	return sseEvent("state", map[string]any{"enabled": !r.off, "messages": append([]Message{}, r.messages...)})
}

// Subscribe returns a channel of events, starting with the room's state.
func (c *Chat) Subscribe(stream string) (<-chan []byte, func(), bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.subs >= chatMaxSubs {
		return nil, nil, false
	}
	r := c.room(stream)
	ch := make(chan []byte, 32)
	ch <- r.state()
	r.subs[ch] = true
	c.subs++
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.drop(r, ch)
	}, true
}

// --- moderation ---

func (c *Chat) find(id uint64) (Message, bool) {
	for _, r := range c.rooms {
		for _, m := range r.messages {
			if m.ID == id {
				return m, true
			}
		}
	}
	return Message{}, false
}

// remove deletes the messages that match, everywhere.
func (c *Chat) remove(match func(Message) bool) {
	for _, r := range c.rooms {
		var keep []Message
		for _, m := range r.messages {
			if !match(m) {
				keep = append(keep, m)
			}
		}
		if len(keep) != len(r.messages) {
			r.messages = keep
			c.send(r, r.state())
		}
	}
}

func (c *Chat) Delete(id uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.find(id); !ok {
		return false
	}
	c.remove(func(m Message) bool { return m.ID == id })
	return true
}

// Mute silences the author of a message in all rooms and deletes everything
// they wrote.
func (c *Chat) Mute(id uint64) (Message, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.find(id)
	if !ok {
		return m, false
	}
	if len(c.muted) >= chatMaxMuted {
		c.muted = map[string]bool{}
	}
	c.muted[m.session] = true
	c.remove(func(o Message) bool { return o.session == m.session })
	return m, true
}

func (c *Chat) UnmuteAll() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.muted)
	c.muted = map[string]bool{}
	return n
}

func (c *Chat) SetEnabled(stream string, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.room(stream)
	r.off = !on
	c.send(r, r.state())
}

func (c *Chat) Messages(stream string) []Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.rooms[stream]; r != nil {
		return append([]Message(nil), r.messages...)
	}
	return nil
}

// --- HTTP ---

// handleChat serves POST /api/chat/<id> (write a message) and
// GET /api/chat/<id>/events (server-sent events).
func handleChat(ctx context.Context, c *Checker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream, events := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/chat/"), "/events")
		if !c.chatEnabled() || !c.hasStream(stream) {
			http.Error(w, "No chat here", http.StatusNotFound)
			return
		}
		switch {
		case events && r.Method == http.MethodGet:
			chatEvents(ctx, c.chat, stream, w, r)
		case !events && r.Method == http.MethodPost:
			chatPost(c.chat, stream, w, r)
		default:
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		}
	}
}

func chatPost(chat *Chat, stream string, w http.ResponseWriter, r *http.Request) {
	var req struct {
		Session string `json:"session"`
		Name    string `json:"name"`
		Text    string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil || !validSession.MatchString(req.Session) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request"})
		return
	}
	m, err := chat.Post(stream, req.Session, req.Name, req.Text)
	if err != nil {
		writeJSON(w, err.(chatError).code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func chatEvents(ctx context.Context, chat *Chat, stream string, w http.ResponseWriter, r *http.Request) {
	events, unsubscribe, ok := chat.Subscribe(stream)
	if !ok {
		http.Error(w, "The chat is full", http.StatusServiceUnavailable)
		return
	}
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	keepAlive := time.NewTicker(chatKeepAlive)
	defer keepAlive.Stop()
	for {
		var data []byte
		select {
		case <-ctx.Done(): // the server stops
			return
		case <-r.Context().Done():
			return
		case <-keepAlive.C: // also finds out that a viewer is gone
			data = []byte(": keep-alive\n\n")
		case e, open := <-events:
			if !open {
				return
			}
			data = e
		}
		if _, err := w.Write(data); err != nil {
			return
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

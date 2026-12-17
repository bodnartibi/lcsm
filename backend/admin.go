package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Moderation is only possible from inside the container: the running backend
// listens on a Unix socket, and "lcsm-backend chat ..." talks to it. So there
// is no password that could leak, and nothing to attack from the web.

const adminSocket = "/tmp/lcsm-admin.sock"

const chatUsage = `Usage: chat <command>
  list [channel]   show the messages with their numbers
  delete <number>  delete a message
  mute <number>    silence the author of a message and delete all they wrote
  unmute           allow all muted authors to write again
  off <channel>    turn a channel's chat off
  on <channel>     turn it on again
`

func adminHandler(c *Checker) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := moderate(c, r.URL.Query()["arg"])
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, out)
	})
}

func moderate(c *Checker, args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New(chatUsage)
	}
	if !c.chatEnabled() {
		return "", errors.New("the chat is turned off in the config")
	}
	cmd, args := args[0], args[1:]
	switch {
	case cmd == "list" && len(args) <= 1:
		ids := c.streamIDs()
		if len(args) == 1 {
			if !c.hasStream(args[0]) {
				return "", fmt.Errorf("unknown channel %q (channels: %s)", args[0], strings.Join(ids, ", "))
			}
			ids = args
		}
		var b strings.Builder
		for _, id := range ids {
			for _, m := range c.chat.Messages(id) {
				fmt.Fprintf(&b, "%d  %s  %s  %s #%s: %s\n", m.ID, id, m.Time.Format("15:04:05"), m.Name, m.Tag, m.Text)
			}
		}
		if b.Len() == 0 {
			return "No messages\n", nil
		}
		return b.String(), nil
	case (cmd == "delete" || cmd == "mute") && len(args) == 1:
		id, err := strconv.ParseUint(args[0], 10, 64)
		if err != nil {
			return "", fmt.Errorf("%q is not a message number (see: chat list)", args[0])
		}
		if cmd == "delete" && c.chat.Delete(id) {
			return fmt.Sprintf("Message %d deleted\n", id), nil
		}
		if cmd == "mute" {
			if m, ok := c.chat.Mute(id); ok {
				return fmt.Sprintf("%s #%s is muted, their messages are deleted\n", m.Name, m.Tag), nil
			}
		}
		return "", fmt.Errorf("no message %d (see: chat list)", id)
	case cmd == "unmute" && len(args) == 0:
		return fmt.Sprintf("%d author(s) unmuted\n", c.chat.UnmuteAll()), nil
	case (cmd == "on" || cmd == "off") && len(args) == 1:
		if !c.hasStream(args[0]) {
			return "", fmt.Errorf("unknown channel %q (channels: %s)", args[0], strings.Join(c.streamIDs(), ", "))
		}
		c.chat.SetEnabled(args[0], cmd == "on")
		return fmt.Sprintf("The chat of %s is %s\n", args[0], cmd), nil
	}
	return "", errors.New(chatUsage)
}

// serveAdmin listens on the socket until ctx ends. Without it only the
// moderation is missing, so errors are not fatal.
func serveAdmin(ctx context.Context, c *Checker, path string) {
	_ = os.Remove(path) // left over from a killed process
	l, err := net.Listen("unix", path)
	if err != nil {
		log.Printf("chat moderation is not available: %v", err)
		return
	}
	_ = os.Chmod(path, 0o600)
	srv := &http.Server{Handler: adminHandler(c), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	_ = srv.Serve(l)
}

// adminCommand runs "lcsm-backend chat ..." and returns the exit code.
func adminCommand(path string, args []string, stdout, stderr io.Writer) int {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
	resp, err := client.Get("http://admin/?" + url.Values{"arg": args}.Encode())
	if err != nil {
		fmt.Fprintf(stderr, "Cannot reach the running backend: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(stderr, resp.Body)
		return 1
	}
	_, _ = io.Copy(stdout, resp.Body)
	return 0
}

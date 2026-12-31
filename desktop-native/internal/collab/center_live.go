package collab

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// LiveHint is an invalidation, never an instruction or a receipt.
type LiveHint struct {
	Type, Task, Version, ID string
	Revision                int
}

// WatchCenter owns one device generation. The caller cancels on logout,
// replacement or disconnect. HTTP pulse/sync remains independent of this loop.
func (c *Client) WatchCenter(ctx context.Context, project, kind, user, device, presence string, notify func(LiveHint)) {
	if runtime.GOOS == "js" || (kind != "center" && kind != "cluster") || project == "" || project == "." || project == ".." {
		return
	}
	target := "wss://" + strings.TrimPrefix(c.base, "https://") + "api/projects/" + url.PathEscape(project) + "/center/live"
	hello := map[string]string{"kind": kind, "user": user, "device": device, "presence": presence}
	delay := time.Second
	for ctx.Err() == nil {
		c.mu.Lock()
		session, ok := c.session.Get()
		closed := c.closed
		c.mu.Unlock()
		if !ok || closed {
			return
		}
		start := time.Now()
		c.watchLive(ctx, target, session, hello, notify)
		if ctx.Err() != nil {
			return
		}
		notify(LiveHint{Type: "offline"})
		if time.Since(start) > 30*time.Second {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
			delay = min(15*time.Second, delay*2)
		}
	}
}

func (c *Client) watchLive(ctx context.Context, target, session string, hello map[string]string, notify func(LiveHint)) {
	header := make(http.Header)
	header.Set("Origin", c.origin)
	header.Set("Cookie", (&http.Cookie{Name: sessionCookieName, Value: session}).String())
	open, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(open, target, centerDialOptions(c.streamHTTP, header))
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(4096)
	if wsjson.Write(open, conn, hello) != nil {
		return
	}
	ready := false
	for {
		read, stop := context.WithTimeout(ctx, 45*time.Second)
		typ, data, err := conn.Read(read)
		stop()
		var hint LiveHint
		if err != nil || typ != websocket.MessageText || json.Unmarshal(data, &hint) != nil || (!ready && hint.Type != "ready") {
			return
		}
		switch hint.Type {
		case "ping":
			continue
		case "ready":
			ready = true
		case "refresh", "task":
		default:
			return
		}
		notify(hint)
	}
}

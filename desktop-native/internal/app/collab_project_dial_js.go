package app

import (
	"net/http"

	"github.com/coder/websocket"
)

// Browser WebSockets cannot enforce the desktop redirect policy. The browser
// build never opens a project inbox (see observePeers).
func projectDialOptions(*http.Client) *websocket.DialOptions {
	panic("project relay requires a native desktop")
}

//go:build !js

package app

import (
	"net/http"

	"github.com/coder/websocket"
)

func projectDialOptions(client *http.Client) *websocket.DialOptions {
	return &websocket.DialOptions{HTTPClient: client}
}

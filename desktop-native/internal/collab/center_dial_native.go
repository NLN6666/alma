//go:build !js

package collab

import (
	"net/http"

	"github.com/coder/websocket"
)

func centerDialOptions(client *http.Client, header http.Header) *websocket.DialOptions {
	return &websocket.DialOptions{HTTPClient: client, HTTPHeader: header}
}

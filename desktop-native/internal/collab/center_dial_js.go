package collab

import (
	"net/http"

	"github.com/coder/websocket"
)

// Browsers own the cookie and Origin headers. WatchCenter is native-only.
func centerDialOptions(*http.Client, http.Header) *websocket.DialOptions {
	return nil
}

package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
)

const panelResponseLimit = 8 << 20

type panelReply struct {
	JSONRPC string
	ID      uint64
	Error   json.RawMessage
	Method  string
	Result  struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
}

func readPanelResponse(resp *http.Response, id uint64) (*panelReply, error) {
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || resp.ContentLength > panelResponseLimit {
		return nil, errWorkAgent
	}
	r := &io.LimitedReader{R: resp.Body, N: panelResponseLimit + 1}
	switch media {
	case "application/json":
		raw, err := io.ReadAll(r)
		if err != nil || r.N == 0 {
			return nil, errWorkAgent
		}
		return decodePanelReply(raw, id)
	case "text/event-stream":
		// The server may keep the stream open after the RPC result. Only a
		// complete event terminates a call. Budget comments and progress too.
		lines := bufio.NewScanner(r)
		lines.Buffer(make([]byte, 4096), panelResponseLimit+1)
		var line panelEventLine
		lines.Split(line.split)
		var event bytes.Buffer
		first := true
		for lines.Scan() {
			if r.N == 0 {
				return nil, errWorkAgent
			}
			line := lines.Text()
			if first {
				line = strings.TrimPrefix(line, "\uFEFF")
				first = false
			}
			if line == "" {
				if event.Len() == 0 {
					continue
				}
				var notification struct {
					Method string
					ID     json.RawMessage
				}
				if json.Unmarshal(event.Bytes(), &notification) != nil {
					return nil, errWorkAgent
				}
				if notification.ID == nil && strings.HasPrefix(notification.Method, "notifications/") {
					event.Reset()
					continue
				}
				reply, err := decodePanelReply(event.Bytes(), id)
				if err != nil {
					return nil, err
				}
				// A finite body has a declared end. A disconnected sender
				// must not turn a truncated body into a confirmed receipt.
				if resp.ContentLength >= 0 {
					if _, err := io.Copy(io.Discard, r); err != nil || r.N == 0 || lines.Err() != nil {
						return nil, errWorkAgent
					}
				}
				return reply, nil
			}
			field, value, _ := strings.Cut(line, ":")
			if field == "data" {
				event.WriteString(strings.TrimPrefix(value, " "))
				event.WriteByte('\n')
			}
		}
	}
	return nil, errWorkAgent
}

// Unlike ScanLines, EOF is not an SSE delimiter. Accept CR, LF and CRLF
// even when a transport chunk splits the pair.
type panelEventLine struct{ scanned int }

func (l *panelEventLine) split(data []byte, eof bool) (int, []byte, error) {
	i := bytes.IndexAny(data[l.scanned:], "\r\n")
	if i < 0 {
		l.scanned = len(data)
		return 0, nil, nil
	}
	i += l.scanned
	l.scanned = 0
	n := i + 1
	if data[i] == '\r' {
		if n == len(data) && !eof {
			l.scanned = i
			return 0, nil, nil
		}
		if n < len(data) && data[n] == '\n' {
			n++
		}
	}
	return n, data[:i], nil
}

func decodePanelReply(raw []byte, id uint64) (*panelReply, error) {
	var reply panelReply
	if json.Unmarshal(raw, &reply) != nil || reply.ID != id || reply.JSONRPC != "2.0" || reply.Method != "" || reply.Error != nil {
		return nil, errWorkAgent
	}
	return &reply, nil
}

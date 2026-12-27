package collab

import (
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

var ErrSSEProtocol = errors.New("collab: SSE protocol error")

type SSEFrame struct {
	Event string
	Data  string
}

// ReadSSE parses a UTF-8 Server-Sent Events stream incrementally with bounded
// per-frame byte accounting, matching CollabPanel's src/frontend/src/api/sse.ts.
// Incomplete frames at EOF are never dispatched.
func ReadSSE(ctx context.Context, body io.Reader, maxFrame int, onActivity func(), onFrame func(SSEFrame) error) error {
	if maxFrame <= 0 {
		maxFrame = MaxFrameBytes
	}
	buf := make([]byte, 16*1024)
	var pendingUTF8 []byte
	var lineBuf strings.Builder
	var fields []string
	event := "message"
	size := 0
	skipLF := false

	processText := func(text string) error {
		i := 0
		if skipLF && len(text) > 0 && text[0] == '\n' {
			i = 1
		}
		skipLF = strings.HasSuffix(text, "\r")
		start := i
		for i < len(text) {
			ch := text[i]
			if ch != '\n' && ch != '\r' {
				i++
				continue
			}
			eolLen := 1
			if ch == '\r' && i+1 < len(text) && text[i+1] == '\n' {
				eolLen = 2
			}
			size += (i - start) + eolLen
			if size > maxFrame {
				return ErrSSEProtocol
			}
			lineBuf.WriteString(text[start:i])
			line := lineBuf.String()
			lineBuf.Reset()
			i += eolLen
			start = i
			if line == "" {
				if len(fields) > 0 {
					frame := SSEFrame{Event: event, Data: strings.Join(fields, "\n")}
					fields = nil
					event = "message"
					size = 0
					if err := onFrame(frame); err != nil {
						return err
					}
				} else {
					event = "message"
					size = 0
				}
				continue
			}
			if line[0] == ':' {
				continue
			}
			name, val, hasColon := strings.Cut(line, ":")
			if hasColon && strings.HasPrefix(val, " ") {
				val = val[1:]
			}
			if name == "event" {
				event = val
			} else if name == "data" {
				fields = append(fields, val)
			}
		}
		if start < len(text) {
			size += len(text) - start
			if size > maxFrame {
				return ErrSSEProtocol
			}
			lineBuf.WriteString(text[start:])
		}
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := body.Read(buf)
		if n > 0 {
			if onActivity != nil {
				onActivity()
			}
			chunk := buf[:n]
			if len(pendingUTF8) > 0 {
				combined := make([]byte, len(pendingUTF8)+len(chunk))
				copy(combined, pendingUTF8)
				copy(combined[len(pendingUTF8):], chunk)
				chunk = combined
				pendingUTF8 = nil
			}
			validEnd := 0
			for validEnd < len(chunk) {
				r, sz := utf8.DecodeRune(chunk[validEnd:])
				if r == utf8.RuneError && sz == 1 {
					if !utf8.FullRune(chunk[validEnd:]) {
						pendingUTF8 = append([]byte(nil), chunk[validEnd:]...)
						break
					}
					return ErrSSEProtocol
				}
				validEnd += sz
			}
			if validEnd > 0 {
				if procErr := processText(string(chunk[:validEnd])); procErr != nil {
					return procErr
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if len(pendingUTF8) > 0 {
					return ErrSSEProtocol
				}
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
	}
}

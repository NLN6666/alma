// Local integration peer for the Node bridge test. Never accept a remote address.
package main

import (
	"context"
	nb "github.com/yetone/alma/server-go/internal/nodebridge"
	"net"
	"os"
	"strings"
	"time"
)

func main() {
	addr := os.Getenv("G1_LOOPBACK")
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		panic("expected loopback")
	}
	c := nb.New(func() string { return addr }, os.Getenv("G1_TEST_SECRET"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	allowed := []string{"Snapshot", "ToolSearch", "other__merge_pr"}
	shell := &nb.TurnToolShell{ThreadID: "t1", Model: "p1:m1", MessageStorageID: "t1--g1", Tools: allowed, EffectiveToolKeys: allowed}
	for i, name := range []string{"Snapshot", "ToolSearch", "other__merge_pr", "Unlisted", "Snapshot"} {
		if i == 4 {
			shell.ActiveTools = []string{}
		}
		out, err := c.TurnTool(ctx, nb.TurnToolRequest{TurnID: "g1cross", ToolCallID: string(rune('a' + i)), ToolName: name, Shell: shell, Validated: true, Gated: true})
		if i != 0 && err != nil && strings.Contains(err.Error(), "HTTP 403") && strings.Contains(err.Error(), "SCOPE_DENIED") {
			continue
		}
		if err != nil {
			panic(err)
		}
		if i == 0 && string(out.Output) != `"A/128"` || i != 0 && out.ErrorKind != "no-such-tool" {
			panic("unexpected fallback response " + name)
		}
	}
}

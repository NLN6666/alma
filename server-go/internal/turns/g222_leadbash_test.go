package turns

import (
	"errors"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/ai/jsjson"
)

func TestNativePanelBashBeforeSpawn(t *testing.T) {
	tr, b, root := newBashTestTurn(t)
	tr.p.PanelNativeOnly = true
	tr.r.LeadBash = func(_, _ string) string { return "ordinary shell gate" }
	for _, cmd := range []string{"alma collab --help", "$p=(alma collab project ID); $t=(alma collab task P T)", "cd .; Alma.cmd collab read", "alma version", "echo 'alma collab read'"} {
		_, err := tr.nativeBash(tr.ctx, b, tr.p.NativeTools.Bash, root, jsjson.Obj("command", cmd), "call", nil)
		block := cmd != "alma version" && !strings.HasPrefix(cmd, "echo")
		if err == nil || strings.Contains(err.Error(), "CollabReadWorkspace") != block {
			t.Fatalf("%s: %v", cmd, err)
		}
	}
}

// G222: a lead chat's Bash command is refused before the approval gate
// and before anything spawns.
func TestG222LeadBash(t *testing.T) {
	tr, b, root := newBashTestTurn(t)
	var asked []string
	tr.r.LeadBash = func(threadID, command string) string {
		asked = append(asked, threadID+"|"+command)
		return "Refused: a lead does not write files (no > redirection). This conversation is a lead"
	}
	_, err := tr.nativeBash(tr.ctx, b, tr.p.NativeTools.Bash, root, jsjson.Obj("command", "echo hi > x"), "c1", nil)
	var ne *nativeToolError
	if !errors.As(err, &ne) || ne.Aborted || ne.Msg != "Refused: a lead does not write files (no > redirection). This conversation is a lead" {
		t.Fatalf("err %v", err)
	}
	if len(asked) != 1 || asked[0] != "thread1|echo hi > x" {
		t.Fatalf("asked %v", asked)
	}
	if ops := b.opsOf("gate"); len(ops) != 0 {
		t.Fatalf("the approval gate ran: %v", ops)
	}
}

package turns

import (
	"os"
	"testing"

	"github.com/yetone/alma/server-go/internal/collabcaller"
)

func TestG2CLIRollback(t *testing.T) {
	if os.Getenv("GO_G1_RECORD") == "1" {
		t.Skip("uses approved bundle outside G1 candidate generation")
	}
	t.Setenv("ALMA_COLLAB_NATIVE", "1")
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	t.Setenv("ALMA_COLLAB_CLI", "")
	t.Setenv("ALMA_G1_GATE_EVIDENCE", "../../../shared/mcp-p0/g1-pass.json")
	if mainCollabProof("bound") != "" {
		t.Fatal("native fallback proof")
	}
	t.Setenv("ALMA_G1_GATE_EVIDENCE", "../../../shared/mcp-p0/g1-record.json")
	if !collabcaller.Valid("bound", mainCollabProof("bound")) {
		t.Fatal("rollback did not restore CLI")
	}
	t.Setenv("ALMA_COLLAB_CLI", "off")
	if mainCollabProof("bound") != "" {
		t.Fatal("explicit disable bypass")
	}
}

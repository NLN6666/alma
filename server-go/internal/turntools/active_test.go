package turntools

import (
	"reflect"
	"testing"
)

// TestGateChosenTools verifies the strict manual-selection boundary:
// manually picked tools are intersected with catalog (never ToolSearch) and
// are NOT widened by AlwaysActive, Skill requirements, Artifact tools, or
// companion tools.
func TestGateChosenTools(t *testing.T) {
	catalog := []string{"ToolSearch", "Bash", "BashOutput", "KillShell", "Task", "TaskOutput", "WebFetch", "Read", "pieChart", "Grep"}
	gated, active := GateChosenTools(catalog, []string{"WebFetch", "ToolSearch", "Grep"}, []string{"WebFetch", "Task"}, []string{"Grep"}, false)
	if want := []string{"Task", "WebFetch"}; !reflect.DeepEqual(gated, want) {
		t.Fatalf("gated %v, want %v", gated, want)
	}
	if want := []string{"WebFetch", "Task"}; !reflect.DeepEqual(active, want) {
		t.Fatalf("active %v, want %v", active, want)
	}
	// Explicit empty manual selection stays empty even in artifact mode.
	gated, active = GateChosenTools(catalog, []string{}, []string{}, []string{}, true)
	if len(gated) != 0 || len(active) != 0 {
		t.Fatalf("empty manual selection widened: gated=%v active=%v", gated, active)
	}
}

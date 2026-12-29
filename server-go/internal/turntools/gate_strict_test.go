package turntools

import (
	"reflect"
	"testing"
)

func TestGateChosenToolsStrictBound(t *testing.T) {
	catalog := []string{"Read", "Write", "Edit", "Bash", "BashOutput", "KillShell", "Skill", "ToolSearch", "Task", "TaskOutput", "AskUserQuestion", "gitea__merge_pr"}
	active := []string{"Read", "Bash", "ToolSearch", "Skill", "Task", "AskUserQuestion", "gitea__merge_pr"}

	// Manual selection of ["Read"] must NOT be widened by skillRequired, artifacts, AlwaysActive, or ToolSearch.
	gated, activeOut := GateChosenTools(catalog, active, []string{"Read"}, []string{"gitea__merge_pr", "Bash"}, true)
	if !reflect.DeepEqual(gated, []string{"Read"}) || !reflect.DeepEqual(activeOut, []string{"Read"}) {
		t.Fatalf("manual [Read] was widened: gated=%v active=%v", gated, activeOut)
	}

	// Manual selection of ["Bash"] must NOT be widened by companions BashOutput/KillShell.
	gatedB, activeB := GateChosenTools(catalog, active, []string{"Bash"}, nil, false)
	if !reflect.DeepEqual(gatedB, []string{"Bash"}) || !reflect.DeepEqual(activeB, []string{"Bash"}) {
		t.Fatalf("manual [Bash] was widened by companions: gated=%v active=%v", gatedB, activeB)
	}

	// Manual selection including ToolSearch strips ToolSearch and allows nothing else.
	gatedE, activeE := GateChosenTools(catalog, active, []string{"ToolSearch"}, []string{"Write"}, true)
	if len(gatedE) != 0 || len(activeE) != 0 {
		t.Fatalf("manual [ToolSearch] should yield empty set, got gated=%v active=%v", gatedE, activeE)
	}

	// Explicit empty manual selection yields strictly empty sets.
	gated0, active0 := GateChosenTools(catalog, active, []string{}, []string{"Read"}, true)
	if len(gated0) != 0 || len(active0) != 0 {
		t.Fatalf("manual [] should yield empty set, got gated=%v active=%v", gated0, active0)
	}
}

package turntools

// active.go holds electron/tools/activeToolSet.ts's tables and
// turn-tool-gate.ts gateChosenTools (turnkeys and turnprep both read them).
//
// gateChosenTools: turn-tool-gate.ts gateChosenTools: a chat that picked its
// tools by hand gets those tools and nothing more — the picked tools, the
// always-on display tools, the turn's skills' tools and, in artifact mode,
// the artifact tools (each with its companions), never ToolSearch.

// Always-on tools (electron/tools/activeToolSet.ts).
var (
	AlwaysActive         = []string{"ToolSearch", "AskUserQuestion", "widgetReadme", "widgetRenderer", "pieChart", "barChart"}
	HeadlessAlwaysActive = []string{"ToolSearch"}
	PTCActive            = []string{"run_script", "Task", "TaskOutput"}
	// Companions is TOOL_COMPANIONS, in its order.
	Companions = []struct {
		Parent string
		With   []string
	}{{"Bash", []string{"BashOutput", "KillShell"}}, {"Task", []string{"TaskOutput"}}}
)

// artifactTools is turn-tool-gate.ts ARTIFACT_TOOLS.
var artifactTools = []string{"Write", "Edit", "Read", "Glob", "Bash", "Skill"}

// GateChosenTools is gateChosenTools over the catalog's names (in order):
// a chat that picked its tools by hand gets strictly those picked tools
// (intersected with catalog, never ToolSearch) and is never widened by
// Skill, Artifact, AlwaysActive, or companion tools (PRD R1 / TASKS T08).
func GateChosenTools(catalog, active, toolKeys, skillRequired []string, artifacts bool) (gated, activeOut []string) {
	_ = skillRequired
	_ = artifacts
	want := newNameSet()
	for _, k := range toolKeys {
		if k != "ToolSearch" {
			want.add(k)
		}
	}
	in := map[string]bool{}
	gated = []string{}
	for _, n := range catalog {
		if want.has[n] && !in[n] {
			in[n] = true
			gated = append(gated, n)
		}
	}
	out := newNameSet()
	for _, n := range active {
		if in[n] {
			out.add(n)
		}
	}
	for _, n := range want.list {
		if in[n] {
			out.add(n)
		}
	}
	return gated, append([]string{}, out.list...)
}

// nameSet is a JS Set of strings.
type nameSet struct {
	list []string
	has  map[string]bool
}

func newNameSet() *nameSet { return &nameSet{has: map[string]bool{}} }

func (o *nameSet) add(s string) {
	if !o.has[s] {
		o.has[s] = true
		o.list = append(o.list, s)
	}
}

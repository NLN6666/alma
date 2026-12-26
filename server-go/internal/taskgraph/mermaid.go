package taskgraph

// Deterministic Mermaid flowchart TD generator for structured task graphs.
// Mirrors shared/lib/taskGraphMermaid.ts; pinned byte-for-byte by
// shared/lib/testdata/task_graph_vectors.json.

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

type EvidenceRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind,omitempty"`
	Ref  string `json:"ref"`
	Note string `json:"note,omitempty"`
}

type Node struct {
	GraphID        string        `json:"graphId"`
	ID             string        `json:"id"`
	Scope          string        `json:"scope"`
	ProjectID      *string       `json:"projectId,omitempty"`
	SwarmID        *string       `json:"swarmId,omitempty"`
	ThreadID       *string       `json:"threadId,omitempty"`
	AgentID        *string       `json:"agentId,omitempty"`
	Type           string        `json:"type"`
	Title          string        `json:"title"`
	Status         string        `json:"status"`
	Expect         *string       `json:"expect,omitempty"`
	Actual         *string       `json:"actual,omitempty"`
	Summary        *string       `json:"summary,omitempty"`
	Evidence       []EvidenceRef `json:"evidence"`
	Revision       int           `json:"revision"`
	AllowPromotion bool          `json:"allowPromotion"`
	NeedsReverify  bool          `json:"needsReverify,omitempty"`
	UpdatedBy      *string       `json:"updatedBy,omitempty"`
	CreatedAt      string        `json:"createdAt"`
	UpdatedAt      string        `json:"updatedAt"`
}

type Edge struct {
	GraphID    string  `json:"graphId"`
	FromNodeID string  `json:"fromNodeId"`
	ToNodeID   string  `json:"toNodeId"`
	Relation   string  `json:"relation"`
	Note       *string `json:"note,omitempty"`
	CreatedAt  string  `json:"createdAt"`
}

type Snapshot struct {
	GraphID      string  `json:"graphId"`
	Scope        string  `json:"scope,omitempty"`
	ProjectID    *string `json:"projectId,omitempty"`
	SwarmID      *string `json:"swarmId,omitempty"`
	Revision     int     `json:"revision"`
	Nodes        []Node  `json:"nodes"`
	Edges        []Edge  `json:"edges"`
	ChangedNodes []Node  `json:"changedNodes,omitempty"`
}

var ValidNodeTypes = map[string]bool{
	"task": true, "experiment": true, "decision": true,
	"hypothesis": true, "verification": true, "artifact": true,
}

var ValidNodeStatuses = map[string]bool{
	"pending": true, "in_progress": true, "done": true,
	"rejected": true, "blocked": true, "invalidated": true, "superseded": true,
}

var ValidEdgeRelations = map[string]bool{
	"depends_on": true, "derived_from": true, "contradicts": true,
	"supersedes": true, "verifies": true,
}

// SanitizeLabel removes characters that confuse Alma's native MyGo Mermaid parser.
func SanitizeLabel(raw string, maxLen int) string {
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		switch r {
		case '\r', '\n', '\t':
			b.WriteByte(' ')
		case ';':
			b.WriteByte(',')
		case '"':
			b.WriteByte('\'')
		case '|':
			b.WriteByte('/')
		case '[', '{':
			b.WriteByte('(')
		case ']', '}':
			b.WriteByte(')')
		default:
			b.WriteRune(r)
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	if maxLen > 0 && utf8.RuneCountInString(s) > maxLen {
		rs := []rune(s)
		s = string(rs[:maxLen-1]) + "…"
	}
	return s
}

// SafeID maps a node id onto a Mermaid-safe identifier.
func SafeID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return "node"
	}
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	c := out[0]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
		return "n_" + out
	}
	return out
}

func formatNodeLine(n Node) string {
	sid := SafeID(n.ID)
	title := SanitizeLabel(n.Title, 48)
	if title == "" {
		title = sid
	}
	meta := []string{n.Status}
	if n.AgentID != nil && *n.AgentID != "" {
		meta = append(meta, "@"+SanitizeLabel(*n.AgentID, 24))
	}
	if len(n.Evidence) > 0 {
		meta = append(meta, fmt.Sprintf("ev:%d", len(n.Evidence)))
	}
	if n.NeedsReverify {
		meta = append(meta, "!reverify")
	}
	label := fmt.Sprintf(`"%s · %s<br/>%s"`, SanitizeLabel(n.ID, 24), title, strings.Join(meta, " · "))
	if n.Status == "done" {
		return fmt.Sprintf("    %s([%s])", sid, label)
	}
	if n.Status == "rejected" || n.Status == "invalidated" {
		return fmt.Sprintf("    %s{{%s}}", sid, label)
	}
	if n.Type == "decision" || n.Type == "verification" {
		return fmt.Sprintf("    %s{%s}", sid, label)
	}
	return fmt.Sprintf("    %s[%s]", sid, label)
}

func formatEdgeLine(e Edge) string {
	from := SafeID(e.FromNodeID)
	to := SafeID(e.ToNodeID)
	switch e.Relation {
	case "depends_on":
		return fmt.Sprintf("    %s --> %s", to, from)
	case "derived_from":
		return fmt.Sprintf("    %s -->|derived| %s", to, from)
	case "verifies":
		return fmt.Sprintf("    %s -->|verify| %s", to, from)
	case "contradicts":
		return fmt.Sprintf("    %s -.->|contradicts| %s", from, to)
	case "supersedes":
		return fmt.Sprintf("    %s ==>|supersedes| %s", from, to)
	default:
		return fmt.Sprintf("    %s --> %s", to, from)
	}
}

// RenderMermaid generates deterministic Mermaid flowchart TD text.
func RenderMermaid(nodes []Node, edges []Edge) string {
	if len(nodes) == 0 {
		return ""
	}
	sortedNodes := append([]Node(nil), nodes...)
	sort.Slice(sortedNodes, func(i, j int) bool { return sortedNodes[i].ID < sortedNodes[j].ID })
	ids := make(map[string]bool, len(sortedNodes))
	for _, n := range sortedNodes {
		ids[n.ID] = true
	}
	sortedEdges := make([]Edge, 0, len(edges))
	for _, e := range edges {
		if ids[e.FromNodeID] && ids[e.ToNodeID] {
			sortedEdges = append(sortedEdges, e)
		}
	}
	sort.Slice(sortedEdges, func(i, j int) bool {
		a, b := sortedEdges[i], sortedEdges[j]
		if a.Relation != b.Relation {
			return a.Relation < b.Relation
		}
		if a.FromNodeID != b.FromNodeID {
			return a.FromNodeID < b.FromNodeID
		}
		return a.ToNodeID < b.ToNodeID
	})
	lines := make([]string, 0, 1+len(sortedNodes)+len(sortedEdges))
	lines = append(lines, "flowchart TD")
	for _, n := range sortedNodes {
		lines = append(lines, formatNodeLine(n))
	}
	for _, e := range sortedEdges {
		lines = append(lines, formatEdgeLine(e))
	}
	return strings.Join(lines, "\n")
}

// FormatContext renders the compact LLM working-memory block.
func FormatContext(s Snapshot, sinceRev int, cliPrefix string) string {
	if len(s.Nodes) == 0 {
		return ""
	}
	if cliPrefix == "" {
		if s.SwarmID != nil && *s.SwarmID != "" {
			cliPrefix = "alma swarm"
		} else {
			cliPrefix = "alma graph"
		}
	}
	counts := map[string]int{}
	for _, n := range s.Nodes {
		counts[n.Status]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s:%d", k, counts[k]))
	}
	lines := []string{
		fmt.Sprintf("## Task Graph (%s, rev %d, %s)", s.GraphID, s.Revision, strings.Join(parts, " ")),
		"",
		"```mermaid",
		RenderMermaid(s.Nodes, s.Edges),
		"```",
	}
	sortedNodes := append([]Node(nil), s.Nodes...)
	sort.Slice(sortedNodes, func(i, j int) bool { return sortedNodes[i].ID < sortedNodes[j].ID })
	var rejected []string
	var reverify []string
	var delta []string
	for _, n := range sortedNodes {
		if n.Status == "rejected" || n.Status == "invalidated" {
			detail := n.Title
			if n.Actual != nil && *n.Actual != "" {
				detail = *n.Actual
			} else if n.Summary != nil && *n.Summary != "" {
				detail = *n.Summary
			} else if n.Expect != nil && *n.Expect != "" {
				detail = *n.Expect
			}
			var evIDs []string
			for _, ev := range n.Evidence {
				if ev.ID != "" {
					evIDs = append(evIDs, ev.ID)
				}
			}
			evStr := ""
			if len(evIDs) > 0 {
				evStr = " [evidence: " + strings.Join(evIDs, ", ") + "]"
			}
			rejected = append(rejected, fmt.Sprintf("- ✗ %s (%s): %s%s", n.ID, n.Title, SanitizeLabel(detail, 140), evStr))
		}
		if n.NeedsReverify {
			reverify = append(reverify, n.ID)
		}
		if sinceRev > 0 && n.Revision > sinceRev {
			delta = append(delta, fmt.Sprintf("%s(%s)", n.ID, n.Status))
		}
	}
	if len(rejected) > 0 {
		lines = append(lines, "", "Rejected / invalidated paths (do not retry blindly):")
		lines = append(lines, rejected...)
	}
	if sinceRev > 0 && len(delta) > 0 {
		lines = append(lines, "", fmt.Sprintf("Updated since rev %d: %s", sinceRev, strings.Join(delta, ", ")))
	}
	if len(reverify) > 0 {
		lines = append(lines, "", "Needs re-verification: "+strings.Join(reverify, ", "))
	}
	lines = append(lines, "", fmt.Sprintf("Inspect node evidence with `%s evidence <nodeId>`. Update state with `%s node <nodeId> ...`.", cliPrefix, cliPrefix))
	return strings.Join(lines, "\n")
}

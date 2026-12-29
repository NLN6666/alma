// Package toolpolicy implements metadata classification, effective Effect
// resolution, visibility filtering, dispatch authorization, audit records,
// and offline BM25 tool discovery for server-go (ARC v2.0 §§2-6).
package toolpolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
	"unicode"
)

// ClassificationVersion is bumped whenever classification rules or aliases change.
const ClassificationVersion = "cls-v1"

// Operation expresses business intent (PRD R3 / ARC §3).
type Operation string

const (
	OpSearch  Operation = "SEARCH"
	OpRead    Operation = "READ"
	OpCreate  Operation = "CREATE"
	OpUpdate  Operation = "UPDATE"
	OpDelete  Operation = "DELETE"
	OpExecute Operation = "EXECUTE"
	OpUnknown Operation = "UNKNOWN"
)

// IsValidOperation reports whether op is a known Operation enum value.
func IsValidOperation(op Operation) bool {
	switch op {
	case OpSearch, OpRead, OpCreate, OpUpdate, OpDelete, OpExecute, OpUnknown:
		return true
	}
	return false
}

// Source identifies where a tool implementation originated.
type Source string

const (
	SourceBuiltin Source = "builtin"
	SourceMCP     Source = "mcp"
	SourcePlugin  Source = "plugin"
)

// IsValidSource reports whether s is a known Source enum value.
func IsValidSource(s Source) bool {
	switch s {
	case SourceBuiltin, SourceMCP, SourcePlugin:
		return true
	}
	return false
}

// Tri represents a three-valued boolean (nil = unknown/missing).
type Tri = *bool

// BoolPtr returns a pointer to b.
func BoolPtr(b bool) Tri { return &b }

// TriTrue returns true iff t is non-nil and *t is true.
func TriTrue(t Tri) bool { return t != nil && *t }

// TriFalse returns true iff t is non-nil and *t is false.
func TriFalse(t Tri) bool { return t != nil && !*t }

// Effect captures effective side-effect properties, separate from raw hints.
type Effect struct {
	ReadOnly    Tri `json:"readOnly"`
	Destructive Tri `json:"destructive"`
	Idempotent  Tri `json:"idempotent"`
	External    Tri `json:"external"`
}

// EvidenceSource records why an Effect field holds its value.
type EvidenceSource string

const (
	EvidencePolicy      EvidenceSource = "policy"
	EvidenceAdapter     EvidenceSource = "adapter"
	EvidenceTrustedHint EvidenceSource = "trusted_hint"
	EvidenceUnknown     EvidenceSource = "unknown"
)

// EffectEvidence tracks evidence per Effect field.
type EffectEvidence struct {
	ReadOnly    EvidenceSource `json:"readOnly"`
	Destructive EvidenceSource `json:"destructive"`
	Idempotent  EvidenceSource `json:"idempotent"`
	External    EvidenceSource `json:"external"`
}

// ClassificationSource records how Operation/Resource were assigned.
type ClassificationSource string

const (
	ClassOverride ClassificationSource = "override"
	ClassMetadata ClassificationSource = "metadata"
	ClassRule     ClassificationSource = "rule"
	ClassModel    ClassificationSource = "model"
	ClassUnknown  ClassificationSource = "unknown"
)

// ToolInput is the raw input describing a registered tool before classification.
type ToolInput struct {
	Key         string
	APIName     string
	Source      Source
	ServerID    string
	ServerAlias string
	NativeName  string
	Description string
	InputSchema map[string]any
	Annotations map[string]any
	Meta        map[string]any
	Aliases     []string
}

// ToolOverride carries a trusted local policy or reviewed adapter override.
type ToolOverride struct {
	Operation   Operation
	Resource    []string
	Aliases     []string
	Effect      *Effect
	Evidence    *EffectEvidence
	TrustedHint bool
	EgressID    string
	EgressAllow []string
}

// ToolRecord is the normalized, versioned tool metadata contract (ARC §3).
type ToolRecord struct {
	PanelPreferred       bool                 `json:"-"`
	Key                  string               `json:"key"`
	APIName              string               `json:"apiName"`
	Source               Source               `json:"source"`
	ServerID             string               `json:"serverId,omitempty"`
	ServerAlias          string               `json:"serverAlias,omitempty"`
	NativeName           string               `json:"nativeName"`
	Operation            Operation            `json:"operation"`
	Resource             []string             `json:"resource"`
	Aliases              []string             `json:"aliases,omitempty"`
	Description          string               `json:"description"`
	InputSchema          map[string]any       `json:"inputSchema,omitempty"`
	Annotations          map[string]any       `json:"annotations,omitempty"`
	Meta                 map[string]any       `json:"meta,omitempty"`
	Effect               Effect               `json:"effect"`
	Evidence             EffectEvidence       `json:"evidence"`
	ClassificationSource ClassificationSource `json:"classificationSource"`
	Conflict             bool                 `json:"conflict,omitempty"`
	ConflictReason       string               `json:"conflictReason,omitempty"`
	EgressID             string               `json:"egressId,omitempty"`
	EgressAllow          []string             `json:"egressAllow,omitempty"`
	Revision             string               `json:"revision"`
}

// CanonicalKey builds a lossless internal key matching TS JSON.stringify([source, server, name])
// so UTF-8 byte tie-breaks match across TS and Go.
func CanonicalKey(src Source, serverID, nativeName string) string {
	b, _ := json.Marshal([]string{string(src), serverID, nativeName})
	return string(b)
}

// ClassifyOptions configures tool classification and overrides.
type ClassifyOptions struct {
	Overrides      map[string]ToolOverride // keyed by ToolRecord.Key or APIName
	TrustedServers map[string]bool         // server IDs whose hints are trusted
}

// ClassifyTool classifies raw tool metadata into a versioned ToolRecord.
// Raw MCP annotations and _meta are treated as untrusted data unless the
// server is explicitly trusted or a local override/adapter covers the tool.
func ClassifyTool(in ToolInput, opts ClassifyOptions) ToolRecord {
	key := in.Key
	if key == "" {
		key = CanonicalKey(in.Source, in.ServerID, in.NativeName)
	}
	rec := ToolRecord{
		Key:                  key,
		APIName:              in.APIName,
		Source:               in.Source,
		ServerID:             in.ServerID,
		ServerAlias:          in.ServerAlias,
		NativeName:           in.NativeName,
		Operation:            OpUnknown,
		Resource:             []string{},
		Aliases:              append([]string(nil), in.Aliases...),
		Description:          in.Description,
		InputSchema:          cloneMap(in.InputSchema),
		Annotations:          cloneMap(in.Annotations),
		Meta:                 cloneMap(in.Meta),
		Evidence:             EffectEvidence{ReadOnly: EvidenceUnknown, Destructive: EvidenceUnknown, Idempotent: EvidenceUnknown, External: EvidenceUnknown},
		ClassificationSource: ClassUnknown,
	}

	// Lookup override by canonical key first, then apiName.
	var ov *ToolOverride
	if opts.Overrides != nil {
		if o, ok := opts.Overrides[key]; ok {
			cp := o
			ov = &cp
		} else if in.APIName != "" {
			if o, ok := opts.Overrides[in.APIName]; ok {
				cp := o
				ov = &cp
			}
		}
	}

	// 1. Operation & Resource classification.
	if ov != nil && ov.Operation != "" && IsValidOperation(ov.Operation) {
		rec.Operation = ov.Operation
		rec.ClassificationSource = ClassOverride
		if len(ov.Resource) > 0 {
			rec.Resource = append([]string(nil), ov.Resource...)
		}
		if len(ov.Aliases) > 0 {
			rec.Aliases = mergeUnique(rec.Aliases, ov.Aliases)
		}
		rec.EgressID = ov.EgressID
		rec.EgressAllow = append([]string(nil), ov.EgressAllow...)
	} else if op, res, ok := classifyFromMeta(in.Meta); ok {
		rec.Operation = op
		rec.Resource = res
		rec.ClassificationSource = ClassMetadata
	} else if op, res := classifyByRule(in.NativeName, in.Description, in.ServerID); op != OpUnknown || len(res) > 0 {
		rec.Operation = op
		rec.Resource = res
		if op != OpUnknown {
			rec.ClassificationSource = ClassRule
		}
	}

	// Fill missing resource via rule if override omitted it.
	if len(rec.Resource) == 0 {
		_, res := classifyByRule(in.NativeName, in.Description, in.ServerID)
		rec.Resource = res
	}

	// 2. Effect resolution (separate from raw annotations).
	hintRO, hasHintRO := readBoolAnnotation(in.Annotations, "readOnlyHint")
	hintDest, hasHintDest := readBoolAnnotation(in.Annotations, "destructiveHint")
	hintIdemp, hasHintIdemp := readBoolAnnotation(in.Annotations, "idempotentHint")
	trustedServer := opts.TrustedServers != nil && opts.TrustedServers[in.ServerID]
	if ov != nil && ov.TrustedHint {
		trustedServer = true
	}

	// Apply explicit override effect & evidence.
	if ov != nil && ov.Effect != nil {
		rec.Effect = *ov.Effect
		if ov.Evidence != nil {
			rec.Evidence = *ov.Evidence
		} else {
			if ov.Effect.ReadOnly != nil {
				rec.Evidence.ReadOnly = EvidenceAdapter
			}
			if ov.Effect.Destructive != nil {
				rec.Evidence.Destructive = EvidenceAdapter
			}
			if ov.Effect.Idempotent != nil {
				rec.Evidence.Idempotent = EvidenceAdapter
			}
			if ov.Effect.External != nil {
				rec.Evidence.External = EvidenceAdapter
			}
		}
	} else if trustedServer {
		if hasHintRO {
			rec.Effect.ReadOnly = BoolPtr(hintRO)
			rec.Evidence.ReadOnly = EvidenceTrustedHint
		}
		if hasHintDest {
			rec.Effect.Destructive = BoolPtr(hintDest)
			rec.Evidence.Destructive = EvidenceTrustedHint
		}
		if hasHintIdemp {
			rec.Effect.Idempotent = BoolPtr(hintIdemp)
			rec.Evidence.Idempotent = EvidenceTrustedHint
		}
		// openWorldHint does NOT map directly to external (ARC §3.1).
	}

	// 3. Conflict detection: raw readOnlyHint=true contradicting a mutating
	// operation or override/adapter readOnly=false.
	if hasHintRO && hintRO {
		if isMutatingOp(rec.Operation) {
			rec.Conflict = true
			rec.ConflictReason = "readOnlyHint=true contradicts mutating operation " + string(rec.Operation)
		} else if TriFalse(rec.Effect.ReadOnly) {
			rec.Conflict = true
			rec.ConflictReason = "readOnlyHint=true contradicts effective readOnly=false"
		}
	}
	if hasHintRO && !hintRO && TriTrue(rec.Effect.ReadOnly) && rec.Evidence.ReadOnly != EvidencePolicy && rec.Evidence.ReadOnly != EvidenceAdapter {
		rec.Conflict = true
		rec.ConflictReason = "readOnlyHint=false contradicts effective readOnly=true"
	}

	// Compute deterministic content revision over all relevant metadata.
	rec.Revision = ComputeRevision(rec)
	return rec
}

func isMutatingOp(op Operation) bool {
	switch op {
	case OpCreate, OpUpdate, OpDelete, OpExecute:
		return true
	}
	return false
}

// ContractRecord is the cross-runtime effective record, distinct from the
// private cache key (which also carries implementation-specific state).
func ContractRecord(r ToolRecord) (map[string]any, error) {
	fields := map[string]any{
		"key": r.Key, "apiName": r.APIName, "source": r.Source, "serverId": r.ServerID, "serverAlias": r.ServerAlias,
		"nativeName": r.NativeName, "operation": r.Operation, "resource": append([]string{}, r.Resource...),
		"aliases": append([]string{}, r.Aliases...), "description": r.Description, "inputSchema": r.InputSchema,
		"annotations": r.Annotations, "_meta": r.Meta, "effect": r.Effect, "evidence": r.Evidence,
		"classificationSource": r.ClassificationSource, "conflict": r.Conflict,
	}
	if r.ServerID == "" {
		fields["serverId"] = nil
	}
	// Re-encode structs as objects so every level has sorted keys.
	data, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(object); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
	fields["revision"] = hex.EncodeToString(sum[:])
	return fields, nil
}

// ComputeRevision hashes all fields that must invalidate catalog/search caches.
func ComputeRevision(rec ToolRecord) string {
	payload := struct {
		CLS         string         `json:"cls"`
		Key         string         `json:"key"`
		APIName     string         `json:"apiName"`
		Source      Source         `json:"source"`
		ServerID    string         `json:"serverId"`
		ServerAlias string         `json:"serverAlias"`
		NativeName  string         `json:"nativeName"`
		Operation   Operation      `json:"operation"`
		Resource    []string       `json:"resource"`
		Aliases     []string       `json:"aliases"`
		Description string         `json:"description"`
		InputSchema map[string]any `json:"inputSchema"`
		Annotations map[string]any `json:"annotations"`
		Meta        map[string]any `json:"meta"`
		Effect      Effect         `json:"effect"`
		Conflict    bool           `json:"conflict"`
	}{
		CLS:         ClassificationVersion,
		Key:         rec.Key,
		APIName:     rec.APIName,
		Source:      rec.Source,
		ServerID:    rec.ServerID,
		ServerAlias: rec.ServerAlias,
		NativeName:  rec.NativeName,
		Operation:   rec.Operation,
		Resource:    rec.Resource,
		Aliases:     rec.Aliases,
		Description: rec.Description,
		InputSchema: rec.InputSchema,
		Annotations: rec.Annotations,
		Meta:        rec.Meta,
		Effect:      rec.Effect,
		Conflict:    rec.Conflict,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func readBoolAnnotation(ann map[string]any, key string) (bool, bool) {
	if ann == nil {
		return false, false
	}
	v, ok := ann[key]
	if !ok {
		return false, false
	}
	b, isBool := v.(bool)
	return b, isBool
}

func classifyFromMeta(meta map[string]any) (Operation, []string, bool) {
	if meta == nil {
		return OpUnknown, nil, false
	}
	op := OpUnknown
	if s, ok := meta["alma.operation"].(string); ok {
		cand := Operation(strings.ToUpper(strings.TrimSpace(s)))
		if IsValidOperation(cand) {
			op = cand
		}
	}
	var res []string
	if s, ok := meta["alma.resource"].(string); ok && strings.TrimSpace(s) != "" {
		res = []string{strings.ToLower(strings.TrimSpace(s))}
	} else if arr, ok := meta["alma.resource"].([]any); ok {
		for _, it := range arr {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				res = append(res, strings.ToLower(strings.TrimSpace(s)))
			}
		}
	}
	if op != OpUnknown || len(res) > 0 {
		return op, res, true
	}
	return OpUnknown, nil, false
}

func classifyByRule(nativeName, description, serverID string) (Operation, []string) {
	lowerName := strings.TrimSpace(nativeName)
	words := splitNonAlnumLower(camelToSnake(lowerName))
	var op Operation = OpUnknown
	if len(words) > 0 {
		op = verbToOp(words[0])
	}
	if op == OpUnknown {
		prose := strings.Fields(strings.ToLower(strings.TrimSpace(description)))
		if len(prose) > 0 {
			op = verbToOp(prose[0])
		}
	}
	res := deriveResource(words)
	if res == "" {
		return op, []string{}
	}
	return op, []string{res}
}

func camelToSnake(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(rs[i-1]) {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func splitNonAlnumLower(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func deriveResource(words []string) string {
	if len(words) <= 1 {
		return ""
	}
	res := strings.Join(words[1:], "_")
	res = singularizeResource(res)
	if res == "pr" || res == "pr_diff" {
		res = "pull_request"
	}
	return res
}

func singularizeResource(s string) string {
	switch {
	case strings.HasSuffix(s, "ies"):
		return strings.TrimSuffix(s, "ies") + "y"
	case strings.HasSuffix(s, "ches"):
		return strings.TrimSuffix(s, "ches") + "ch"
	case strings.HasSuffix(s, "s"):
		return strings.TrimSuffix(s, "s")
	}
	return s
}

func verbToOp(tok string) Operation {
	switch tok {
	case "list", "search", "find", "filter", "browse":
		return OpSearch
	case "get", "read", "fetch", "view", "show", "inspect":
		return OpRead
	case "create", "new", "post", "add", "upload", "open":
		return OpCreate
	case "update", "set", "edit", "modify", "patch", "toggle", "rename":
		return OpUpdate
	case "delete", "remove", "rm", "drop", "destroy":
		return OpDelete
	case "claim", "submit", "start", "merge", "rerun", "retry", "approve", "close", "run", "execute", "trigger", "deploy":
		return OpExecute
	}
	return OpUnknown
}

func descToOp(lowerDesc string) Operation {
	switch {
	case strings.Contains(lowerDesc, "删除"), strings.Contains(lowerDesc, "移除"):
		return OpDelete
	case strings.Contains(lowerDesc, "领取"), strings.Contains(lowerDesc, "提交"), strings.Contains(lowerDesc, "送审"),
		strings.Contains(lowerDesc, "合并"), strings.Contains(lowerDesc, "重跑"), strings.Contains(lowerDesc, "重新运行"),
		strings.Contains(lowerDesc, "开始任务"), strings.Contains(lowerDesc, "审批"):
		return OpExecute
	case strings.Contains(lowerDesc, "创建"), strings.Contains(lowerDesc, "新建"), strings.Contains(lowerDesc, "添加评论"),
		strings.Contains(lowerDesc, "发布评论"), strings.Contains(lowerDesc, "上传"):
		return OpCreate
	case strings.Contains(lowerDesc, "更新"), strings.Contains(lowerDesc, "修改"), strings.Contains(lowerDesc, "勾选"):
		return OpUpdate
	case strings.Contains(lowerDesc, "搜索"), strings.Contains(lowerDesc, "查找"), strings.Contains(lowerDesc, "筛选"),
		strings.Contains(lowerDesc, "列举"), strings.Contains(lowerDesc, "列表"):
		return OpSearch
	case strings.Contains(lowerDesc, "查看"), strings.Contains(lowerDesc, "获取"), strings.Contains(lowerDesc, "读取"):
		return OpRead
	}
	return OpUnknown
}

var knownResources = []struct {
	needle   string
	resource string
}{
	{"pull_request", "pull_request"},
	{"pr_diff", "pull_request"},
	{"merge_pr", "pull_request"},
	{"create_pr", "pull_request"},
	{"list_prs", "pull_request"},
	{"get_pr", "pull_request"},
	{"check", "check"},
	{"workflow", "workflow"},
	{"rerun_ci", "workflow"},
	{"list_runs", "workflow"},
	{"delivery", "delivery"},
	{"comment", "comment"},
	{"dependency", "dependency"},
	{"dependencies", "dependency"},
	{"attachment", "attachment"},
	{"checklist", "checklist"},
	{"toggle_item", "checklist"},
	{"issue", "issue"},
	{"branch", "branch"},
	{"commit", "commit"},
	{"review", "review"},
	{"reviewer", "reviewer"},
	{"project", "project"},
	{"people", "member"},
	{"member", "member"},
	{"policy", "policy"},
	{"tag", "tag"},
	{"file", "file"},
	{"tree", "tree"},
	{"release", "release"},
	{"blame", "blame"},
	{"fork", "fork"},
	{"license", "license"},
	{"patch", "patch"},
	{"milestone", "milestone"},
	{"repository", "repository"},
	{"repo", "repository"},
	{"board", "board"},
	{"progress", "progress"},
	{"event", "event"},
	{"owner", "owner"},
	{"estimate", "estimate"},
	{"risk", "risk"},
	{"priority", "priority"},
	{"label", "label"},
	{"team", "team"},
	{"budget", "budget"},
	{"calendar", "calendar"},
	{"sprint", "sprint"},
	{"activity", "activity"},
	{"preview", "preview"},
	{"report", "report"},
	{"log", "log"},
	{"task", "task"},
}

func extractResources(lowerName, description string) []string {
	text := lowerName + " " + strings.ToLower(description)
	var out []string
	seen := map[string]bool{}
	for _, kr := range knownResources {
		if strings.Contains(lowerName, kr.needle) {
			if !seen[kr.resource] {
				seen[kr.resource] = true
				out = append(out, kr.resource)
			}
		}
	}
	if len(out) == 0 {
		for _, kr := range knownResources {
			if strings.Contains(text, kr.needle) {
				if !seen[kr.resource] {
					seen[kr.resource] = true
					out = append(out, kr.resource)
				}
			}
		}
	}
	return out
}

func splitIdentifierTokens(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, strings.ToLower(cur.String()))
			cur.Reset()
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if r == '_' || r == '-' || r == '.' || r == ':' || r == '/' || unicode.IsSpace(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && (unicode.IsLower(runes[i-1]) || (i+1 < len(runes) && unicode.IsLower(runes[i+1]))) {
			flush()
		}
		cur.WriteRune(r)
	}
	flush()
	return out
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func mergeUnique(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range b {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

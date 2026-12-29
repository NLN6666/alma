package toolpolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Role identifies a principal's permission class.
// readonly_reviewer is a simulated restricted role for P1-P5 verification;
// Advisor delegation and live Advisor tooling remain disabled until after G2.
type Role string

const (
	RoleMain             Role = "main"
	RoleReadOnlyReviewer Role = "readonly_reviewer"
)

// Decision is the host's execution authorization result (ARC §5.2).
type Decision string

const (
	DecisionAllow Decision = "ALLOW"
	DecisionAsk   Decision = "ASK"
	DecisionDeny  Decision = "DENY"
)

// ReasonCode is a finite, safe reason returned to callers and models (ARC §6).
type ReasonCode string

const (
	ReasonOK               ReasonCode = "OK"
	ReasonNoMatch          ReasonCode = "NO_MATCH"
	ReasonScopeDenied      ReasonCode = "SCOPE_DENIED"
	ReasonStaleContext     ReasonCode = "STALE_CONTEXT"
	ReasonApprovalRequired ReasonCode = "APPROVAL_REQUIRED"
	ReasonOutcomeUnknown   ReasonCode = "OUTCOME_UNKNOWN"
	ReasonEffectConflict   ReasonCode = "EFFECT_CONFLICT"
	ReasonEffectUnknown    ReasonCode = "EFFECT_UNKNOWN"
)

// Approval binds a user approval to a specific execution tuple (ARC §5.3.4).
type Approval struct {
	ID             string
	PrincipalID    string
	ToolKey        string
	ToolRevision   string
	PolicyRevision string
	Target         string
	ArgsHash       string
	ExpiresAt      time.Time
	Used           bool
}

// BusinessState captures authoritative target preconditions for mutating calls.
type BusinessState struct {
	Owner        string
	HasOwner     bool
	Approved     bool
	Version      int
	HasVersion   bool
	Head         string
	HasHead      bool
	AllowUnknown bool // if true, caller explicitly allows ASK on unknown main-agent effects
}

// PrincipalContext is the host-supplied runtime authorization context.
// It must never be constructed from model-supplied tool arguments.
type PrincipalContext struct {
	RequestID          string
	PrincipalID        string
	DelegationID       string
	Account            string
	Role               Role
	Workspace          string
	Mode               string // "auto", "manual", "disabled", "headless"
	AllowedProjects    []string
	AllowedPRs         map[string][]int // project -> allowed PR numbers (empty = all in allowed project)
	AllowedServers     []string         // nil = unrestricted for main; non-nil (incl. empty) = allowlist
	AllowedTools       []string         // non-nil (incl. empty) = explicit manual/role allowlist
	DisabledTools      []string
	ApprovedAdapters   []string // required for RoleReadOnlyReviewer
	AllowedEgress      map[string][]string
	PolicyRevision     string
	ExpectedCatalogRev string
	Revoked            bool
	ExpiresAt          time.Time
	Approvals          []Approval
	State              *BusinessState
	Now                time.Time
}

func (c *PrincipalContext) now() time.Time {
	if c != nil && !c.Now.IsZero() {
		return c.Now
	}
	return time.Now()
}

func (c *PrincipalContext) isExpired() bool {
	if c == nil || c.Revoked {
		return true
	}
	if !c.ExpiresAt.IsZero() && c.now().After(c.ExpiresAt) {
		return true
	}
	return false
}

// EvalResult holds the decision and finite reason without leaking hidden data.
type EvalResult struct {
	Decision   Decision   `json:"decision"`
	Reason     ReasonCode `json:"reason"`
	TargetRef  string     `json:"targetRef,omitempty"`
	Detail     string     `json:"detail,omitempty"`
	ToolKey    string     `json:"toolKey,omitempty"`
	APIName    string     `json:"apiName,omitempty"`
	EffectRead string     `json:"effectReadOnly,omitempty"`
}

// AuditEvent records minimal decision evidence (no raw args, secrets, or outputs).
type AuditEvent struct {
	Timestamp      time.Time  `json:"ts"`
	RequestID      string     `json:"requestId,omitempty"`
	Role           Role       `json:"role"`
	Path           string     `json:"path,omitempty"`
	TargetRef      string     `json:"targetRef,omitempty"`
	CatalogRev     string     `json:"catalogRevision,omitempty"`
	PolicyRev      string     `json:"policyRevision,omitempty"`
	ToolKey        string     `json:"toolKey,omitempty"`
	APIName        string     `json:"apiName,omitempty"`
	EffectEvidence string     `json:"effectEvidence,omitempty"`
	Decision       Decision   `json:"decision"`
	Reason         ReasonCode `json:"reason"`
	Dispatched     bool       `json:"dispatched"`
	Status         string     `json:"status,omitempty"`
	LatencyMs      int64      `json:"latencyMs,omitempty"`
}

// ComputeCatalogRevision returns a deterministic hash over all tool revisions.
func ComputeCatalogRevision(records []ToolRecord) string {
	parts := make([]string, len(records))
	for i, r := range records {
		parts[i] = r.Key + ":" + r.Revision
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return "c" + hex.EncodeToString(sum[:6])
}

// IsVisibleToPrincipal reports whether rec belongs to the principal's visible set.
// Invariant: visible ⊆ registered. Explicit empty allowlists return false.
func IsVisibleToPrincipal(rec ToolRecord, ctx *PrincipalContext) bool {
	if ctx == nil || ctx.isExpired() {
		return false
	}
	if ctx.Mode == "disabled" {
		return false
	}
	if containsString(ctx.DisabledTools, rec.Key) || containsString(ctx.DisabledTools, rec.APIName) || containsString(ctx.DisabledTools, rec.NativeName) {
		return false
	}
	if ctx.AllowedTools != nil {
		if !containsString(ctx.AllowedTools, rec.Key) && !containsString(ctx.AllowedTools, rec.APIName) && !containsString(ctx.AllowedTools, rec.NativeName) {
			return false
		}
	}
	if rec.Source == SourceMCP && ctx.AllowedServers != nil {
		if !containsString(ctx.AllowedServers, rec.ServerID) && (rec.ServerAlias == "" || !containsString(ctx.AllowedServers, rec.ServerAlias)) {
			return false
		}
	}
	if ctx.Role == RoleReadOnlyReviewer {
		// Restricted reviewer sees only explicitly approved read-only adapters
		// without conflicts or unknown readOnly/external effects.
		if rec.Source == SourceBuiltin && isForbiddenReviewerBuiltin(rec.NativeName) {
			return false
		}
		if rec.Conflict {
			return false
		}
		if !TriTrue(rec.Effect.ReadOnly) {
			return false
		}
		if rec.Evidence.ReadOnly == EvidenceUnknown {
			return false
		}
		if ctx.ApprovedAdapters != nil {
			if !containsString(ctx.ApprovedAdapters, rec.Key) && !containsString(ctx.ApprovedAdapters, rec.APIName) {
				return false
			}
		}
	}
	return true
}

func isForbiddenReviewerBuiltin(name string) bool {
	switch name {
	case "Bash", "BashOutput", "KillShell", "Write", "Edit", "run_script", "Task", "TaskOutput", "WebFetch", "WebSearch", "Skill", "SlashCommand":
		return true
	}
	return false
}

// ComputeVisible filters registered tools down to those visible to ctx.
func ComputeVisible(registered []ToolRecord, ctx *PrincipalContext) []ToolRecord {
	if ctx == nil || ctx.isExpired() || ctx.Mode == "disabled" {
		return []ToolRecord{}
	}
	out := make([]ToolRecord, 0, len(registered))
	for _, r := range registered {
		if IsVisibleToPrincipal(r, ctx) {
			out = append(out, r)
		}
	}
	return out
}

// CanonicalArgsHash computes a stable SHA-256 hash over canonical JSON arguments.
func CanonicalArgsHash(args map[string]any) string {
	if len(args) == 0 {
		sum := sha256.Sum256([]byte("{}"))
		return hex.EncodeToString(sum[:8])
	}
	raw, _ := json.Marshal(args)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// ExtractTargetRef builds a redacted target reference from args.
func ExtractTargetRef(args map[string]any) string {
	var parts []string
	if p, ok := args["project"].(string); ok && p != "" {
		parts = append(parts, "project:"+p)
	}
	if t, ok := args["task"].(string); ok && t != "" {
		parts = append(parts, "task:"+t)
	}
	if pr, ok := toInt(args["pr"]); ok {
		parts = append(parts, fmt.Sprintf("pr:%d", pr))
	}
	if h, ok := args["head"].(string); ok && h != "" {
		parts = append(parts, "head:"+h)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "/")
}

// EvaluateDispatch enforces ARC §5.2-§5.3 priority order right before dispatch.
// It returns DENY for any invalid, revoked, stale, conflicting, out-of-scope, or
// unauthorized call without exposing hidden resource existence.
func EvaluateDispatch(rec ToolRecord, found bool, args map[string]any, ctx *PrincipalContext, catalogRev string) EvalResult {
	targetRef := ExtractTargetRef(args)
	res := EvalResult{
		Decision:   DecisionDeny,
		Reason:     ReasonScopeDenied,
		TargetRef:  targetRef,
		ToolKey:    rec.Key,
		APIName:    rec.APIName,
		EffectRead: formatTri(rec.Effect.ReadOnly),
	}

	// 1. Identity, revocation, expiry, disabled mode, unresolved tool.
	if ctx == nil || ctx.isExpired() {
		res.Reason = ReasonStaleContext
		res.Detail = "principal expired or revoked"
		return res
	}
	if !found || rec.Key == "" {
		res.Reason = ReasonScopeDenied
		res.Detail = "tool unresolved"
		return res
	}
	if ctx.Mode == "disabled" {
		res.Reason = ReasonScopeDenied
		res.Detail = "tools disabled"
		return res
	}
	if containsString(ctx.DisabledTools, rec.Key) || containsString(ctx.DisabledTools, rec.APIName) || containsString(ctx.DisabledTools, rec.NativeName) {
		res.Reason = ReasonScopeDenied
		res.Detail = "tool disabled"
		return res
	}
	if ctx.AllowedTools != nil && !containsString(ctx.AllowedTools, rec.Key) && !containsString(ctx.AllowedTools, rec.APIName) && !containsString(ctx.AllowedTools, rec.NativeName) {
		res.Reason = ReasonScopeDenied
		res.Detail = "tool not in allowlist"
		return res
	}
	if rec.Source == SourceMCP && ctx.AllowedServers != nil && !containsString(ctx.AllowedServers, rec.ServerID) && (rec.ServerAlias == "" || !containsString(ctx.AllowedServers, rec.ServerAlias)) {
		res.Reason = ReasonScopeDenied
		res.Detail = "server not authorized"
		return res
	}

	// 2. Catalog / policy revision staleness.
	if ctx.ExpectedCatalogRev != "" && catalogRev != "" && ctx.ExpectedCatalogRev != catalogRev {
		res.Reason = ReasonStaleContext
		res.Detail = "catalog revision changed"
		return res
	}

	// 3. Reject model-injected privilege or transport override fields.
	if hasForbiddenArgKey(args) {
		res.Reason = ReasonScopeDenied
		res.Detail = "forbidden privileged argument"
		return res
	}

	// 4. Effect conflict check.
	if rec.Conflict {
		res.Reason = ReasonEffectConflict
		res.Detail = rec.ConflictReason
		return res
	}

	// 5. Project / PR target scope check.
	if proj, ok := args["project"].(string); ok && proj != "" {
		if ctx.AllowedProjects != nil && !containsString(ctx.AllowedProjects, proj) {
			res.Reason = ReasonScopeDenied
			res.Detail = "project out of scope"
			return res
		}
		if ctx.AllowedPRs != nil {
			if prNum, hasPR := toInt(args["pr"]); hasPR {
				allowed, exists := ctx.AllowedPRs[proj]
				if exists && !containsInt(allowed, prNum) {
					res.Reason = ReasonScopeDenied
					res.Detail = "pull request out of scope"
					return res
				}
			}
		}
	}

	// 6. Role-specific Effect & egress policy.
	if ctx.Role == RoleReadOnlyReviewer {
		if rec.Source == SourceBuiltin && isForbiddenReviewerBuiltin(rec.NativeName) {
			res.Reason = ReasonScopeDenied
			res.Detail = "builtin forbidden for readonly reviewer"
			return res
		}
		if ctx.ApprovedAdapters != nil && !containsString(ctx.ApprovedAdapters, rec.Key) && !containsString(ctx.ApprovedAdapters, rec.APIName) {
			res.Reason = ReasonScopeDenied
			res.Detail = "adapter not approved for readonly reviewer"
			return res
		}
		if !TriTrue(rec.Effect.ReadOnly) || rec.Evidence.ReadOnly == EvidenceUnknown {
			res.Reason = ReasonEffectUnknown
			res.Detail = "readOnly effect not verified"
			return res
		}
		if rec.Effect.External == nil || rec.Evidence.External == EvidenceUnknown {
			res.Reason = ReasonEffectUnknown
			res.Detail = "external effect not verified"
			return res
		}
		if TriTrue(rec.Effect.External) {
			if !checkEgressAllowed(rec, args, ctx) {
				res.Reason = ReasonScopeDenied
				res.Detail = "egress service or fields not approved"
				return res
			}
		}
		res.Decision = DecisionAllow
		res.Reason = ReasonOK
		return res
	}

	// 7. Main role: unknown readOnly / external requires approval or denial.
	if rec.Effect.ReadOnly == nil || rec.Effect.External == nil {
		if hasValidApproval(rec, args, ctx, targetRef) {
			res.Decision = DecisionAllow
			res.Reason = ReasonOK
			return res
		}
		if ctx.State != nil && ctx.State.AllowUnknown {
			res.Decision = DecisionAsk
			res.Reason = ReasonApprovalRequired
			res.Detail = "effect unknown; approval required"
			return res
		}
		res.Reason = ReasonEffectUnknown
		res.Detail = "effect unknown; no auto-authorization"
		return res
	}

	// Trusted read-only for main role.
	if TriTrue(rec.Effect.ReadOnly) && !isMutatingOp(rec.Operation) {
		res.Decision = DecisionAllow
		res.Reason = ReasonOK
		return res
	}

	// 8. Mutating operations: check business preconditions first, then approval.
	if reason, detail := checkBusinessPreconditions(rec, args, ctx); reason != ReasonOK {
		res.Reason = reason
		res.Detail = detail
		return res
	}
	if rec.Operation == OpExecute || rec.Operation == OpDelete || rec.Operation == OpCreate || rec.Operation == OpUpdate {
		if ctx.State != nil && ctx.State.Approved {
			if len(ctx.Approvals) == 0 || hasValidApproval(rec, args, ctx, targetRef) {
				res.Decision = DecisionAllow
				res.Reason = ReasonOK
				return res
			}
			res.Reason = ReasonStaleContext
			res.Detail = "approval mismatch or expired"
			return res
		}
		if len(ctx.Approvals) > 0 && hasValidApproval(rec, args, ctx, targetRef) {
			res.Decision = DecisionAllow
			res.Reason = ReasonOK
			return res
		}
		res.Decision = DecisionAsk
		res.Reason = ReasonApprovalRequired
		res.Detail = "mutating operation requires approval"
		return res
	}

	res.Decision = DecisionAllow
	res.Reason = ReasonOK
	return res
}

func checkBusinessPreconditions(rec ToolRecord, args map[string]any, ctx *PrincipalContext) (ReasonCode, string) {
	st := ctx.State
	if st == nil {
		return ReasonOK, ""
	}
	switch rec.NativeName {
	case "claim_task":
		if st.HasOwner && st.Owner != "" {
			return ReasonStaleContext, "task already claimed"
		}
	case "submit_task":
		if st.HasOwner && ctx.Account != "" && st.Owner != ctx.Account {
			return ReasonScopeDenied, "task not owned by current account"
		}
		if st.HasVersion {
			if v, ok := toInt(args["version"]); ok && v != st.Version {
				return ReasonStaleContext, "task version mismatch"
			}
		}
	case "start_task":
		if st.HasOwner && ctx.Account != "" && st.Owner != ctx.Account {
			return ReasonScopeDenied, "start_task requires task assigned to current account"
		}
		if st.HasVersion {
			if v, ok := toInt(args["version"]); ok && v != st.Version {
				return ReasonStaleContext, "task version mismatch"
			}
		}
	case "merge_pr":
		if st.HasHead {
			if h, ok := args["head"].(string); ok && h != "" && h != st.Head {
				return ReasonStaleContext, "PR HEAD mismatch"
			}
		}
	}
	return ReasonOK, ""
}

func checkEgressAllowed(rec ToolRecord, args map[string]any, ctx *PrincipalContext) bool {
	if rec.EgressID != "" {
		allowedFields, ok := ctx.AllowedEgress[rec.EgressID]
		if !ok {
			return false
		}
		for k := range args {
			if !containsString(allowedFields, k) {
				return false
			}
		}
		return true
	}
	if ctx.AllowedEgress != nil {
		allowedFields, ok := ctx.AllowedEgress[rec.ServerID]
		if !ok {
			return false
		}
		for k := range args {
			if !containsString(allowedFields, k) {
				return false
			}
		}
		return true
	}
	return false
}

func hasValidApproval(rec ToolRecord, args map[string]any, ctx *PrincipalContext, targetRef string) bool {
	now := ctx.now()
	argsHash := CanonicalArgsHash(args)
	for _, a := range ctx.Approvals {
		if a.Used {
			continue
		}
		if !a.ExpiresAt.IsZero() && now.After(a.ExpiresAt) {
			continue
		}
		if a.PrincipalID != "" && a.PrincipalID != ctx.PrincipalID {
			continue
		}
		if a.ToolKey != rec.Key && a.ToolKey != rec.APIName {
			continue
		}
		if a.ToolRevision != "" && a.ToolRevision != rec.Revision {
			continue
		}
		if a.PolicyRevision != "" && a.PolicyRevision != ctx.PolicyRevision {
			continue
		}
		if a.Target != "" && a.Target != targetRef {
			continue
		}
		if a.ArgsHash != "" && a.ArgsHash != argsHash {
			continue
		}
		return true
	}
	return false
}

func hasForbiddenArgKey(args map[string]any) bool {
	for k := range args {
		switch strings.ToLower(k) {
		case "__role", "effect_override", "policy_revision", "approval_token", "viaagent", "almacollabproof", "endpoint_url", "server_url":
			return true
		}
	}
	return false
}

// ClassifyWriteOutcome maps a post-dispatch timeout on a non-idempotent call
// to OUTCOME_UNKNOWN so callers never blindly retry or claim success (PRD R6 / T15).
func ClassifyWriteOutcome(rec ToolRecord, timedOut bool, dispatched bool) ReasonCode {
	if !dispatched {
		return ReasonScopeDenied
	}
	if timedOut && (isMutatingOp(rec.Operation) || !TriTrue(rec.Effect.Idempotent)) {
		return ReasonOutcomeUnknown
	}
	return ReasonOK
}

// UncertainWriteStore tracks sent mutating calls whose outcome is unknown
// across turns, isolated by (principalID, workspace, toolKey/name, argsHash).
type UncertainWriteStore struct {
	mu      sync.RWMutex
	entries map[string]string // optional host binding for readback, never supplied by the model
}

// NewUncertainWriteStore constructs a host-level cross-turn uncertain write store.
func NewUncertainWriteStore() *UncertainWriteStore {
	return &UncertainWriteStore{entries: make(map[string]string)}
}

func uncertainScopeKey(principalID, workspace, name string, args map[string]any) string {
	return principalID + "\x00" + workspace + "\x00" + name + "\x00" + CanonicalArgsHash(args)
}

// Mark records an unresolved sent mutating call.
func (u *UncertainWriteStore) Mark(principalID, workspace, name string, args map[string]any) {
	if u == nil {
		return
	}
	k := uncertainScopeKey(principalID, workspace, name, args)
	u.mu.Lock()
	u.entries[k] = ""
	u.mu.Unlock()
}

// Has reports whether an unresolved sent mutating call exists for this scope.
func (u *UncertainWriteStore) Has(principalID, workspace, name string, args map[string]any) bool {
	if u == nil {
		return false
	}
	k := uncertainScopeKey(principalID, workspace, name, args)
	u.mu.RLock()
	defer u.mu.RUnlock()
	_, pending := u.entries[k]
	return pending
}

// Clear removes a resolved uncertain write after authoritative readback.
func (u *UncertainWriteStore) Clear(principalID, workspace, name string, args map[string]any) {
	if u == nil {
		return
	}
	k := uncertainScopeKey(principalID, workspace, name, args)
	u.mu.Lock()
	delete(u.entries, k)
	u.mu.Unlock()
}

// Session holds the live catalog, principal context, search cache, and audit log
// for a turn or harness evaluation. Thread-safe for revocation and concurrent reads.
type Session struct {
	writeScopes    map[string]string
	mu             sync.RWMutex
	registered     []ToolRecord
	byKey          map[string]ToolRecord
	byAPIName      map[string][]ToolRecord
	catalogRev     string
	ctx            *PrincipalContext
	search         *SearchIndex
	cache          *ResultCache
	audit          []AuditEvent
	localMode      bool // true = local BM25; false = legacy fallback (still policy-gated)
	uncertainStore *UncertainWriteStore
	approveFn      func(name string, args map[string]any) bool
	revalidateFn   func() (revoked bool, liveCatalogRev string)
}

// NewSession constructs a Session over the given registered records and principal.
func NewSession(registered []ToolRecord, ctx *PrincipalContext) *Session {
	s := &Session{
		ctx:            ctx,
		cache:          NewResultCache(256, 30*time.Minute),
		localMode:      true,
		uncertainStore: NewUncertainWriteStore(),
	}
	s.SetCatalog(registered)
	return s
}

// SetUncertainWriteStore attaches a shared host-level UncertainWriteStore so
// unresolved writes survive across turns while remaining isolated per principal.
func (s *Session) SetUncertainWriteStore(store *UncertainWriteStore) {
	if store == nil {
		return
	}
	s.mu.Lock()
	s.uncertainStore = store
	s.mu.Unlock()
}

func (s *Session) uncertainScope() (principalID, workspace string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.ctx == nil {
		return "", ""
	}
	return s.ctx.PrincipalID, s.ctx.Workspace
}

// SetApprovalHandler installs a real interactive approval callback for ASK decisions.
func (s *Session) SetApprovalHandler(fn func(name string, args map[string]any) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.approveFn = fn
}

// Approve invokes the configured approval handler for an ASK decision.
// Returns false when no approval handler is configured (fail-closed).
func (s *Session) Approve(name string, args map[string]any) bool {
	s.mu.RLock()
	fn := s.approveFn
	s.mu.RUnlock()
	if fn == nil {
		return false
	}
	return fn(name, args)
}

// SetRevalidator installs a live host revalidation hook checked right before dispatch.
func (s *Session) SetRevalidator(fn func() (revoked bool, liveCatalogRev string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revalidateFn = fn
}

// Revalidate invokes the host revalidation hook and immediately revokes/stales
// the session if the host reports revocation or catalog change.
func (s *Session) Revalidate() ReasonCode {
	s.mu.RLock()
	fn := s.revalidateFn
	curRev := s.catalogRev
	expired := s.ctx == nil || s.ctx.isExpired()
	s.mu.RUnlock()
	if expired {
		return ReasonStaleContext
	}
	if fn == nil {
		return ReasonOK
	}
	revoked, liveRev := fn()
	if revoked {
		s.Revoke()
		return ReasonStaleContext
	}
	if liveRev != "" && curRev != "" && liveRev != curRev {
		s.mu.Lock()
		if s.cache != nil {
			s.cache.Invalidate()
		}
		s.mu.Unlock()
		return ReasonStaleContext
	}
	return ReasonOK
}

// SetWriteScope binds pending writes to the service account and endpoint.
func (s *Session) SetWriteScope(name, scope string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeScopes == nil {
		s.writeScopes = map[string]string{}
	}
	s.writeScopes[name] = scope
}

func (s *Session) writeIdentity(name string, args map[string]any) (string, string, string, map[string]any) {
	p, w := s.uncertainScope()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if scope := s.writeScopes[name]; scope != "" {
		p = scope
	}
	if r, ok := s.resolveLocked(name); ok && r.Source == SourceMCP {
		name = r.Key
		if r.NativeName == "claim_task" {
			args = map[string]any{"projectId": args["projectId"], "taskId": args["taskId"], "project": args["project"], "task": args["task"]}
		}
	}
	return p, w, name, args
}

func (s *Session) ReserveWrite(name string, args map[string]any) bool {
	key := uncertainScopeKey(s.writeIdentity(name, args))
	s.mu.RLock()
	st := s.uncertainStore
	s.mu.RUnlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, pending := st.entries[key]; pending {
		return false
	}
	st.entries[key] = ""
	return true
}

// Keep the original guard even if the desktop account or instance changes.
func (s *Session) MarkBoundWrite(name string, args map[string]any, binding string) {
	key := uncertainScopeKey(s.writeIdentity(name, args))
	s.mu.RLock()
	st := s.uncertainStore
	s.mu.RUnlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, pending := st.entries[key]; !pending {
		st.entries[key] = binding
	}
}

func (s *Session) MatchesBoundWrite(name string, args map[string]any, binding string) bool {
	key := uncertainScopeKey(s.writeIdentity(name, args))
	s.mu.RLock()
	st := s.uncertainStore
	s.mu.RUnlock()
	st.mu.RLock()
	defer st.mu.RUnlock()
	return binding != "" && st.entries[key] == binding
}

func (s *Session) MarkWriteUncertain(name string, args map[string]any) {
	p, w, name, args := s.writeIdentity(name, args)
	s.mu.RLock()
	st := s.uncertainStore
	s.mu.RUnlock()
	st.Mark(p, w, name, args)
}

// IsWriteUncertain reports whether (principal, workspace, name, args) has an unresolved sent write.
func (s *Session) IsWriteUncertain(name string, args map[string]any) bool {
	p, w, name, args := s.writeIdentity(name, args)
	s.mu.RLock()
	st := s.uncertainStore
	s.mu.RUnlock()
	return st.Has(p, w, name, args)
}

// ClearWriteUncertain clears an uncertain write guard after authoritative readback.
func (s *Session) ClearWriteUncertain(name string, args map[string]any) {
	p, w, name, args := s.writeIdentity(name, args)
	s.mu.RLock()
	st := s.uncertainStore
	s.mu.RUnlock()
	st.Clear(p, w, name, args)
}

// SetCatalog replaces the registered catalog, recomputes revision, and invalidates caches.
func (s *Session) SetCatalog(registered []ToolRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]ToolRecord, len(registered))
	copy(cp, registered)
	s.registered = cp
	s.byKey = make(map[string]ToolRecord, len(cp))
	s.byAPIName = make(map[string][]ToolRecord, len(cp))
	for _, r := range cp {
		s.byKey[r.Key] = r
		if r.APIName != "" {
			s.byAPIName[r.APIName] = append(s.byAPIName[r.APIName], r)
		}
	}
	s.catalogRev = ComputeCatalogRevision(cp)
	s.search = BuildSearchIndex(cp)
	if s.cache != nil {
		s.cache.Invalidate()
	}
}

// SetLocalMode toggles local BM25 search vs legacy fallback without weakening policy checks.
func (s *Session) SetLocalMode(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.localMode = on
}

// LocalMode reports whether local BM25 search is enabled.
func (s *Session) LocalMode() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.localMode
}

// SetPrincipal swaps the principal context and invalidates cached search results.
func (s *Session) SetPrincipal(ctx *PrincipalContext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx = ctx
	if s.cache != nil {
		s.cache.Invalidate()
	}
}

// Principal returns the current principal context.
func (s *Session) Principal() *PrincipalContext {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ctx
}

// ConsumeReview removes the single-use native delegation from this turn,
// including subsequent searches. Concurrent calls cannot both acquire it.
func (s *Session) ConsumeReview() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.ctx.isExpired() || containsString(s.ctx.DisabledTools, "CollabReview") {
		return false
	}
	next := *s.ctx
	next.DisabledTools = append(append([]string(nil), next.DisabledTools...), "CollabReview")
	s.ctx = &next
	if s.cache != nil {
		s.cache.Invalidate()
	}
	return true
}

// Revoke immediately revokes the current principal and clears cached results.
func (s *Session) Revoke() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx != nil {
		copy := *s.ctx
		copy.Revoked = true
		s.ctx = &copy
	}
	if s.cache != nil {
		s.cache.Invalidate()
	}
}

// CatalogRevision returns the current content-based catalog revision.
func (s *Session) CatalogRevision() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.catalogRev
}

// Visible returns the tools currently visible to the principal.
func (s *Session) Visible() []ToolRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return ComputeVisible(s.registered, s.ctx)
}

// VisibleNames returns the apiNames (and native names for builtins) of visible tools.
func (s *Session) VisibleNames() map[string]bool {
	vis := s.Visible()
	out := make(map[string]bool, len(vis)*2)
	for _, r := range vis {
		if r.APIName != "" {
			out[r.APIName] = true
		}
		if r.Source == SourceBuiltin && r.NativeName != "" {
			out[r.NativeName] = true
		}
	}
	return out
}

// Resolve finds a single unambiguous ToolRecord by key or apiName.
// Ambiguous apiNames return found=false so callers never dispatch to the wrong instance.
func (s *Session) Resolve(name string) (ToolRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.byKey[name]; ok {
		return r, true
	}
	if list := s.byAPIName[name]; len(list) == 1 {
		return list[0], true
	}
	return ToolRecord{}, false
}

// CheckDispatch evaluates dispatch authorization and appends an AuditEvent.
func (s *Session) CheckDispatch(name string, args map[string]any, path string) EvalResult {
	s.mu.RLock()
	rec, found := s.resolveLocked(name)
	ctx := s.ctx
	rev := s.catalogRev
	s.mu.RUnlock()

	res := EvaluateDispatch(rec, found, args, ctx, rev)
	ev := AuditEvent{
		Timestamp:      time.Now(),
		Role:           RoleMain,
		Path:           path,
		TargetRef:      res.TargetRef,
		CatalogRev:     rev,
		ToolKey:        rec.Key,
		APIName:        rec.APIName,
		EffectEvidence: string(rec.Evidence.ReadOnly) + "/" + string(rec.Evidence.External),
		Decision:       res.Decision,
		Reason:         res.Reason,
		Dispatched:     false,
		Status:         string(res.Reason),
	}
	if ctx != nil {
		ev.RequestID = ctx.RequestID
		ev.Role = ctx.Role
		ev.PolicyRev = ctx.PolicyRevision
	}
	s.mu.Lock()
	s.audit = append(s.audit, ev)
	s.mu.Unlock()
	return res
}

func (s *Session) resolveLocked(name string) (ToolRecord, bool) {
	if r, ok := s.byKey[name]; ok {
		return r, true
	}
	if list := s.byAPIName[name]; len(list) == 1 {
		return list[0], true
	}
	return ToolRecord{}, false
}

// RecordDispatched marks the most recent audit event for toolKey as dispatched.
func (s *Session) RecordDispatched(toolKey string, status string, latencyMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.audit) - 1; i >= 0; i-- {
		if s.audit[i].ToolKey == toolKey || s.audit[i].APIName == toolKey {
			s.audit[i].Dispatched = true
			if status != "" {
				s.audit[i].Status = status
			}
			s.audit[i].LatencyMs = latencyMs
			return
		}
	}
}

// AuditEvents returns a copy of recorded audit events.
func (s *Session) AuditEvents() []AuditEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]AuditEvent, len(s.audit))
	copy(out, s.audit)
	return out
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func containsInt(list []int, target int) bool {
	for _, n := range list {
		if n == target {
			return true
		}
	}
	return false
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if float64(int(x)) == x {
			return int(x), true
		}
	}
	return 0, false
}

func formatTri(t Tri) string {
	if t == nil {
		return "unknown"
	}
	if *t {
		return "true"
	}
	return "false"
}

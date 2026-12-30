package turns

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/yetone/alma/server-go/ai"
	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/ai/provider"
	"github.com/yetone/alma/server-go/internal/nodebridge"
)

// AdvisorToolPath is a private Node bridge callback, not a user HTTP route.
const AdvisorToolPath = "/__alma_go/advisors/tool"

type advisorToolSession struct {
	owner  *turn
	ctx    context.Context
	req    nodebridge.AdvisorReviewRequest
	defs   map[string]nodebridge.TurnTool
	grants []advisorProfile

	mu    sync.Mutex
	calls map[string]int
	used  map[[32]byte]struct{}
}

type advisorToolCall struct {
	Session   string          `json:"session"`
	ThreadID  string          `json:"threadId"`
	ProfileID string          `json:"profileId"`
	Name      string          `json:"name"`
	Args      json.RawMessage `json:"args"`
}

func (t *turn) advisorToolVisible(def nodebridge.TurnTool) bool {
	if def.Panel != nil || def.PanelAlternative != nil || def.Type == "provider" ||
		!json.Valid(def.InputSchema) || !t.admitsPreparedTool(def) {
		return false
	}
	if def.MCP != nil {
		policy := t.activePolicy()
		if policy == nil || t.mcpHost() == nil || def.MCP.Resource != "" || strings.HasPrefix(strings.ToLower(def.Name), "collab") {
			return false
		}
		rec, ok := policy.Resolve(def.Name)
		return ok && rec.ServerID == def.MCP.Server && rec.NativeName == def.MCP.Tool
	}
	if t.p.NativeTools == nil || nativeKindOf(def) == "" {
		return false
	}
	switch def.Name {
	case "Bash":
		return t.p.NativeTools.Bash != nil && t.p.NativeTools.Remote == nil && bashNativeSupported
	case "Read", "Grep", "Glob", "Edit", "Write":
		return true
	default:
		return false
	}
}

func (t *turn) runAdvisorReview(req nodebridge.AdvisorReviewRequest, reviewer advisorReviewer, defs map[string]nodebridge.TurnTool) string {
	steerCtx, stopSteer := t.advisorWait()
	defer stopSteer()
	budget := advisorReviewBudget
	var token string
	if len(defs) != 0 {
		var entropy [32]byte
		if _, err := rand.Read(entropy[:]); err == nil {
			token = hex.EncodeToString(entropy[:])
			budget = advisorToolBudget
		} else {
			req.Tools = nil
		}
	}
	ctx, cancel := context.WithTimeout(steerCtx, budget)
	defer cancel()
	if token != "" {
		id, grants := t.advisorGate(ctx, req.TurnAdvisorInput)
		if id != req.BotID || len(grants) == 0 {
			return ""
		}
		session := &advisorToolSession{owner: t, ctx: ctx, req: req, defs: defs, grants: grants,
			calls: make(map[string]int), used: make(map[[32]byte]struct{})}
		t.r.advisorSessions.Store(token, session)
		defer t.r.advisorSessions.Delete(token)
		req.ToolSession = token
	}
	advice, err := reviewer.AdvisorReview(ctx, req)
	if err != nil || ctx.Err() != nil || len(advice) > advisorAdviceBytes {
		return ""
	}
	return strings.TrimSpace(advice)
}

// ServeAdvisorTool is only reached after server.fromNode has authenticated
// the loopback bridge secret. The separate capability is turn- and
// time-bound so an authenticated but stale request cannot use another turn.
func (r *Runner) ServeAdvisorTool(w http.ResponseWriter, req *http.Request) {
	var call advisorToolCall
	req.Body = http.MaxBytesReader(w, req.Body, 65_536)
	if json.NewDecoder(req.Body).Decode(&call) != nil {
		http.Error(w, "invalid Advisor tool request", http.StatusBadRequest)
		return
	}
	raw, ok := r.advisorSessions.Load(call.Session)
	if !ok {
		http.Error(w, "Advisor tool session unavailable", http.StatusForbidden)
		return
	}
	out, err := raw.(*advisorToolSession).execute(req.Context(), call)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Output string `json:"output"`
	}{Output: out})
}

// At most eight profiles get four calls each. Only potentially mutating
// operations need a reservation shared across profiles.
func (s *advisorToolSession) reserve(profile, name string, input any) bool {
	shared := name != "Read" && name != "Glob" && name != "Grep"
	var key [32]byte
	if shared {
		args, err := json.Marshal(inputToArgsMap(input))
		if err != nil {
			return false
		}
		key = sha256.Sum256(append(append([]byte(name), 0), args...))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls[profile] >= 4 {
		return false
	}
	if shared {
		if _, replay := s.used[key]; replay {
			return false
		}
		s.used[key] = struct{}{}
	}
	s.calls[profile]++
	return true
}

func (s *advisorToolSession) execute(requestCtx context.Context, call advisorToolCall) (string, error) {
	denied := errors.New("Advisor tool not available")
	t := s.owner
	def, ok := s.defs[call.Name]
	if !ok || call.ThreadID != s.req.ThreadID || !advisorProfileGrant(s.grants, call.ProfileID, call.Name) ||
		!t.advisorToolVisible(def) || s.ctx.Err() != nil {
		return "", denied
	}
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	stop := context.AfterFunc(requestCtx, cancel)
	defer stop()
	current := func() bool {
		if ctx.Err() != nil || requestCtx.Err() != nil || t.isAborted() {
			return false
		}
		if pending := t.steerPending(); pending != nil && pending() {
			return false
		}
		id, profiles := t.advisorGate(ctx, s.req.TurnAdvisorInput)
		return id == s.req.BotID && advisorProfileGrant(profiles, call.ProfileID, call.Name)
	}
	if !current() {
		return "", denied
	}
	args, err := jsjson.Decode(call.Args)
	if _, ok := args.(*jsjson.Object); err != nil || !ok || nativeInputNeedsNode(args) {
		return "", errors.New("Advisor tool arguments must be an object")
	}
	// Keep private tool output, timers, and injected parts separate from
	// the primary. The original policy is intersected with the roster grant.
	p := *t.p
	p.NodeLess, p.PanelNativeOnly, p.OverflowDir = false, true, ""
	if p.NativeTools != nil {
		nt := *p.NativeTools
		nt.Overflow = false
		if def.Name == "Bash" {
			bash := *nt.Bash
			bash.CliDir, bash.ChatID, bash.Secrets, bash.Rtk = "", "", nil, nil
			bash.Env = map[string]string{"CI": "true", "DEBIAN_FRONTEND": "noninteractive"}
			for _, key := range []string{"PATH", "HOME", "USERPROFILE", "SystemRoot", "WINDIR", "TMP", "TEMP", "TMPDIR", "LANG", "LC_ALL"} {
				if v, ok := os.LookupEnv(key); ok {
					bash.Env[key] = v
				}
			}
			nt.Bash = &bash
		}
		p.NativeTools = &nt
	}
	if p.MCPDirect != nil {
		md := *p.MCPDirect
		md.Overflow = false
		p.MCPDirect = &md
	}
	noVision := false
	p.TurnVisionInput = &noVision
	private := &turn{r: t.r, p: &p, ctx: ctx, cancel: cancel, policy: t.activePolicy(), advisorOwner: t,
		advisorCurrent: current, modelOutputs: make(map[string]*provider.ToolResultOutput)}
	tool := private.tool(def)
	input, err := tool.InputSchema.Validate(args)
	if err != nil {
		return "", errors.New("Advisor tool arguments failed validation")
	}
	// Reserve the final arguments, not the model's JSON: defaults, ignored
	// properties and coercions can otherwise disguise the same operation.
	if m := def.MCP; m != nil {
		host := private.mcpHost()
		if host == nil {
			return "", denied
		}
		input = healMCPInput(host, m.Server, m.Tool, input)
	}
	if !s.reserve(call.ProfileID, call.Name, input) {
		return "", errors.New("Advisor tool call limit reached or repeated arguments")
	}
	if !current() {
		return "", denied
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", denied
	}
	out, err := tool.Execute(input, ai.ToolExecutionOptions{Ctx: ctx, ToolCallID: "advisor-" + hex.EncodeToString(id[:])})
	if err != nil || !current() {
		return "", denied
	}
	text, ok := out.(string)
	if !ok {
		b, err := jsjson.Marshal(out)
		if err != nil {
			return "", denied
		}
		text = string(b)
	}
	if len(text) > advisorAnswerBytes {
		return "Advisor tool output exceeded the review limit; narrow the request.", nil
	}
	return text, nil
}

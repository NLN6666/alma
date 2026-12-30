package turns

import (
	"encoding/json"

	"github.com/yetone/alma/server-go/ai/jsjson"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

func policyDenied(reason toolpolicy.ReasonCode) *jsjson.Object {
	return jsjson.Obj("__policy_denied", true, "decision", string(toolpolicy.DecisionDeny), "reason", string(reason), "error", string(reason))
}

// checkToolDispatch enforces Runner.ToolPolicy before any final dispatch path
// (tool.Execute, execMCP after arg healing, execInNode).
// When ToolPolicy is nil, legacy behavior is preserved.
func (t *turn) checkToolDispatch(name string, input any, path string) (*jsjson.Object, bool) {
	sess := t.activePolicy()
	if sess == nil {
		return nil, false
	}
	// Blocker 3: re-verify live host identity, revocation, and catalog revision right before dispatch.
	if reason := sess.Revalidate(); reason != toolpolicy.ReasonOK {
		return jsjson.Obj(
			"__policy_denied", true,
			"decision", string(toolpolicy.DecisionDeny),
			"reason", string(reason),
			"error", string(reason),
		), true
	}
	args := inputToArgsMap(input)
	// Blocker 4: refuse to replay an unresolved sent mutating call.
	if sess.IsWriteUncertain(name, args) {
		return jsjson.Obj(
			"__policy_denied", true,
			"decision", string(toolpolicy.DecisionDeny),
			"reason", string(toolpolicy.ReasonOutcomeUnknown),
			"error", string(toolpolicy.ReasonOutcomeUnknown),
		), true
	}
	ev := sess.CheckDispatch(name, args, path)
	if ev.Decision == toolpolicy.DecisionAllow {
		return nil, false
	}
	// Blocker 1: handle ASK via the configured real approval callback, then re-validate.
	if ev.Decision == toolpolicy.DecisionAsk {
		// These native executors own their own approval cards with the
		// command or script preview. They recheck policy after the card.
		if t.advisorOwner == nil && path == "tool.Execute" && (name == "Bash" || name == "run_script") && t.r.Approvals != nil {
			for _, d := range t.p.Tools {
				if d.Name == name && nativeKindOf(d) == name && t.p.NativeTools != nil &&
					(name == "Bash" && t.p.NativeTools.Bash != nil || name == "run_script" && t.p.NativeTools.RunScript != nil) {
					return nil, false
				}
			}
		}
		if sess.Approve(name, args) {
			if reason := sess.Revalidate(); reason != toolpolicy.ReasonOK {
				return jsjson.Obj(
					"__policy_denied", true,
					"decision", string(toolpolicy.DecisionDeny),
					"reason", string(reason),
					"error", string(reason),
				), true
			}
			again := sess.CheckDispatch(name, args, path+".approved")
			if again.Decision == toolpolicy.DecisionDeny || again.TargetRef != ev.TargetRef {
				return policyDenied(again.Reason), true
			}
			if sess.IsWriteUncertain(name, args) {
				return policyDenied(toolpolicy.ReasonOutcomeUnknown), true
			}
			return nil, false
		}
	}
	return jsjson.Obj(
		"__policy_denied", true,
		"decision", string(ev.Decision),
		"reason", string(ev.Reason),
		"error", string(ev.Reason),
	), true
}

func (t *turn) staleAfterApproval() bool {
	s := t.activePolicy()
	return s != nil && s.Revalidate() != toolpolicy.ReasonOK
}

func (t *turn) recordToolDispatched(name string, status string, latencyMs int64) {
	sess := t.activePolicy()
	if sess == nil {
		return
	}
	sess.RecordDispatched(name, status, latencyMs)
}

func inputToArgsMap(input any) map[string]any {
	if input == nil || jsjson.IsUndefined(input) {
		return map[string]any{}
	}
	if m, ok := input.(map[string]any); ok {
		return m
	}
	if o, ok := input.(*jsjson.Object); ok && o != nil {
		raw := jsjson.MarshalString(o)
		var out map[string]any
		_ = json.Unmarshal([]byte(raw), &out)
		return out
	}
	return map[string]any{}
}

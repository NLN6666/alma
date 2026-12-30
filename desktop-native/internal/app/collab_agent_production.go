package app

import (
	"context"
	"crypto/sha256"
	"os"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

// Captured on the UI thread. A settings change invalidates the grant, not
// just the displayed selection. Never inherit a failed pilot configuration.
type panelAgentConfig struct {
	native  bool
	advisor string
}

func (a *App) invalidatePanelAgent() {
	if g := a.collab.grant; g != nil && g.agent != a.panelAgentConfig() {
		g.clearTurn()
		a.collab.grant = nil
	}
}

func (a *App) panelAgentConfig() panelAgentConfig {
	if webBuild || a.settingAt(collabNativeEnabledPath) != true {
		return panelAgentConfig{}
	}
	for _, key := range []string{"ALMA_COLLAB_NATIVE", "ALMA_G3_ROOT", "ALMA_G1_GATE_EVIDENCE"} {
		if _, set := os.LookupEnv(key); set {
			return panelAgentConfig{}
		}
	}
	search, policy := os.Getenv("ALMA_MCP_SEARCH"), os.Getenv("ALMA_MCP_POLICY")
	if search != "" && search != "local" || policy != "" && policy != "on" {
		return panelAgentConfig{}
	}
	cfg := panelAgentConfig{native: true}
	if a.settingAt(collabAdvisorEnabledPath) == true && os.Getenv("ALMA_ADVISOR_DELEGATE") != "0" {
		key, _ := a.settingAt(collabAdvisorModelPath).(string)
		for _, model := range a.models {
			if model.Key() == key && collabAdvisorEligible(model) {
				cfg.advisor = key
				break
			}
		}
	}
	return cfg
}

func (g *panelGrant) productionPanel() bool {
	return g.agent.native && g.model != "" && g.panel != "" && collab.NormalizeBase(g.panel) == g.panel &&
		g.service != nil && g.service.Base() == g.panel && !g.client.Remote && loopbackLink(g.client.Base)
}

// The ticket is local to this foreground send. Retain a digest rather than
// the diff. Consume each transition before I/O; a failed check is terminal.
type panelReviewCheck struct {
	ticket, phase string
	digest        [32]byte
	until         time.Time
}

func (g *panelGrant) reviewSnapshot(ctx context.Context, t *panelTurn, current func() bool) (string, bool) {
	valid := func() bool {
		return g.live(t) && current() && t.generation == panelJobs.version(g.panel, g.binding.Project)
	}
	if t.initial != "CollabReview" || !valid() {
		return "", false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(t.parent, cancel)
	defer stop()
	id, _, err := g.resolveCurrentBinding(ctx, g.edge.Task, true)
	if err != nil || id.Archived || id.Version != t.summary["version"] || !valid() {
		return "", false
	}
	evidence, err := g.productionEvidence(ctx, id)
	if err != nil || evidence == "" || len(evidence) > advisorEvidenceLimit || !valid() {
		return "", false
	}
	now, _, err := g.resolveCurrentBinding(ctx, g.edge.Task, true)
	return evidence, err == nil && now == id && ctx.Err() == nil && valid()
}

func (g *panelGrant) beginProductionReview(ctx context.Context, t *panelTurn, current func() bool) (int, any) {
	evidence, ok := g.reviewSnapshot(ctx, t, current)
	if !ok {
		return 403, nil
	}
	check := &panelReviewCheck{
		ticket: collab.NewUUID(), phase: "before",
		digest: sha256.Sum256([]byte(evidence)), until: time.Now().Add(3 * time.Minute),
	}
	t.review.Store(check)
	return 200, map[string]string{"ticket": check.ticket, "advisorModel": g.agent.advisor, "evidence": evidence}
}

func (g *panelGrant) checkProductionReview(ctx context.Context, t *panelTurn, r nativeRequest, current func() bool) (int, any) {
	check := t.review.Load()
	if check == nil || !r.fields("ticket", "phase") || r.str("ticket") != check.ticket || r.str("phase") != check.phase ||
		!t.review.CompareAndSwap(check, nil) || !time.Now().Before(check.until) {
		return 403, nil
	}
	ctx, cancel := context.WithDeadline(ctx, check.until)
	defer cancel()
	evidence, ok := g.reviewSnapshot(ctx, t, current)
	if !ok || sha256.Sum256([]byte(evidence)) != check.digest {
		return 409, nil
	}
	if check.phase == "before" {
		next := *check
		next.phase = "after"
		t.review.Store(&next)
	}
	return 200, map[string]bool{"valid": true}
}

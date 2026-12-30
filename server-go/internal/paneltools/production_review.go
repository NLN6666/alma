package paneltools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	ReviewEvidenceLimit = 65536
	ReviewReportLimit   = 8192
)

func ValidReviewEvidence(evidence string) bool {
	return len(evidence) <= ReviewEvidenceLimit && utf8.ValidString(evidence) &&
		strings.HasPrefix(strings.TrimSpace(evidence), "{") && json.Valid([]byte(evidence))
}

func ValidReviewReport(report string) bool {
	return len(report) <= ReviewReportLimit && utf8.ValidString(report) && strings.TrimSpace(report) != ""
}

func (b Binding) productionReviewEnabled() bool {
	return b.production.AdvisorModel != "" && b.production.Review != nil && os.Getenv("ALMA_ADVISOR_DELEGATE") != "0"
}

func (b Binding) invokeProductionReview(ctx context.Context, h Host, args any) any {
	valid := func() bool {
		return ctx.Err() == nil && h.Connected() && b.enabled(ctx) && b.productionReviewEnabled() &&
			b.ReviewCurrent != nil && b.ReviewCurrent()
	}
	if b.Scope != "node" || b.Initial != "CollabReview" || !b.Valid("CollabReview", args) || !valid() {
		return "SCOPE_DENIED"
	}
	code, out := h.Request(ctx, "collab", b.body("CollabReview", map[string]string{}))
	var grant struct{ Ticket, AdvisorModel, Evidence string }
	if code != 200 || !valid() || !decodeHost(out, &grant) || grant.Ticket == "" ||
		grant.AdvisorModel != b.production.AdvisorModel || !ValidReviewEvidence(grant.Evidence) {
		return "SCOPE_DENIED"
	}
	check := func(phase string) bool {
		code, out := h.Request(ctx, "collab", b.body("review-check", map[string]string{"ticket": grant.Ticket, "phase": phase}))
		var answer struct{ Valid bool }
		return code == 200 && valid() && decodeHost(out, &answer) && answer.Valid
	}
	if !check("before") {
		return "STALE_CONTEXT"
	}
	report, err := b.production.Review(ctx, grant.AdvisorModel, grant.Evidence)
	if err != nil || !ValidReviewReport(report) {
		return "OPERATION_FAILED"
	}
	if !valid() || !check("after") {
		return "STALE_CONTEXT"
	}
	return map[string]string{"source": "Advisor", "report": report}
}

func decodeHost(value, out any) bool {
	raw, err := json.Marshal(value)
	return err == nil && json.Unmarshal(raw, out) == nil
}

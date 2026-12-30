package app

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Only an explicit current user turn can expose the internal delegation.
// The pilot is confined to the loopback panel, never a configured cloud model.
const localReviewModel = "alma-g3-2c4a93798"

var reviewIntent = regexp.MustCompile(`(?i)^(?:please )?(?:ask|have|let) (?:the )?(?:read-only )?advisor (?:to )?(?:review|check) (?:the |this )?(?:assigned |current )?PR(?:[ .!].*)?$|^(?:请)?让\s*Advisor\s*(?:再)?(?:审核|审查|检查)(?:当前|本次|关联的?)?\s*PR[。！]?$`)

func (a *App) localReviewSource() {
	a.reviewOnce.Do(func() {
		if a.reviews == nil && os.Getenv("ALMA_G3_ROOT") != "" {
			a.installReviews(os.Getenv("ALMA_G3_ROOT"), func(id, op, result string, sent bool) {
				log.Printf("advisor review=%s op=%s result=%s dispatched=%t", evidenceDigest([]byte(id))[:10], op, result, sent)
			})
		}
	})
}
func (g *panelGrant) localPilot() bool {
	u, err := url.Parse(g.panel)
	return err == nil && u.Scheme == "https" && u.Hostname() == "127.0.0.1" && u.Port() != "" && u.User == nil &&
		(g.model == "test:m" || g.model == "test:"+localReviewModel)
}

func (a *App) reviewAvailable(g *panelGrant) bool {
	if g.agent.native {
		return g.edge.Task != "" && g.agent.advisor != "" && g.productionPanel()
	}
	if !g.localPilot() || g.edge.Task == "" || g.model != "test:"+localReviewModel || os.Getenv("ALMA_G3_ROOT") == "" {
		return false
	}
	a.localReviewSource()
	return a.reviews != nil && a.reviews.root == os.Getenv("ALMA_G3_ROOT") && advisorGate(a.reviews.root)
}

type reviewAssignment struct {
	Target                                        reviewTarget
	Snapshot                                      map[string]string
	Certificate                                   []byte
	Credential                                    string
	Expires                                       time.Time
	UserReads, Delegable, TaskReads, ServiceReads []string
	Denied                                        []string
}

// The native session obtains a separate lease. Only its subject, task and
// revision come from the parent. No user-supplied target or credential.
func (a *App) authorizeReview(ctx context.Context, g *panelGrant, t *panelTurn, current func() bool) (int, any) {
	deny := map[string]string{"error": "SCOPE_DENIED"}
	if t.parent == nil || t.initial != "CollabReview" || !slices.Contains(t.tools, t.initial) {
		return 403, deny
	}
	// The request socket only lives through issuance. The foreground turn
	// owns the continuation and is cancelled on stop, switch or replacement.
	foreground := func() bool {
		if !g.live(t) || !a.reviewAvailable(g) {
			return false
		}
		ok := false
		return a.brIabPeek(func() {
			thread := a.threadByID(g.thread)
			ok = thread != nil && !thread.IsIncognito && thread.WorkspaceID != nil && *thread.WorkspaceID == g.edge.Workspace &&
				autoPanelTools(thread.Tools) && a.cmpTools(g.thread).auto && a.panelGrantFor(g.thread) == g && g.live(t) &&
				t.generation == panelJobs.version(g.panel, g.binding.Project)
		}) && ok
	}
	if !foreground() || !current() {
		return 403, deny
	}
	id, _, _, err := g.resolve(ctx)
	if err != nil || id.Archived || !current() || !foreground() || id.Version != t.summary["version"] {
		return 403, deny
	}
	var assignment reviewAssignment
	request := map[string]string{"task": id.Task, "revision": id.Version, "workspace": g.edge.Workspace, "destination": localReviewModel, "policy": advisorPolicy}
	err = g.service.PostProjectJSON(ctx, id.Project, "review-lease", request, func(body io.Reader) error {
		return json.NewDecoder(io.LimitReader(body, 32768)).Decode(&assignment)
	})
	target := assignment.Target
	if err != nil || !current() || target.Principal != id.User || target.Workspace != g.edge.Workspace || target.Project != id.Project || target.Task != id.Task || target.Revision != id.Version || target.Destination != localReviewModel || target.Service != "synthetic-review" || assignment.Expires.After(t.expires) {
		return 403, deny
	}
	lease := reviewGrant{Target: target, Expires: assignment.Expires, User: assignment.UserReads, Parent: assignment.Delegable, Task: assignment.TaskReads, Service: assignment.ServiceReads, Denied: assignment.Denied, Snapshot: assignment.Snapshot, Certificate: assignment.Certificate, Credential: assignment.Credential, Endpoint: strings.TrimSuffix(g.panel, "/")}
	// Re-resolve the signed-in binding separately from the child status.
	// A status response cannot attest to local changes during the wait.
	lease.revalidate = func(check context.Context) bool {
		if check.Err() != nil || !foreground() || !lease.valid() || !lease.confirm(check) || !foreground() {
			return false
		}
		now, _, err := g.resolveCurrentBinding(check, g.edge.Task, true)
		return err == nil && now == id && check.Err() == nil && foreground() && lease.valid()
	}
	if !lease.liveEndpoint() || !slices.ContainsFunc(readKinds, lease.permits) || !lease.revalidate(ctx) || !current() {
		return 403, deny
	}
	// The authority enforces its own lease deadline on each request.
	_, ticket := a.reviews.delegate(t.parent, a.ctxOrBg(), lease)
	if ticket == "" {
		return 403, deny
	}
	return 200, map[string]string{"ticket": ticket}
}

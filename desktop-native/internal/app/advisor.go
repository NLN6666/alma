package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Only the desktop may install an authority. No public route or inherited
// thread grant can mint tickets. A lease is bound to a single review.
type reviewTarget struct {
	Principal, Workspace, Project, Repo, Task, PR, Head, Revision, Path, Service, Policy, Destination string
}
type reviewGrant struct {
	revalidate                          func(context.Context) bool
	Target                              reviewTarget
	Expires                             time.Time
	User, Parent, Task, Service, Denied []string
	Snapshot                            map[string]string // pre-approved excerpts only
	Endpoint, Credential                string            // child-specific, never serialized
	Certificate                         []byte
}
type reviewAuthority struct {
	root        string
	grants      sync.Map
	credentials sync.Map
	audit       func(id, action, result string, dispatched bool)
	tickets     sync.Map
}

// Host-local installation only. There is intentionally no API for a turn,
// shell or plugin to supply a grant, a credential or a policy revision.
func (app *App) installReviews(root string, audit func(string, string, string, bool)) bool {
	if app.reviews != nil || audit == nil || !advisorGate(root) {
		return false
	}
	app.reviews = &reviewAuthority{root: root, audit: audit}
	return true
}

type reviewLease struct {
	grant  reviewGrant
	parent context.Context
	child  context.Context
}

// The parent is the trusted task lifetime, not the foreground conversation.
// Context cancellation cannot be undone by switching back to a project.
func (a *reviewAuthority) delegate(parent, child context.Context, g reviewGrant) (string, string) {
	if !g.valid() || parent.Err() != nil || child.Err() != nil {
		return "", ""
	}
	g.Snapshot = maps.Clone(g.Snapshot)
	g.User = slices.Clone(g.User)
	g.Task = slices.Clone(g.Task)
	g.Parent = slices.Clone(g.Parent)
	g.Service = slices.Clone(g.Service)
	g.Denied = slices.Clone(g.Denied)
	g.Certificate = bytes.Clone(g.Certificate)
	id := rand.Text()
	key := evidenceDigest([]byte(g.Credential))
	if g.Credential != "" {
		if _, used := a.credentials.LoadOrStore(key, id); used {
			return "", ""
		}
	}
	release := func() {
		a.grants.Delete(id)
		if g.Credential != "" {
			a.credentials.CompareAndDelete(key, id)
		}
	}
	a.grants.Store(id, reviewLease{g, parent, child})
	ticket := a.issue(id)
	if ticket == "" {
		release()
		return "", ""
	}
	time.AfterFunc(time.Until(g.Expires), release)
	return id, ticket
}

func (a *reviewAuthority) current(id string) (reviewGrant, bool) {
	v, ok := a.grants.Load(id)
	if !ok {
		return reviewGrant{}, false
	}
	l := v.(reviewLease)
	return l.grant, l.parent.Err() == nil && l.child.Err() == nil
}

type review struct {
	id            string
	grant         reviewGrant
	evidence      map[string]string
	started, live bool
	observed      string
}

var readKinds = []string{"code", "diff", "ci"}
var safeRef = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]{0,127}$`)

func (g reviewGrant) permits(kind string) bool {
	return slices.Contains(readKinds, kind) && slices.Contains(g.User, kind) && slices.Contains(g.Parent, kind) && slices.Contains(g.Task, kind) && slices.Contains(g.Service, kind) && !slices.Contains(g.Denied, kind)
}
func (g reviewGrant) valid() bool {
	t := g.Target
	for _, v := range []string{t.Principal, t.Workspace, t.Project, t.Repo, t.Task, t.PR, t.Head, t.Revision, t.Service} {
		if !safeRef.MatchString(v) {
			return false
		}
	}
	if !fs.ValidPath(t.Path) || t.Path == "." || strings.ContainsAny(t.Path, "\\:%") || len(t.Path) > 256 {
		return false
	}
	for p := range strings.SplitSeq(t.Path, "/") {
		if !safeRef.MatchString(p) {
			return false
		}
	}
	return t.Policy == advisorPolicy && (t.Destination == "offline-script" || t.Destination == localReviewModel && g.revalidate != nil) && time.Now().Before(g.Expires)
}
func (a *reviewAuthority) issue(id string) string {
	if !advisorGate(a.root) {
		return ""
	}
	g, ok := a.current(id)
	if !ok || !g.valid() {
		return ""
	}
	r := &review{observed: time.Now().UTC().Format(time.RFC3339Nano), id: id, grant: g, evidence: map[string]string{}}
	for _, k := range readKinds {
		if v := g.Snapshot[k]; g.permits(k) && len(v) > 0 && len(v) <= 4096 && (g.Credential == "" || !strings.Contains(v, g.Credential)) {
			r.evidence[k] = v
		}
	}
	r.live = os.Getenv("ALMA_ADVISOR_LIVE") == "1" && g.liveEndpoint()
	return a.rotate(r)
}
func (a *reviewAuthority) rotate(r *review) string {
	ticket := rand.Text()
	a.tickets.Store(ticket, r)
	time.AfterFunc(time.Until(r.grant.Expires), func() { a.tickets.Delete(ticket) })
	return ticket
}
func (a *reviewAuthority) check(ctx context.Context, r *review, kind string) bool {
	if !advisorGate(a.root) {
		return false
	}
	g, ok := a.current(r.id)
	if ctx.Err() != nil || !ok || !g.valid() || g.Target != r.grant.Target || !time.Now().Before(r.grant.Expires) {
		return false
	}
	for k := range r.evidence {
		if !g.permits(k) || g.Snapshot[k] != r.grant.Snapshot[k] {
			return false
		}
	}
	for _, k := range readKinds {
		if g.permits(k) != r.grant.permits(k) {
			return false
		}
	}
	if r.live && (g.Endpoint != r.grant.Endpoint || g.Credential != r.grant.Credential || !bytes.Equal(g.Certificate, r.grant.Certificate)) {
		return false
	}
	if kind != "" && (!r.live || !g.permits(kind)) {
		return false
	}
	if g.revalidate != nil {
		if !g.revalidate(ctx) || !advisorGate(a.root) {
			return false
		}
		// Reload after the asynchronous check, including cancellation.
		now, ok := a.current(r.id)
		if !ok || now.Target != g.Target || !now.valid() || now.Expires != g.Expires || now.Credential != g.Credential || now.Endpoint != g.Endpoint ||
			!bytes.Equal(now.Certificate, g.Certificate) || !maps.Equal(now.Snapshot, g.Snapshot) ||
			!slices.Equal(now.User, g.User) || !slices.Equal(now.Parent, g.Parent) || !slices.Equal(now.Task, g.Task) || !slices.Equal(now.Service, g.Service) || !slices.Equal(now.Denied, g.Denied) {
			return false
		}
	}
	return ctx.Err() == nil && (!r.live || os.Getenv("ALMA_ADVISOR_LIVE") == "1")
}
func (g reviewGrant) liveEndpoint() bool {
	u, err := url.Parse(g.Endpoint)
	return err == nil && u.Scheme == "https" && u.Hostname() == "127.0.0.1" && u.Port() != "" && g.Endpoint == "https://"+u.Host && g.Credential != "" && len(g.Certificate) > 0
}

// A private TLS trust root, no proxy, redirects, cookies, inherited credentials
// or caller-defined arguments. Only the scoped evidence service sees the key.
func (g reviewGrant) confirm(ctx context.Context) bool {
	_, ok := g.read(ctx, "status")
	return ok
}
func (g reviewGrant) read(ctx context.Context, kind string) (string, bool) {
	roots := x509.NewCertPool()
	cert, err := x509.ParseCertificate(g.Certificate)
	if err != nil {
		return "", false
	}
	roots.AddCert(cert)
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true}
	client := http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t := g.Target
	req, err := http.NewRequestWithContext(ctx, "GET", g.Endpoint+"/evidence/"+kind, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Authorization", "Bearer "+g.Credential)
	res, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8193))
	var out struct {
		Target        reviewTarget
		Kind, Excerpt string
	}
	if err != nil || len(raw) > 8192 || json.Unmarshal(raw, &out) != nil || out.Target != t || out.Kind != kind || len(out.Excerpt) == 0 || len(out.Excerpt) > 4096 || strings.Contains(out.Excerpt, g.Credential) {
		return "", false
	}
	if kind == "status" && out.Excerpt != "current" {
		return "", false
	}
	return out.Excerpt, true
}

func (a *reviewAuthority) handle(ctx context.Context, raw []byte) (int, any) {
	denied := map[string]string{"error": "SCOPE_DENIED"}
	var m map[string]string
	if len(raw) > 512 || json.Unmarshal(raw, &m) != nil || len(m) != 3 {
		return 403, denied
	}
	value, ok := a.tickets.LoadAndDelete(m["ticket"])
	if !ok {
		return 403, denied
	}
	r := value.(*review)
	if m["destination"] != r.grant.Target.Destination {
		return 403, denied
	}
	op := m["action"]
	dispatched := false
	result := "DENY"
	defer func() {
		if !slices.Contains(readKinds, op) && op != "begin" && op != "finish" && op != "concern" {
			op = "invalid"
		}
		a.audit(r.id, op, result, dispatched)
	}()
	if r.live && os.Getenv("ALMA_ADVISOR_LIVE") != "1" {
		return 403, denied
	}
	lifetime, exists := a.grants.Load(r.id)
	if !exists {
		return 409, map[string]string{"error": "STALE_CONTEXT"}
	}
	l := lifetime.(reviewLease)
	ctx, cancel := context.WithDeadline(ctx, r.grant.Expires)
	defer cancel()
	defer context.AfterFunc(l.parent, cancel)()
	defer context.AfterFunc(l.child, cancel)()
	kind := ""
	if r.started && op != "finish" && op != "concern" {
		if _, seen := r.evidence[op]; seen || !r.live || !r.grant.permits(op) {
			return 403, denied
		}
		kind = op
	}
	if ctx.Err() != nil || !a.check(ctx, r, kind) {
		return 409, map[string]string{"error": "STALE_CONTEXT"}
	}
	if !r.started {
		if op != "begin" {
			return 403, denied
		}
		r.started = true
	} else if op == "finish" || op == "concern" {
		missing := []string{}
		refs := []string{}
		for _, k := range readKinds {
			if _, ok := r.evidence[k]; ok {
				refs = append(refs, k)
			} else {
				missing = append(missing, k)
			}
		}
		verdict, suggestion := "inconclusive", "request_missing_evidence"
		if len(missing) == 0 {
			verdict, suggestion = "no_issue_reported", "manual_review"
			if op == "concern" {
				verdict = "concern"
			}
		}
		result = "complete"
		report := map[string]any{"conclusion": verdict, "locations": r.locations(refs), "missing": missing, "suggestion": suggestion}
		if r.grant.Target.Service == "synthetic-review" {
			// These identifiers locate the reviewed revision, not a file on
			// the parent's machine. Never relay model prose or raw CI logs.
			report["locationType"] = "opaque PR evidence references, not local file paths"
			if verdict == "concern" && strings.HasPrefix(r.evidence["ci"], "FAIL ") {
				report["finding"] = "CI reported a failed check on the reviewed change."
				report["suggestion"] = "Manually review the failing check against the cited diff. No further details are available in this report."
			}
		}
		return 200, report
	} else {
		dispatched = true
		v, ok := r.grant.read(ctx, op)
		if ctx.Err() != nil || !a.check(ctx, r, op) {
			return 409, map[string]string{"error": "STALE_CONTEXT"}
		}
		if !ok {
			return 403, denied
		}
		r.evidence[op] = v
	}
	active := []string{}
	for _, k := range readKinds {
		if _, seen := r.evidence[k]; !seen && r.live && os.Getenv("ALMA_ADVISOR_LIVE") == "1" && r.grant.permits(k) {
			active = append(active, k)
		}
	}
	result = "allow"
	t := r.grant.Target
	input := map[string]any{"project": t.Project, "task": t.Task, "pr": t.PR, "head": t.Head, "revision": t.Revision, "evidence": maps.Clone(r.evidence), "active": active, "observed": r.observed}
	if r.grant.permits("code") {
		input["path"] = t.Path
	}
	return 200, map[string]any{"ticket": a.rotate(r), "input": input}
}
func (r *review) locations(refs []string) []string {
	t := r.grant.Target
	out := []string{}
	for _, k := range refs {
		loc := t.Project + "/" + t.Repo + "/pr/" + t.PR + "@" + t.Head + "#" + k
		if k == "code" {
			loc += "/" + t.Path
		}
		out = append(out, loc+" v"+t.Revision+" "+r.observed)
	}
	return out
}

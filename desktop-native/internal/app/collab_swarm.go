package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"reflect"
	"time"

	"github.com/egoist/mygo"
)

type swarmCard struct {
	User, Name, Person, Device, Avatar, Status string
	Until                                      time.Time
}
type swarmSnapshot struct {
	LocalOnly                           bool
	User, Project, Task, Version, Lease string
	Now                                 time.Time
	Interval, Revision                  int
	Cards                               []swarmCard
	Items                               []swarmItem
}

func (v swarmSnapshot) find(id string) swarmItem {
	for _, x := range v.Items {
		if x.ID == id {
			return x
		}
	}
	return swarmItem{}
}
func (v swarmSnapshot) bound() bool { return v.Lease != "" && v.Lease != swarmZero }

type swarmRequest struct {
	Op        string `json:"op"`
	User      string `json:"user"`
	Task      string `json:"task"`
	Version   string `json:"version"`
	Lease     string `json:"lease,omitempty"`
	ID        string `json:"id,omitempty"`
	Target    string `json:"target,omitempty"`
	Parent    string `json:"parent,omitempty"`
	Text      string `json:"text,omitempty"`
	Purpose   string `json:"purpose,omitempty"`
	Revision  int    `json:"revision,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Away      bool   `json:"away"`
	AllowAway bool   `json:"allowAway,omitempty"`
	Delegate  bool   `json:"delegate,omitempty"`
}
type swarmCall func(context.Context, swarmRequest) (swarmSnapshot, error)

// Use only the panel's host-only session, never the Gitea or default profile.
// Acquire a separate CSRF pair without exposing the device binding to page JS.
func swarmPanel(panel string, i linkIdentity) swarmCall {
	return func(ctx context.Context, q swarmRequest) (swarmSnapshot, error) {
		if os.Getenv("ALMA_DISABLE_SWARM") == "1" {
			return swarmSnapshot{}, errSwarm
		}
		q.User, q.Task, q.Version = i.User, i.Task, i.Version
		v, err := panelPost(ctx, panel, i, "swarm", q, func(body io.Reader, dst *swarmSnapshot) error {
			return json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(dst)
		})
		if err != nil {
			return swarmSnapshot{}, err
		}
		if v.User != i.User || v.Project != i.Project || v.Task != i.Task || v.Version != i.Version || v.Interval < 1 || v.Interval > 300 {
			return swarmSnapshot{}, errSwarmUnknown
		}
		return v, nil
	}
}

func panelPost[T any](ctx context.Context, panel string, i linkIdentity, route string, q any, decode func(io.Reader, *T) error) (T, error) {
	var v T
	if panel == "" || collabBase(panel) != panel || !validLinkID.MatchString(i.Project) || !validLinkID.MatchString(i.Task) {
		return v, errSwarm
	}
	const name = "__Host-CollabPanel.Session"
	cookies, err := mygo.NewSession("alma-collab:" + panel).Cookies.List(mygo.CookieFilter{URL: panel, Name: name, Path: "/"})
	u := collabURL(panel)
	if err != nil || len(cookies) != 1 || cookies[0].Domain != u.Hostname() || !cookies[0].Secure || !cookies[0].HTTPOnly {
		return v, errSwarm
	}
	jar, _ := cookiejar.New(nil)
	jar.SetCookies(u, []*http.Cookie{{Name: name, Value: cookies[0].Value, Secure: true, Path: "/"}})
	client := http.Client{Jar: jar, Timeout: 6 * time.Second, CheckRedirect: swarmNoRedirect}
	get, err := http.NewRequestWithContext(ctx, "GET", panel+"auth/csrf", nil)
	if err != nil {
		return v, errSwarm
	}
	res, err := client.Do(get)
	if err != nil {
		return v, errSwarmUnknown
	}
	var csrf struct{ Token string }
	err = json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&csrf)
	res.Body.Close()
	if res.StatusCode != 200 || err != nil || csrf.Token == "" {
		return v, errSwarm
	}
	data, err := json.Marshal(q)
	if err != nil {
		return v, errSwarm
	}
	post, err := http.NewRequestWithContext(ctx, "POST", panel+"api/projects/"+i.Project+"/"+route, bytes.NewReader(data))
	if err != nil {
		return v, errSwarm
	}
	post.Header.Set("Content-Type", "application/json")
	post.Header.Set("Origin", "https://"+u.Host)
	post.Header.Set("X-CSRF-Token", csrf.Token)
	res, err = client.Do(post)
	if err != nil {
		return v, errSwarmUnknown
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 && res.StatusCode < 500 {
		return v, errSwarm
	}
	if res.StatusCode != 200 || decode(res.Body, &v) != nil {
		var empty T
		return empty, errSwarmUnknown
	}
	return v, nil
}

type swarmApproval struct {
	item          swarmItem
	digest, lease string
	automatic     bool
}

func (a swarmApproval) run(ctx context.Context, panel string, i linkIdentity, call swarmCall, away func() bool) (swarmSnapshot, error) {
	x := a.item
	check := func(now time.Time) (swarmPolicy, error) {
		p, d, err := swarmSettings(panel, i)
		mode := p.decision(i, x, away(), now)
		if err != nil || d != a.digest || mode == "deny" || a.automatic && mode != "auto" || ctx.Err() != nil || a.lease == "" || a.lease == swarmZero {
			return p, errSwarm
		}
		return p, nil
	}
	var v swarmSnapshot
	if _, err := check(time.Now()); err != nil {
		return v, err
	}
	q := swarmRequest{Op: "claim", ID: x.ID, Revision: x.Revision, Lease: a.lease, Away: away()}
	v, err := call(ctx, q)
	if err != nil {
		return v, err
	}
	running := x
	running.Status = "running"
	running.Revision++
	matches := func() bool { return v.Lease == a.lease && reflect.DeepEqual(v.find(x.ID), running) }
	if !matches() {
		return v, errSwarm
	}
	p, err := check(v.Now)
	if err != nil || !p.permitted(v.LocalOnly) {
		return v, errSwarm
	}
	day := time.Now().UTC().Format(time.DateOnly)
	if swarmBudget(p, x, day, -1) != nil {
		return v, errSwarm
	}
	// Recheck both authorities after the durable reservation and again before publishing.
	q.Op = "sync"
	q.Away = away()
	v, err = call(ctx, q)
	if err != nil {
		return v, err
	}
	if _, err = check(v.Now); err != nil || !matches() || !p.permitted(v.LocalOnly) {
		return v, errSwarm
	}
	text, used, err := swarmInfer(ctx, p, x)
	if err != nil {
		return v, err
	}
	if used > 0 && used <= x.Limit {
		if swarmBudget(p, x, day, used) != nil {
			return v, errSwarm
		}
	}
	if _, err = check(time.Now()); err != nil {
		return v, err
	}
	q.Op = "publish"
	q.Revision++
	q.Text = text
	q.Away = away()
	return call(ctx, q)
}

type swarmRoom struct {
	view                              swarmSnapshot
	policy                            swarmPolicy
	digest, bindingDigest             string
	selected                          map[string]bool
	excerpt, purpose, notice, unknown string
	delegate, busy, offline           bool
	approval                          *swarmApproval
	timer                             *time.Timer
	cancel                            context.CancelFunc
	pulse                             *swarmPulse
	serial                            uint64
	pending                           string
}

// The binding owns the clock, not an individual model request. Server time
// determines the available renewal window; a late reply cannot revive a lease.
type swarmPulse struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (p *swarmPulse) run(v swarmSnapshot, interval time.Duration, call swarmCall, away func() bool, report func(swarmSnapshot, error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		var remaining time.Duration
		for _, card := range v.Cards {
			if card.User == v.User {
				remaining = card.Until.Sub(v.Now)
				break
			}
		}
		renew, done := context.WithTimeout(p.ctx, remaining)
		select {
		case <-renew.Done():
			done()
			if p.ctx.Err() == nil {
				p.cancel()
				report(swarmSnapshot{}, errSwarmUnknown)
			}
			return
		case <-ticker.C:
		}
		next, err := call(renew, swarmRequest{Op: "beat", Lease: v.Lease, Away: away()})
		late := renew.Err() != nil
		done()
		if p.ctx.Err() != nil {
			return
		}
		if err != nil || late || next.Lease != v.Lease {
			p.cancel()
			report(swarmSnapshot{}, errSwarmUnknown)
			return
		}
		v = next
		report(v, nil)
	}
}

func (r *swarmRoom) stop() {
	if r.pulse != nil {
		r.pulse.cancel()
		r.pulse = nil
	}
	r.serial++
	if r.timer != nil {
		r.timer.Stop()
	}
	if r.cancel != nil {
		r.cancel()
	}
	r.approval = nil
}

func (r *swarmRoom) disconnect(err error) {
	r.stop()
	r.busy = false
	r.offline = true
	r.unknown = r.pending
	r.notice = err.Error()
	r.view = swarmSnapshot{}
}

func (a *App) swarmObserve(f *linkFlow, v swarmSnapshot, call swarmCall, away func() bool) {
	r := f.swarm
	r.offline = false
	r.unknown = ""
	r.view = v
	if r.approval != nil && (!reflect.DeepEqual(v.find(r.approval.item.ID), r.approval.item) || v.Lease != r.approval.lease) {
		r.approval = nil
	}
	panel, i := a.collab.panel, f.target
	p, d, e := swarmSettings(panel, i)
	p.Key = ""
	r.policy, r.digest = p, d
	interval := time.Duration(v.Interval) * time.Second
	if !v.bound() {
		if r.pulse != nil {
			r.pulse.cancel()
			r.pulse = nil
		}
		r.timer = time.AfterFunc(interval, func() {
			a.update(func() {
				if f.swarm == r && a.linkActive(f) && !r.busy && !r.offline && !r.view.bound() {
					a.swarmSend(f, []swarmRequest{{Op: "sync"}}, nil)
				}
			})
		})
		return
	}
	if r.pulse == nil {
		ctx, cancel := context.WithCancel(a.ctx)
		pulse := &swarmPulse{ctx, cancel}
		r.pulse = pulse
		renew := func(ctx context.Context, q swarmRequest) (swarmSnapshot, error) {
			cfg, hash, err := swarmSettings(panel, i)
			if err != nil || !cfg.Enabled || hash != d {
				q.Op = "leave"
			}
			return call(ctx, q)
		}
		go pulse.run(v, interval, renew, away, func(next swarmSnapshot, err error) {
			a.update(func() {
				if f.swarm != r || r.pulse != pulse {
					return
				}
				if !a.linkActive(f) {
					r.stop()
					return
				}
				if err != nil {
					r.disconnect(err)
					return
				}
				// A renewal sent before a mutation must not replace its receipt.
				if !r.busy && next.Now.After(r.view.Now) {
					a.swarmObserve(f, next, call, away)
				}
			})
		})
	}
	if r.approval == nil && e == nil && d == r.bindingDigest && p.permitted(v.LocalOnly) {
		for _, x := range v.Items {
			if p.decision(i, x, away(), v.Now) == "auto" {
				a.swarmSend(f, nil, &swarmApproval{x, d, v.Lease, true})
				return
			}
		}
	}
}

func (a *App) swarmSend(f *linkFlow, commands []swarmRequest, approval *swarmApproval) {
	r := f.swarm
	if r == nil || r.busy || !a.linkActive(f) {
		return
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	r.busy = true
	r.notice = ""
	base := a.ctx
	if r.pulse != nil {
		if len(commands) == 1 && (commands[0].Op == "leave" || commands[0].Op == "disable" || commands[0].Op == "hide") {
			r.pulse.cancel()
			r.pulse = nil
		} else {
			base = r.pulse.ctx
		}
	}
	ctx, cancel := context.WithTimeout(base, 40*time.Second)
	r.serial++
	serial := r.serial
	if approval != nil {
		r.pending = approval.item.ID
	} else {
		r.pending = commands[0].ID
	}
	r.cancel = cancel
	panel, i, lease := a.collab.panel, f.target, r.view.Lease
	if len(commands) == 1 && commands[0].Op == "bind" {
		r.bindingDigest = r.digest
	}
	call := swarmPanel(panel, i)
	away := func() bool { return swarmAway(a) }
	go func() {
		defer cancel()
		var v swarmSnapshot
		var err error
		var last string
		if approval != nil {
			last = approval.item.ID
			v, err = approval.run(ctx, panel, i, call, away)
		} else {
			for _, q := range commands {
				q.Lease = lease
				q.Away = away()
				last = q.ID
				v, err = call(ctx, q)
				if err != nil {
					break
				}
			}
		}
		a.update(func() {
			if f.swarm != r || !a.linkActive(f) || serial != r.serial {
				return
			}
			r.busy = false
			r.cancel = nil
			if err != nil {
				r.pending = last
				r.disconnect(err)
				return
			}
			r.pending = ""
			a.swarmObserve(f, v, call, away)
		})
	}()
}

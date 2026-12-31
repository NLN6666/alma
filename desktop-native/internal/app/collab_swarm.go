package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

type swarmCard struct {
	DeviceID                                   string
	User, Name, Person, Device, Avatar, Status string
	Until                                      time.Time
}
type swarmSnapshot struct {
	DeviceID                            string `json:"-"`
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
	DeviceID     string `json:"deviceId,omitempty"`
	TargetDevice string `json:"targetDevice,omitempty"`
	Presence     string `json:"presence,omitempty"`
	Op           string `json:"op"`
	User         string `json:"user"`
	Task         string `json:"task"`
	Version      string `json:"version"`
	Lease        string `json:"lease,omitempty"`
	ID           string `json:"id,omitempty"`
	Target       string `json:"target,omitempty"`
	Parent       string `json:"parent,omitempty"`
	Text         string `json:"text,omitempty"`
	Purpose      string `json:"purpose,omitempty"`
	Revision     int    `json:"revision,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Away         bool   `json:"away"`
	AllowAway    bool   `json:"allowAway,omitempty"`
	Delegate     bool   `json:"delegate,omitempty"`
}
type swarmCall func(context.Context, swarmRequest) (swarmSnapshot, error)

// Use only the panel's host-only session, never the Gitea or default profile.
// Acquire a separate CSRF pair without exposing the device binding to page JS.
func swarmPanel(panel string, i linkIdentity) swarmCall {
	return devicePanel(panel, i, "", "")
}
func devicePanel(panel string, i linkIdentity, device, presence string) swarmCall {
	return func(ctx context.Context, q swarmRequest) (swarmSnapshot, error) {
		if panel == "" || collabBase(panel) != panel {
			return swarmSnapshot{}, errSwarm
		}
		return swarmClientCall(collabNativeClient(panel, i.User), i, device, presence)(ctx, q)
	}
}
func swarmClientCall(client *collab.Client, i linkIdentity, device, presence string) swarmCall {
	return func(ctx context.Context, q swarmRequest) (swarmSnapshot, error) {
		if os.Getenv("ALMA_DISABLE_SWARM") == "1" {
			return swarmSnapshot{}, errSwarm
		}
		q.User, q.Task, q.Version = i.User, i.Task, i.Version
		q.DeviceID, q.Presence = device, presence
		v, err := panelClientPost(ctx, client, i, "swarm", q, func(body io.Reader, dst *swarmSnapshot) error {
			return json.NewDecoder(io.LimitReader(body, 4<<20)).Decode(dst)
		})
		if err != nil {
			return swarmSnapshot{}, err
		}
		if v.User != i.User || v.Project != i.Project || v.Task != i.Task || v.Version != i.Version || v.Interval < 1 || v.Interval > 300 {
			return swarmSnapshot{}, errSwarmUnknown
		}
		v.DeviceID = device
		return v, nil
	}
}

func panelPost[T any](ctx context.Context, panel string, i linkIdentity, route string, q any, decode func(io.Reader, *T) error) (T, error) {
	if panel == "" || collabBase(panel) != panel {
		var v T
		return v, errSwarm
	}
	return panelClientPost(ctx, collabNativeClient(panel, i.User), i, route, q, decode)
}
func panelClientPost[T any](ctx context.Context, client *collab.Client, i linkIdentity, route string, q any, decode func(io.Reader, *T) error) (T, error) {
	var v T
	if client == nil || !validLinkID.MatchString(i.Project) || !validLinkID.MatchString(i.Task) {
		return v, errSwarm
	}
	if err := client.PostProjectJSON(ctx, i.Project, route, q, func(body io.Reader) error {
		return decode(body, &v)
	}); err != nil {
		var apiErr *collab.APIError
		if errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 {
			return v, errSwarm
		}
		var empty T
		return empty, errSwarmUnknown
	}
	return v, nil
}

type swarmApproval struct {
	cluster       *clusterPolicy
	item          swarmItem
	digest, lease string
	automatic     bool
	bots          *projectVotes
}

func (a swarmApproval) run(ctx context.Context, panel string, i linkIdentity, call swarmCall, away func() bool) (swarmSnapshot, error) {
	x := a.item
	check := func(now time.Time) (swarmPolicy, error) {
		p, d, err := a.cluster.settings(panel, i)
		if a.cluster != nil && x.TargetDevice != a.cluster.device {
			return p, errSwarm
		}
		mode := p.decision(i, x, away(), now)
		if err != nil || d != a.digest || mode == "deny" || a.automatic && mode != "auto" || ctx.Err() != nil || a.lease == "" || a.lease == swarmZero {
			return p, errSwarm
		}
		return p, nil
	}
	var v swarmSnapshot
	initial, err := check(time.Now())
	if err != nil {
		return v, err
	}
	if initial.usesBots() != (a.bots != nil) || a.bots != nil && !a.bots.valid(ctx, initial, i, x) {
		return v, errSwarm
	}
	q := swarmRequest{Op: "claim", ID: x.ID, Revision: x.Revision, Lease: a.lease, Away: away()}
	v, err = call(ctx, q)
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
	recheck := func() error {
		q.Away = away()
		v, err = call(ctx, q)
		if err != nil {
			return err
		}
		if _, err := check(v.Now); err != nil || !matches() || !p.permitted(v.LocalOnly) ||
			a.bots != nil && !a.bots.valid(ctx, p, i, x) {
			return errSwarm
		}
		return nil
	}
	var text string
	var used int
	if a.bots != nil {
		text, used, err = a.bots.discuss(ctx, p, x, recheck)
	} else if err = recheck(); err == nil {
		text, used, err = swarmInfer(ctx, p, x)
	}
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
	cluster                           *clusterPolicy
	release                           func()
	board                             *projectBoard
	view                              swarmSnapshot
	policy                            swarmPolicy
	legacyRelay                       bool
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
			if clusterAddress(card.User, card.DeviceID) == clusterAddress(v.User, v.DeviceID) {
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
	r.board = nil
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
	if r.release != nil {
		r.release()
		r.release = nil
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
	cfg := r.cluster
	p, d, e := cfg.settings(panel, i)
	r.legacyRelay = errors.Is(e, errSwarmLegacyRelay)
	p.Key = ""
	if r.digest != d || !v.bound() {
		r.board = nil
	}
	r.policy, r.digest = p, d
	interval := time.Duration(v.Interval) * time.Second
	if !v.bound() {
		r.release = nil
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
		if cfg != nil {
			lease := v.Lease
			r.release = func() {
				go func() {
					ctx, end := context.WithTimeout(cfg.ctx, 5*time.Second)
					defer end()
					_, _ = call(ctx, swarmRequest{Op: "leave", Lease: lease})
				}()
			}
		}
		ctx, cancel := context.WithCancel(a.ctx)
		pulse := &swarmPulse{ctx, cancel}
		r.pulse = pulse
		renew := func(ctx context.Context, q swarmRequest) (swarmSnapshot, error) {
			live, hash, err := cfg.settings(panel, i)
			if err != nil || !live.Enabled || hash != d {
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
	if cfg == nil && r.approval == nil && e == nil && d == r.bindingDigest && p.permitted(v.LocalOnly) {
		for _, x := range v.Items {
			if clusterAddress(x.Target, x.TargetDevice) == clusterAddress(i.User, v.DeviceID) && p.decision(i, x, away(), v.Now) == "auto" {
				a.swarmSend(f, nil, &swarmApproval{item: x, digest: d, lease: v.Lease, automatic: true})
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
	timeout := 40 * time.Second
	if approval != nil && approval.bots != nil {
		timeout = min(time.Until(approval.item.Until), 10*time.Second+30*time.Second*time.Duration(len(approval.bots.speakers(approval.item))))
	}
	ctx, cancel := context.WithTimeout(base, timeout)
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
	r.cluster = nil
	if group := a.collab.clusters[i.Project]; group != nil && group.policy != nil && group.policy.ctx.Err() == nil {
		r.cluster = group.policy
		call = devicePanel(panel, i, group.view.DeviceID, group.view.Presence)
	}
	if approval != nil {
		approval.cluster = r.cluster
	}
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

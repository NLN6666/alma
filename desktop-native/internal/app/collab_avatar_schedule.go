package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/delivery"
)

// The authenticated project session owns polling, not the settings drawer.
// Context notifications are wakeups only: every step re-reads server authority.
type avatarSchedule struct {
	path   string
	timer  *time.Timer
	cancel context.CancelFunc
}

func (s *collabState) stopAvatar() {
	if job := s.delivery; job != nil {
		if job.timer != nil {
			job.timer.Stop()
		}
		if job.cancel != nil {
			job.cancel()
		}
		s.delivery = nil
	}
}

func (a *App) avatarSessionPath() string {
	s := &a.collab
	if !avatarEnabled() || !s.shown || s.native.ws.syncState.Phase != collab.SyncLive || s.native.ws.syncProjID == "" || a.ctx == nil || a.ctx.Err() != nil {
		return ""
	}
	key := a.linkKey()
	if key == "" {
		return ""
	}
	return avatarGrantPath(avatarStoreDir(), key, s.native.ws.syncProjID)
}

func (a *App) wakeAvatar() {
	s := &a.collab
	// Single-writer guard: once our launched Go sidecar owns delivery, the legacy
	// foreground timer NEVER runs—even across transient HTTP disconnects.
	if a.deliveryManagedBySidecar() {
		s.stopAvatar()
		return
	}
	path := a.avatarSessionPath()
	if job := s.delivery; job != nil && job.path == path && job.cancel != nil {
		return
	}
	s.stopAvatar()
	if path == "" {
		return
	}
	job := &avatarSchedule{path: path}
	s.delivery = job
	a.scheduleAvatar(job, 0)
}

func (a *App) scheduleAvatar(job *avatarSchedule, delay time.Duration) {
	job.timer = time.AfterFunc(delay, func() {
		a.update(func() {
			s := &a.collab
			if s.delivery != job {
				return
			}
			if job.path != a.avatarSessionPath() {
				s.stopAvatar()
				return
			}
			if f := s.links.flow; f != nil && f.busy {
				a.scheduleAvatar(job, 2*time.Second)
				return
			}
			g, ok, err := loadAvatarGrant(job.path)
			if err != nil || !ok || g.Panel != s.panel || g.User != s.activeUserID() || g.Project != s.native.ws.syncProjID || (!g.Automatic && g.PendingSyncOp != "revoke") || (g.Status != "Active" && g.PendingSyncOp != "revoke") {
				s.stopAvatar()
				return
			}
			// Round-2 #1: Legacy foreground auto-scheduler MUST NEVER drive Assisted mode
			// (Assisted outbound actions require dedicated human approval via sole worker).
			if g.PendingSyncOp != "revoke" && delivery.NormalizePilotMode(g.PilotMode) == delivery.PilotAssisted {
				s.stopAvatar()
				return
			}
			device, err := loadOrCreateDeviceID(avatarStoreDir())
			if err != nil || device != g.DeviceID {
				s.stopAvatar()
				return
			}
			ctx, cancel := context.WithTimeout(a.ctx, 5*time.Minute)
			job.cancel = cancel
			r := a.newAvatarRunner(ctx, device)
			go func() {
				defer cancel()
				summary, err := r.pollAvatar(ctx, job.path, g)
				a.update(func() {
					if s.delivery != job {
						return
					}
					job.cancel = nil
					if job.path != a.avatarSessionPath() {
						s.stopAvatar()
						return
					}
					if f := s.links.flow; f != nil && f.avatar != nil && f.avatar.grant.GrantID == g.GrantID {
						d := f.avatar
						if summary.Run.LocalState != "" {
							d.run = summary.Run
							d.hasRun = true
						}
						if err != nil {
							d.notice = err.Error()
						} else if summary.State != "" {
							d.notice = "自动执行：" + summary.State + " " + summary.Blocked
						}
						if g.PendingSyncOp == "revoke" && err == nil {
							d.loaded = false
						}
					}
					if err == nil && ((summary.State == "Completed" && g.Task != "") || g.PendingSyncOp == "revoke") {
						s.stopAvatar()
						return
					}
					delay := 15 * time.Second
					if err == nil && !summary.Stopped && summary.Blocked == "" {
						switch summary.State {
						case "Preparing", "Developing", "Testing", "Publishing", "Revising":
							delay = time.Second
						}
					}
					a.scheduleAvatar(job, delay)
				})
			}()
		})
	})
}

func (a *App) newAvatarRunner(ctx context.Context, device string) *avatarRunner {
	client := a.client
	return &avatarRunner{botClient: client, StoreDir: avatarStoreDir(), DeviceID: device, RemoteName: "origin", MCPFile: os.Getenv("ALMA_AVATAR_MCP_FILE"),
		TrustChecker: func(root string) bool { return root != "" && checkWorkTrust(ctx, client, root) == nil },
		ProviderLookup: func(c context.Context, id string) (api.ProvConfig, bool) {
			ps, err := client.ProvList(c)
			if err == nil {
				for _, p := range ps {
					if p.ID == id && a2ProviderReady(p) {
						return p, true
					}
				}
			}
			return api.ProvConfig{}, false
		}}
}

func (r *avatarRunner) pollAvatar(ctx context.Context, path string, g avatarGrant) (avatarRunSummary, error) {
	i := linkIdentity{User: g.User, Project: g.Project, Task: g.Task}
	if g.PendingSyncOp == "revoke" {
		ag, err := panelAgentFor(r.MCPFile, g.Panel, i)
		if err != nil {
			return avatarRunSummary{}, err
		}
		call := func(c context.Context, name string, args, out any) error {
			return avatarCallMCP(ag, c, name, args, out)
		}
		if err := verifyAvatarToken(ctx, call, i); err != nil {
			return avatarRunSummary{}, err
		}
		_, synced, err := syncRevokeAvatarGrant(ctx, call, path, g, i)
		if err == nil && !synced {
			err = errors.New("远端撤权待同步。")
		}
		return avatarRunSummary{}, err
	}
	if !g.Automatic || g.Status != "Active" || g.PendingSyncOp != "" || !avatarExecutionAllowed() {
		return avatarRunSummary{Stopped: true}, errAvatarAuth
	}
	// Round-2 #1: Legacy auto-poll NEVER advances Assisted mode past human approval boundary.
	if delivery.NormalizePilotMode(g.PilotMode) == delivery.PilotAssisted {
		return avatarRunSummary{State: "WaitingOutboundApproval", Blocked: "assisted_requires_background_worker_approval", Stopped: true}, nil
	}
	if i.Task != "" {
		return r.ReconcileAndStep(ctx, g.Panel, i, path)
	}
	return r.pollProject(ctx, path, g, i)
}

// Resume durable tasks first, including lost claims no longer listed as Ready.
func (r *avatarRunner) pollProject(ctx context.Context, path string, g avatarGrant, i linkIdentity) (avatarRunSummary, error) {
	ag, err := panelAgentFor(r.MCPFile, g.Panel, i)
	if err != nil {
		return avatarRunSummary{}, err
	}
	call := func(c context.Context, name string, args, out any) error {
		return avatarCallMCP(ag, c, name, args, out)
	}
	if err := verifyAvatarToken(ctx, call, i); err != nil {
		return avatarRunSummary{}, err
	}
	dir := filepath.Join(r.StoreDir, "runs")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return avatarRunSummary{}, err
	}
	tasks := []string{}
	seen := map[string]bool{}
	for _, file := range entries {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			return avatarRunSummary{}, err
		}
		var rec struct{ Panel, User, Project, Task, DeviceID, LocalState, GrantID string }
		if err := json.Unmarshal(raw, &rec); err != nil {
			return avatarRunSummary{}, err
		}
		if rec.Panel == g.Panel && rec.User == i.User && rec.Project == i.Project && rec.DeviceID == g.DeviceID && rec.GrantID == g.GrantID && rec.LocalState != "Completed" && validLinkID.MatchString(rec.Task) {
			tasks = append(tasks, rec.Task)
			seen[rec.Task] = true
		}
	}
	args := map[string]any{"projectId": i.Project, "limit": 50}
	for {
		var page readyAssignmentPage
		if err := call(ctx, "list_ready_assignments", args, &page); err != nil {
			return avatarRunSummary{}, err
		}
		for _, item := range page.Items {
			if item.ProjectID == i.Project && validLinkID.MatchString(item.TaskID) && !seen[item.TaskID] {
				tasks = append(tasks, item.TaskID)
				seen[item.TaskID] = true
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		args["cursor"] = *page.NextCursor
	}
	var result avatarRunSummary
	for _, task := range tasks {
		i.Task = task
		summary, err := r.ReconcileAndStep(ctx, g.Panel, i, path)
		if err != nil {
			return summary, err
		}
		result = summary
	}
	return result, nil
}

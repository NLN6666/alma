package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

// P9-09: Collaboration runs 100% natively without creating any mygo.WebView.
// collabWebViewsCreated remains permanently 0 and is asserted by P9 tests.
var collabWebViewsCreated atomic.Int64

var (
	collabNativeMu       sync.Mutex
	collabNativeSessions = map[string]*collab.Client{}
)

func collabSessionKey(panel, userID string) string {
	return collab.NormalizeBase(panel) + "\x00" + strings.ToLower(strings.TrimSpace(userID))
}

func registerCollabNativeClient(panel, userID string, client *collab.Client) {
	if panel == "" || userID == "" || client == nil {
		return
	}
	collabNativeMu.Lock()
	collabNativeSessions[collabSessionKey(panel, userID)] = client
	collabNativeMu.Unlock()
}

func unregisterCollabNativeClient(panel, userID string, client *collab.Client) {
	if panel == "" || userID == "" {
		return
	}
	key := collabSessionKey(panel, userID)
	collabNativeMu.Lock()
	if cur, ok := collabNativeSessions[key]; ok && (client == nil || cur == client) {
		delete(collabNativeSessions, key)
	}
	collabNativeMu.Unlock()
}

func collabNativeClient(panel, userID string) *collab.Client {
	collabNativeMu.Lock()
	defer collabNativeMu.Unlock()
	c := collabNativeSessions[collabSessionKey(panel, userID)]
	if c == nil || !c.HasSession() {
		return nil
	}
	return c
}

type nativeCollabState struct {
	gen       uint64
	connected bool
	busy      bool
	switching bool
	wasShown  bool

	panelInput     string
	giteaInput     string
	userName       string
	password       string
	revealPassword bool
	curPassword    string
	newPassword    string
	confirmPass    string
	linkPassword   string

	status  string
	errText string

	providers    collab.AuthProviders
	session      *collab.SessionState
	projects     []collab.ProjectSummary
	progress     map[string]collab.ProjectProgress
	stopProgress context.CancelFunc
	projectsAt   time.Time
	projectsErr  string

	giteaCLI      api.CodePage
	giteaCLICheck bool
	giteaCLIErr   string

	oauth       *collab.OAuthAttempt
	oauthCancel context.CancelFunc
	oauthKind   string // "login" | "link"

	renewTimer *time.Timer
	reqCancel  context.CancelFunc

	ws collabWorkspaceState

	// Injectable hooks for tests (nil in production).
	clientOpts   collab.ClientOptions
	openBrowser  func(string)
	readCode     func(context.Context, api.CodeQuery) (api.CodePage, error)
	readGitHub   func(context.Context, api.CodeQuery) (api.CodePage, error)
	inspectGitea func(context.Context, api.GiteaInspectQuery) (api.GiteaInspectResponse, error)
	mutateGitea  func(context.Context, api.GiteaMutateQuery) (api.GiteaMutateResponse, error)
}

func (n *nativeCollabState) effectiveClientOpts() collab.ClientOptions {
	opts := n.clientOpts
	if opts.Transport == nil && opts.TLSConfig == nil {
		opts.TLSConfig = x3CustomTLS()
	}
	return opts
}

func (n *nativeCollabState) stopOAuth() {
	if n.oauthCancel != nil {
		n.oauthCancel()
		n.oauthCancel = nil
	}
	if n.oauth != nil {
		n.oauth.Cancel()
		n.oauth = nil
	}
	n.oauthKind = ""
}

func (n *nativeCollabState) stopRenew() {
	if n.renewTimer != nil {
		n.renewTimer.Stop()
		n.renewTimer = nil
	}
}

func (n *nativeCollabState) stopPending() {
	if n.reqCancel != nil {
		n.reqCancel()
		n.reqCancel = nil
	}
}

func (n *nativeCollabState) clearPasswords() {
	n.revealPassword = false
	n.password = ""
	n.curPassword = ""
	n.newPassword = ""
	n.confirmPass = ""
	n.linkPassword = ""
}

func (s *collabState) dropSession(logoutServer bool) {
	s.stopCenters()
	if s.host != nil && s.native.session != nil {
		s.host.collabClearAlerts()
	}
	s.stopClusters()
	s.invalidatePanelAccess()
	s.accessDraft = nil
	s.stopAvatar()
	n := &s.native
	n.stopOAuth()
	n.stopRenew()
	n.stopPending()
	n.ws.resetAll()
	n.switching = false
	n.projects = nil
	n.progress = nil
	if n.stopProgress != nil {
		n.stopProgress()
		n.stopProgress = nil
	}
	n.projectsAt = time.Time{}
	n.projectsErr = ""
	n.clearPasswords()
	if cur := n.session; cur != nil {
		n.session = nil
		unregisterCollabNativeClient(cur.Base, cur.Session.UserID, cur.Client)
		if logoutServer {
			client := cur.Client
			go func() { _ = client.Logout(context.Background()) }()
		} else {
			cur.Client.Close()
		}
	}
}

func (s *collabState) nativeClose() {
	n := &s.native
	n.gen++
	s.dropSession(true)
	n.connected = false
	n.busy = false
	n.providers = collab.AuthProviders{}
	n.giteaCLI = api.CodePage{}
	n.giteaCLICheck = false
	n.giteaCLIErr = ""
	n.status = ""
	n.errText = ""
}

func (a *App) collabNativeCtx() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (a *App) collabNativeOpenBrowser() func(string) {
	if a.collab.native.openBrowser != nil {
		return a.collab.native.openBrowser
	}
	return openExternal
}

const collabEndpointsKey = "alma:workspace-service-endpoints"

type collabEndpoints struct {
	Panel string `json:"panel"`
	Gitea string `json:"gitea"`
}

func (n *nativeCollabState) restoreEndpoints() {
	var saved collabEndpoints
	if artPrefGet(collabEndpointsKey, &saved) {
		if panel, gitea, err := collab.ValidateEndpoints(saved.Panel, saved.Gitea); err == nil {
			n.panelInput, n.giteaInput = panel, gitea
		}
	}
}

func (a *App) collabNativeConnect() {
	s := &a.collab
	n := &s.native
	panel, gitea, err := collab.ValidateEndpoints(n.panelInput, n.giteaInput)
	if err != nil {
		n.errText = err.Error()
		return
	}
	n.stopOAuth()
	n.stopRenew()
	n.stopPending()
	if n.session != nil && n.session.Base != panel {
		s.dropSession(true)
		s.dropFlow()
		s.designDrafts = nil
	}
	n.gen++
	gen := n.gen
	s.panel, s.gitea = panel, gitea
	n.panelInput, n.giteaInput = panel, gitea
	s.host = a
	n.busy = true
	n.errText = ""
	n.status = "正在连接协作实例…"
	n.giteaCLI = api.CodePage{}
	n.giteaCLICheck = false
	n.giteaCLIErr = ""

	opts := n.effectiveClientOpts()
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	n.reqCancel = cancel
	go func() {
		defer cancel()
		client, err := collab.NewClient(panel, opts)
		var providers collab.AuthProviders
		if err == nil {
			providers, err = client.ProbeProviders(ctx)
			client.Close()
		}
		a.update(func() {
			if n.gen != gen {
				return
			}
			n.busy = false
			n.reqCancel = nil
			if err != nil {
				n.connected = false
				n.status = ""
				n.errText = "无法连接协作实例：" + err.Error()
				return
			}
			n.connected = true
			artPrefSet(collabEndpointsKey, collabEndpoints{Panel: panel, Gitea: gitea})
			n.providers = providers
			n.status = ""
			n.errText = ""
			if gitea != "" {
				a.collabNativeCheckGiteaCLI()
			}
		})
	}()
}

func (a *App) collabNativeLoginPassword() {
	s := &a.collab
	n := &s.native
	if !n.connected || n.busy || s.panel == "" {
		return
	}
	user := strings.TrimSpace(n.userName)
	pass := n.password
	n.password = ""
	if user == "" || pass == "" {
		n.errText = "请输入用户名和密码。"
		return
	}
	n.stopOAuth()
	n.stopPending()
	n.busy = true
	n.errText = ""
	n.status = "正在验证账号…"
	gen := n.gen
	panel, gitea, opts := s.panel, s.gitea, n.effectiveClientOpts()
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	n.reqCancel = cancel
	go func() {
		defer cancel()
		state, err := collab.LoginPassword(ctx, panel, gitea, user, pass, opts)
		a.update(func() {
			if n.gen != gen {
				if state != nil {
					state.Client.Close()
				}
				return
			}
			n.busy = false
			n.reqCancel = nil
			if err != nil {
				n.errText = "登录失败：" + err.Error()
				n.status = ""
				return
			}
			a.collabNativeCommitSession(state, "已登录协作账号。")
		})
	}()
}

func (a *App) collabNativeCommitSession(next *collab.SessionState, msg string) {
	s := &a.collab
	n := &s.native
	s.dropFlow()
	s.designDrafts = nil
	old := n.session
	s.dropSession(false)
	if old != nil && old.Client != next.Client {
		go func() { _ = old.Client.Logout(context.Background()) }()
	}
	n.gen++
	n.session = next
	n.providers = next.Providers
	n.switching = false
	n.errText = ""
	n.status = msg
	s.links.selection = linkSelection{User: next.Session.UserID}
	registerCollabNativeClient(next.Base, next.Session.UserID, next.Client)
	if !next.Session.MustChangePassword {
		a.collabNavStartSession()
		a.collabNativeFetchProjects()
	}
	a.collabNativeScheduleRenew()
	if s.gitea != "" {
		a.collabNativeCheckGiteaCLI()
	}
}

func (a *App) collabNativeStartOAuth(purpose string) {
	s := &a.collab
	n := &s.native
	if !n.connected || n.oauth != nil || !n.providers.Gitea {
		return
	}
	var linkBase *collab.Client
	curPass := ""
	if purpose == "link" {
		if n.session == nil || n.session.Client == nil {
			return
		}
		curPass = n.linkPassword
		n.linkPassword = ""
		if curPass == "" {
			n.errText = "绑定 Gitea 账号前请输入当前协作账号密码。"
			return
		}
		linkBase = n.session.Client
	}
	n.errText = ""
	n.status = "正在启动系统浏览器 Gitea 授权…"
	gen := n.gen
	panel, gitea, opts := s.panel, s.gitea, n.effectiveClientOpts()
	opener := a.collabNativeOpenBrowser()
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 5*time.Minute)
	n.oauthCancel = cancel
	n.oauthKind = purpose
	go func() {
		startCtx, stopStart := context.WithTimeout(ctx, 12*time.Second)
		attempt, err := collab.StartNativeGiteaOAuth(startCtx, panel, gitea, purpose, curPass, linkBase, opts, opener)
		stopStart()
		if err != nil {
			cancel()
			a.update(func() {
				if n.gen != gen || n.oauthKind != purpose {
					return
				}
				n.oauthCancel = nil
				n.oauthKind = ""
				n.status = ""
				n.errText = "无法启动 Gitea 授权：" + err.Error()
			})
			return
		}
		a.update(func() {
			if n.gen != gen || n.oauthKind != purpose {
				attempt.Cancel()
				return
			}
			n.oauth = attempt
			if purpose == "link" {
				n.status = "正在等待系统浏览器完成 Gitea 绑定授权…"
			} else {
				n.status = "正在等待系统浏览器完成 Gitea 登录授权…"
			}
		})
		res, waitErr := attempt.Wait(ctx)
		cancel()
		a.update(func() {
			if n.gen != gen {
				if res != nil && res.Session != nil {
					res.Session.Client.Close()
				}
				return
			}
			n.oauth = nil
			n.oauthCancel = nil
			n.oauthKind = ""
			if waitErr != nil {
				n.status = ""
				if errors.Is(waitErr, collab.ErrOAuthCancelled) {
					n.status = "已取消授权，当前账号保持不变。"
					return
				}
				n.errText = waitErr.Error()
				return
			}
			if res.Purpose == "link" {
				a.collab.links.selection.Epoch++
				a.collab.dropFlow()
				n.status = "已绑定 Gitea 账号：" + res.GiteaUser
				a.collabNativeRefreshSession(false)
				return
			}
			a.collabNativeCommitSession(res.Session, "已通过 Gitea OAuth 登录。")
		})
	}()
}

func (a *App) collabNativeCancelOAuth() {
	n := &a.collab.native
	if n.oauth == nil && n.oauthCancel == nil {
		return
	}
	n.stopOAuth()
	n.errText = ""
	n.status = "已取消授权，当前账号保持不变。"
}

func (a *App) collabNativeUnlinkGitea() {
	n := &a.collab.native
	if n.session == nil || n.busy {
		return
	}
	n.busy = true
	n.errText = ""
	gen := n.gen
	client := n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	n.reqCancel = cancel
	go func() {
		defer cancel()
		err := client.UnlinkGitea(ctx)
		a.update(func() {
			if n.gen != gen {
				return
			}
			n.busy = false
			n.reqCancel = nil
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.errText = "解除绑定失败：" + err.Error()
				return
			}
			a.collab.links.selection.Epoch++
			a.collab.dropFlow()
			n.status = "已解除 Gitea 账号绑定。"
			a.collabNativeRefreshSession(false)
		})
	}()
}

func (a *App) collabNativeChangePassword() {
	n := &a.collab.native
	if n.session == nil || n.busy {
		return
	}
	cur, next, confirm := n.curPassword, n.newPassword, n.confirmPass
	n.clearPasswords()
	if cur == "" || len(next) < 12 || next != confirm {
		n.errText = "请输入当前密码，且两次输入的新密码须一致（12–256 位）。"
		return
	}
	n.busy = true
	n.errText = ""
	gen := n.gen
	client := n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	n.reqCancel = cancel
	go func() {
		defer cancel()
		err := client.ChangePassword(ctx, cur, next)
		a.update(func() {
			if n.gen != gen {
				return
			}
			n.busy = false
			n.reqCancel = nil
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.errText = "修改密码失败：" + err.Error()
				return
			}
			n.gen++
			a.collab.dropSession(false)
			a.collab.dropFlow()
			a.collab.designDrafts = nil
			a.collab.links.selection = linkSelection{}
			n.status = "密码已更新，请使用新密码重新登录。"
		})
	}()
}

func (a *App) collabNativeLogout() {
	s := &a.collab
	n := &s.native
	s.dropFlow()
	s.designDrafts = nil
	s.links.selection = linkSelection{}
	n.gen++
	s.dropSession(true)
	n.busy = false
	n.errText = ""
	n.status = "已退出登录并清除本机会话与受限视图。"
}

func (a *App) collabNativeSwitchInstance() {
	s := &a.collab
	n := &s.native
	s.dropFlow()
	s.designDrafts = nil
	s.links.selection = linkSelection{}
	n.gen++
	s.dropSession(true)
	n.connected = false
	n.busy = false
	n.providers = collab.AuthProviders{}
	n.giteaCLI = api.CodePage{}
	n.giteaCLICheck = false
	n.giteaCLIErr = ""
	n.errText = ""
	n.status = ""
}

func (a *App) collabNativeRevoked() {
	s := &a.collab
	n := &s.native
	s.dropFlow()
	s.designDrafts = nil
	s.links.selection = linkSelection{}
	n.gen++
	s.dropSession(false)
	n.busy = false
	n.status = ""
	n.errText = "协作会话已过期或被撤销，已清除受限内容，请重新登录。"
}

func (a *App) collabNativeScheduleRenew() {
	n := &a.collab.native
	n.stopRenew()
	if n.session == nil || !a.collab.shown {
		return
	}
	gen := n.gen
	n.renewTimer = time.AfterFunc(30*time.Second, func() {
		a.update(func() {
			if n.gen != gen || n.session == nil || !a.collab.shown {
				return
			}
			a.collabNativeRefreshSession(true)
		})
	})
}

func (a *App) collabNativeRefreshSession(silent bool) {
	n := &a.collab.native
	if n.session == nil {
		return
	}
	gen := n.gen
	client := n.session.Client
	providers := n.providers
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		sess, gitea, err := client.RefreshSession(ctx, providers)
		a.update(func() {
			if n.gen != gen || n.session == nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				if !silent {
					n.errText = "会话核验失败：" + err.Error()
				}
				a.collabNativeScheduleRenew()
				return
			}
			if sess.UserID != n.session.Session.UserID || sess.MustChangePassword != n.session.Session.MustChangePassword {
				a.collabNativeRevoked()
				return
			}
			n.session.Session = sess
			n.session.Gitea = gitea
			n.session.VerifiedAt = time.Now()
			if !silent {
				n.errText = ""
				n.status = "会话有效。"
			}
			a.collabNativeScheduleRenew()
		})
	}()
}

func (a *App) collabNativeFetchProjects() {
	n := &a.collab.native
	if n.session == nil || n.session.Session.MustChangePassword {
		return
	}
	gen := n.gen
	client := n.session.Client
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		rows, err := client.ListProjects(ctx)
		a.update(func() {
			if n.gen != gen || n.session == nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.projectsErr = "读取项目列表失败：" + err.Error()
				return
			}
			n.projects = rows
			a.restoreCenters(rows)
			a.restoreClusters(rows)
			if n.stopProgress != nil {
				n.stopProgress()
			}
			progressCtx, stop := context.WithCancel(a.collabNativeCtx())
			n.stopProgress = stop
			n.progress = make(map[string]collab.ProjectProgress, len(rows))
			go func() {
				for _, row := range rows {
					if progressCtx.Err() != nil {
						return
					}
					if row.ArchivedAt != nil {
						continue
					}
					ctx, cancel := context.WithTimeout(progressCtx, 8*time.Second)
					snap, err := client.Snapshot(ctx, row.ProjectID)
					cancel()
					if err != nil {
						if collab.IsUnauthorized(err) {
							a.update(func() {
								if n.gen == gen && progressCtx.Err() == nil {
									a.collabNativeRevoked()
								}
							})
							return
						}
						continue
					}
					if snap.ProjectID != row.ProjectID {
						continue
					}
					progress := snap.Progress
					a.update(func() {
						if n.gen == gen && progressCtx.Err() == nil {
							n.progress[row.ProjectID] = progress
						}
					})
				}
			}()
			n.projectsAt = time.Now()
			n.projectsErr = ""
		})
	}()
}

func (a *App) collabNativeCheckGiteaCLI() {
	s := &a.collab
	n := &s.native
	if s.gitea == "" {
		return
	}
	readCode := n.readCode
	if readCode == nil {
		if a.client == nil {
			n.giteaCLICheck = true
			n.giteaCLI = api.CodePage{Error: "offline"}
			n.giteaCLIErr = "本机 Alma 服务未连接，无法核验 Gitea CLI 身份。"
			return
		}
		readCode = a.client.ReadCode
	}
	gen := n.gen
	host := strings.TrimSuffix(s.gitea, "/")
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		page, err := readCode(ctx, api.CodeQuery{Host: host, Kind: "identity", Repo: "placeholder/check", Repository: "1"})
		a.update(func() {
			if n.gen != gen {
				return
			}
			n.giteaCLICheck = true
			if err != nil {
				n.giteaCLI = api.CodePage{Error: "offline"}
				n.giteaCLIErr = "无法读取 Gitea CLI 身份：" + err.Error()
				return
			}
			n.giteaCLI = page
			n.giteaCLIErr = giteaCLIErrorText(page.Error)
		})
	}()
}

func giteaCLIErrorText(code string) string {
	switch code {
	case "":
		return ""
	case "missing":
		return "未检测到 gt CLI。"
	case "login":
		return "gt 尚未登录此 Gitea 实例。"
	case "account":
		return "gt 登录账号与当前核验不一致。"
	case "unsupported":
		return "当前 gt CLI 版本不支持身份核验。"
	case "limit":
		return "Gitea 请求被限流（HTTP 429）。"
	case "denied":
		return "无权读取 Gitea 身份信息。"
	default:
		return "Gitea 实例暂不可达或离线。"
	}
}

func collabGitHubHostsText() string {
	raw := strings.TrimSpace(os.Getenv("ALMA_COLLAB_GITHUB_HOSTS"))
	if raw == "" {
		return ""
	}
	return raw
}

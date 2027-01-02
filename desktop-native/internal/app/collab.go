package app

import (
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/yetone/alma/desktop-native/internal/delivery"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

// Saved addresses only prefill the form. Active endpoints and session state
// remain window-local; startup never contacts a site.
type collabState struct {
	centers                   map[string]*centerState
	clusters                  map[string]*projectCluster
	shown, dark, confirmClose bool
	panel, gitea, status      string
	links                     linkSession
	grant                     *panelGrant
	accessDraft               *panelAccessDraft
	workspaceApproval         *workspacePassword
	devDrafts                 map[devScope]map[string]*devFile
	designDrafts              map[string]*designDraft
	delivery                  *avatarSchedule
	bg                        *deliveryController
	p13                       *p13State
	p14                       *p14State
	native                    nativeCollabState
	host                      *App
}

const collabID = `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`

func collabURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		strings.ContainsAny(raw, "\\\r\n\t") || strings.HasSuffix(u.Host, ":") ||
		u.RawPath != "" || strings.Contains(u.Path, "%") {
		return nil
	}
	if u.Path != "" && u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return nil
	}
	u.Host = strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || strconv.Itoa(int(n)) != port {
			return nil
		}
	}
	return u
}

func collabBase(raw string) string {
	u := collabURL(strings.TrimSpace(raw))
	if u == nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	return strings.TrimSuffix(u.String(), "/") + "/"
}

func (s *collabState) reset(status string) {
	s.invalidatePanelAccess()
	s.accessDraft = nil
	s.stopAvatar()
	if s.host != nil {
		s.host.deliveryClearSessionCache()
	}
	s.dropFlow()
	s.designDrafts = nil
	s.links = linkSession{}
	s.status = status
}

func (s *collabState) hide() {
	s.stopAvatar()
	if s.host != nil {
		// Emit a named leave event instead of killing background delivery (BG01 / ARC 1.1).
		s.host.deliveryNoteForeground(false, delivery.LeaveReasonSwitchChat)
	}
	s.native.stopRenew()
	s.native.wasShown = false
	s.shown = false
}

func (s *collabState) close() {
	s.reset("")
	s.nativeClose()
	s.confirmClose = false
}

func (a *App) collabConnect() {
	a.collabNativeConnect()
}

func (a *App) collabPane(c *ui.Context, p *theme.Palette) {
	a.collabNativePane(c, p)
}

package app

// These are local choices, not authority. Only the choice is persisted;
// the grant and each turn must come from the active session.
type panelAccess struct {
	off, start, comment, check, submit bool
}

func (p panelAccess) writes() bool { return p.start || p.comment || p.check || p.submit }

// A preference belongs to this chat's exact task edge and project binding.
// The enclosing linkBook is already keyed by local server, panel and account.
// A preference never bypasses the binding, account, policy and capability
// checks done against the current session when a turn uses collaboration.
type panelTaskScope struct {
	Edge    localChat
	Binding localBinding
}

type storedPanelAccess struct {
	Scope   panelTaskScope
	Off     bool `json:",omitempty"`
	Start   bool `json:",omitempty"`
	Comment bool `json:",omitempty"`
	Check   bool `json:",omitempty"`
	Submit  bool `json:",omitempty"`
}

func (b linkBook) panelTaskScope(thread string) (panelTaskScope, bool) {
	edge := b.Chats[thread]
	binding := b.Roots[edge.Root]
	return panelTaskScope{edge, binding}, edge.Task != "" && edge.Workspace != "" && binding.Project != ""
}

func (b linkBook) panelTaskAccess(thread string) panelAccess {
	if saved, found := b.TaskAccess[thread]; found {
		if scope, ok := b.panelTaskScope(thread); ok && saved.Scope == scope {
			if saved.Off {
				return panelAccess{off: true}
			}
			return panelAccess{start: saved.Start, comment: saved.Comment, check: saved.Check, submit: saved.Submit}
		}
	}
	return panelAccess{off: b.NoAgent[thread]}
}

func (b linkBook) panelReadBlocked(thread string) bool {
	return b.panelTaskAccess(thread).off
}

func (b *linkBook) setPanelTaskAccess(thread string, access panelAccess) bool {
	scope, ok := b.panelTaskScope(thread)
	if !ok {
		return false
	}
	if access.off {
		access = panelAccess{off: true}
	}
	if b.TaskAccess == nil {
		b.TaskAccess = make(map[string]storedPanelAccess)
	}
	b.TaskAccess[thread] = storedPanelAccess{
		Scope: scope, Off: access.off, Start: access.start,
		Comment: access.comment, Check: access.check, Submit: access.submit,
	}
	return true
}

func (b *linkBook) setPanelRead(thread string, allow bool) {
	if b.setPanelTaskAccess(thread, panelAccess{off: !allow}) {
		return
	}
	if allow {
		delete(b.NoAgent, thread)
		return
	}
	if b.NoAgent == nil {
		b.NoAgent = map[string]bool{}
	}
	b.NoAgent[thread] = true
}

package app

import (
	"slices"
	"strconv"
	"strings"
)

// Only an explicit composer send carries an intent. Neither replayed history,
// a live refresh nor another member can spend this device's model budget.
type centerReplyIntent struct {
	jobs []*centerBotRun
}

func (a *App) centerReplyPlan(s *centerState, t centerTeam, refs []centerRef) *centerReplyIntent {
	if len(refs) == 0 || !a.centerCurrent(s, t) {
		return nil
	}
	g := a.collab.clusters[s.project]
	if g == nil || !g.online() || g.policy == nil {
		return nil
	}
	r := a.centerReader(s, t)
	seat := r.cluster.selfSeat()
	var intent *centerReplyIntent
	for _, ref := range refs {
		if ref.Kind != "bot" || ref.Device != seat {
			continue
		}
		ref.Title = ""
		job := &centerBotRun{reader: r, policy: g.policy, bot: ref, source: centerMessage{Refs: refs}, grants: s.botGrants(t, g.policy, ref.ID), away: func() bool { return swarmAway(a) }}
		if !job.policyOK(s.resources.ctx) || !job.grants.allows("post") {
			continue
		}
		if intent == nil {
			intent = &centerReplyIntent{}
		}
		intent.jobs = append(intent.jobs, job)
	}
	return intent
}

func (i *centerReplyIntent) notice() string {
	var names []string
	for _, j := range i.jobs {
		names = append(names, "@"+j.bot.ID)
	}
	p := i.jobs[0].policy.policy
	return centerL("replyConsent", "Send to let {{bots}} reply in this team using {{model}} at {{endpoint}}. The model receives this message and permitted reference excerpts.", "bots", strings.Join(names, ", "), "model", p.Model, "endpoint", p.Endpoint)
}

func (a *App) centerBotUpdated(s *centerState, q centerCommand) {
	t, ok := s.view.team(s.selected)
	if !ok || !a.centerCurrent(s, t) {
		return
	}
	u := &s.resources
	if q.Op == "send" && q.Replies != nil && q.Refs != nil && q.ClientMessageID != "" && q.Team == t.ID && q.Generation == t.Generation && q.DerivedFrom == 0 {
		for _, job := range q.Replies.jobs {
			if !sameCenterScope(job.reader.team, t) || !slices.EqualFunc(job.source.Refs, *q.Refs, centerSameRef) {
				continue
			}
			job.source = centerMessage{ClientMessageID: q.ClientMessageID, Device: s.view.Device, Text: q.Text, Refs: *q.Refs}
			job.remoteApproved = !job.localModel()
			u.replies = append(u.replies, job)
		}
		q.Replies.jobs = nil
	}
	if q.Op == "sync" && q.Team == t.ID && q.Generation == t.Generation {
		for _, job := range u.replies {
			if job.source.Seq != 0 {
				continue
			}
			for i := len(s.messages) - 1; i >= 0 && s.messages[i].Seq > q.After; i-- {
				m := s.messages[i]
				if m.ClientMessageID != job.source.ClientMessageID || m.Device != job.source.Device {
					continue
				}
				if !m.Retracted && m.DerivedFrom == 0 && m.UnavailableRefs == 0 && m.Text == job.source.Text && m.Attachment == "" && slices.EqualFunc(m.Refs, job.source.Refs, centerSameRef) {
					job.source = m
				}
				break
			}
		}
		if !s.view.More {
			u.replies = slices.DeleteFunc(u.replies, func(j *centerBotRun) bool { return j.source.Seq == 0 })
		}
	}
	a.centerNextReply(s, t)
}

func (b *centerBots) discardRevoked() {
	if j := b.job; j != nil && (j.policy.ctx.Err() != nil || j.grants.ctx.Err() != nil) {
		b.close()
	}
}

func (a *App) centerNextReply(s *centerState, t centerTeam) {
	u := &s.resources
	u.bots.discardRevoked()
	if !a.centerCurrent(s, t) || s.pending != nil || s.foregroundBusy() {
		return
	}
	b := &u.bots
	if b.job != nil {
		if b.direct && b.reply != "" && !b.busy && b.job.teamPublishable(b.snapshot) {
			a.centerPostReply(s, t, b)
		}
		return
	}
	for len(u.replies) > 0 {
		job := u.replies[0]
		if job.source.Seq == 0 {
			return
		}
		u.replies[0] = nil
		u.replies = u.replies[1:]
		if !job.policyOK(u.ctx) || !job.grants.allows("post") || !sameCenterScope(t, job.reader.team) {
			continue
		}
		b.job, b.direct = job, true
		a.centerBotGenerate(s, t, job)
		return
	}
}

func (a *App) centerPostReply(s *centerState, t centerTeam, b *centerBots) {
	job := b.job
	if !a.centerCurrent(s, t) || !job.policyOK(s.resources.ctx) || !job.teamPublishable(b.snapshot) || s.foregroundBusy() || s.pending != nil {
		return
	}
	refs := centerRefBatch{{Kind: "message", Project: s.project, ID: strconv.FormatInt(job.source.Seq, 10)}}
	guard := job.publishGuard(s.resources.ctx, b.snapshot, centerRef{})
	q := centerCommand{Op: "send", Team: t.ID, Generation: t.Generation, Text: b.reply, Refs: &refs, DerivedFrom: job.source.Seq, Guard: &guard}
	if s.view.BotAuthors {
		author := job.bot
		author.Title = ""
		q.BotAuthor = &author
	} else {
		// Older Center binds derived replies to a mentioned Bot's owner, but
		// does not store a separate author field. Preserve its wire format.
		q.Text = "@" + job.bot.ID + " · " + b.reply
	}
	a.centerDo(s, q)
	b.close()
}

func (s *centerState) replyHandled(t centerTeam, m centerMessage, bot centerRef) bool {
	if j := s.resources.bots.job; j != nil && j.source.Seq == m.Seq && centerSameRef(j.bot, bot) {
		return true
	}
	for _, j := range s.resources.replies {
		if (j.source.Seq == m.Seq || j.source.ClientMessageID != "" && j.source.ClientMessageID == m.ClientMessageID) && centerSameRef(j.bot, bot) {
			return true
		}
	}
	for i := len(s.messages) - 1; i >= 0 && s.messages[i].Seq > m.Seq; i-- {
		reply := s.messages[i]
		if reply.DerivedFrom == m.Seq {
			if b := s.messageBot(t, reply); b != nil && centerSameRef(*b, bot) {
				return true
			}
		}
	}
	return false
}

func (s *centerState) messageBot(t centerTeam, m centerMessage) *centerRef {
	if m.DerivedFrom <= t.Start || m.DerivedFrom >= m.Seq || m.Retracted || m.UnavailableRefs != 0 {
		return nil
	}
	if m.BotAuthor != nil {
		return m.BotAuthor
	}
	// A human typing an @prefix is never a Bot. Infer legacy authors only
	// from a server-authorized derived reply to a single unambiguous mention.
	index := m.DerivedFrom - t.Start - 1
	if index >= int64(len(s.messages)) {
		return nil
	}
	source := s.messages[index]
	if source.Seq != m.DerivedFrom || source.Retracted || source.UnavailableRefs != 0 || source.DerivedFrom != 0 {
		return nil
	}
	var author *centerRef
	for i := range source.Refs {
		ref := &source.Refs[i]
		if ref.Kind != "bot" {
			continue
		}
		if author != nil || ref.Project != s.project || !centerBotSlug(ref.ID) || !clusterID(ref.Device) || !strings.HasPrefix(m.Text, "@"+ref.ID+" · ") {
			return nil
		}
		author = ref
	}
	return author
}

func (v centerControls) chatSender(a *App, t centerTeam, m centerMessage) botIMSender {
	b := v.s.messageBot(t, m)
	if b == nil {
		return botIMSender{key: m.Device, name: v.device(m.Device), self: m.Device == v.s.view.Device}
	}
	sender := botIMSender{key: "center-bot:" + b.Device + ":" + b.ID, slug: b.ID, name: "@" + b.ID, ran: centerL("refBotKind", "Bot")}
	if g := a.collab.clusters[v.s.project]; g != nil && g.online() && g.view.selfSeat() == b.Device && g.view.User == v.s.view.User {
		for i := range a.bots.bots {
			p := &a.bots.bots[i]
			if p.Slug == b.ID {
				sender.avatar, sender.color = p.Avatar, p.Color
				break
			}
		}
	}
	return sender
}

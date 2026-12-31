package app

import (
	"context"
	"strconv"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type centerBots struct {
	job      *centerBotRun
	busy     bool
	direct   bool
	cancel   context.CancelFunc
	err      string
	reply    string
	snapshot centerBotSnapshot
}

func (b *centerBots) close() {
	if b.cancel != nil {
		b.cancel()
	}
	*b = centerBots{}
}

func (a *App) centerBotActions(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam, source centerMessage) {
	if source.Retracted || source.UnavailableRefs != 0 || source.DerivedFrom != 0 || !s.connected || !s.view.Resources || s.resources.ctx == nil || len(source.Refs) == 0 {
		return
	}
	g := a.collab.clusters[s.project]
	if g == nil || !g.online() || g.policy == nil {
		return
	}
	r := a.centerReader(s, t)
	for i, ref := range source.Refs {
		if ref.Kind != "bot" || ref.Device != r.cluster.selfSeat() {
			continue
		}
		if s.replyHandled(t, source, ref) {
			continue
		}
		job := centerBotRun{reader: r, policy: g.policy, bot: ref, source: source, grants: s.botGrants(t, g.policy, ref.ID), away: func() bool { return swarmAway(a) }}
		if !job.policyOK(s.resources.ctx) {
			if !job.allowedInputs() && centerButton(c, p, "bot-restricted-"+strconv.Itoa(i), centerL("accessBlocked", "Review permissions for @{{bot}}", "bot", ref.ID), btnGhost, false) && a.centerCurrent(s, t) {
				s.closeTeamManagement()
				s.resources.detail = nil
				s.resources.bindings, s.resources.section = true, "access"
			}
			continue
		}
		if centerButton(c, p, "bot-action-"+strconv.Itoa(i), centerL("botOpen", "Ask @{{bot}} to reply", "bot", ref.ID), btnGhost, s.resources.bots.job != nil) && a.centerCurrent(s, t) {
			b := &s.resources.bots
			b.close()
			b.job = &job
		}
	}
}

func (a *App) centerBotGenerate(s *centerState, t centerTeam, job *centerBotRun) {
	b := &s.resources.bots
	if b.job != job || b.busy || !a.centerCurrent(s, t) || !job.policyOK(s.resources.ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(s.resources.ctx, 75*time.Second)
	b.cancel, b.err, b.busy = cancel, "", true
	stop := context.AfterFunc(job.policy.ctx, cancel)
	go func() {
		defer cancel()
		defer stop()
		text, snapshot, err := job.generate(ctx)
		ok := err == nil && ctx.Err() == nil
		a.update(func() {
			if b.job != job {
				return
			}
			if !a.centerCurrent(s, t) || !job.policyOK(s.resources.ctx) {
				b.close()
				return
			}
			b.cancel, b.busy = nil, false
			if !ok {
				b.direct = false
				b.err = centerL("botFailed", "No draft was returned. Check the Bot, model budget and current access, then try again.")
				return
			}
			b.reply, b.snapshot = text, snapshot
			if b.direct && job.teamPublishable(snapshot) {
				a.centerNextReply(s, t)
			} else {
				b.direct = false
			}
		})
	}()
}

func (a *App) centerBotPreviewReview(s *centerState, t centerTeam, job *centerBotRun, target centerRef) {
	b := &s.resources.bots
	if b.job != job || b.busy || b.reply == "" || !a.centerCurrent(s, t) {
		return
	}
	scope := s.resources.ctx
	guard := job.publishGuard(scope, b.snapshot, target)
	ctx, cancel := context.WithTimeout(scope, 18*time.Second)
	b.cancel, b.err, b.busy = cancel, "", true
	go func() {
		defer cancel()
		err := guard(ctx)
		a.update(func() {
			if b.job != job {
				return
			}
			if !a.centerCurrent(s, t) || !job.policyOK(scope) {
				b.close()
				return
			}
			b.cancel, b.busy = nil, false
			if err != nil {
				b.err = centerUnavailable()
				return
			}
			a.centerReviewDraft(s, t, target, b.reply, guard)
		})
	}()
}

func (a *App) centerBotPanel(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam) {
	b := &s.resources.bots
	job := b.job
	if job == nil || !a.centerCurrent(s, t) || !job.policyOK(s.resources.ctx) {
		return
	}
	if b.direct {
		centerHint(c, p, centerL("botSpeaking", "@{{bot}} is replying…", "bot", job.bot.ID))
		return
	}
	ui.Column(c.Key("team-bot")).FillWidth().Shrink(0).Gap(6).Padding(10, 12).Border(1, p.Border).Radius(8).Children(func() {
		centerHeading(c, p, centerL("botTitle", "Project Bot @{{bot}} · message #{{seq}}", "bot", job.bot.ID, "seq", strconv.FormatInt(job.source.Seq, 10)))
		if b.err != "" {
			centerHint(c, p, b.err)
		}
		switch {
		case b.busy:
			if b.reply == "" {
				centerHint(c, p, centerL("botWorking", "Checking access and drafting…"))
			} else {
				centerHint(c, p, centerL("refLoading", "Checking access…"))
			}
		case b.reply == "":
			policy := job.policy.policy
			if !job.localModel() {
				centerHint(c, p, centerL("remoteNotice", "This provider is off-device. Only references approved for external AI use can be sent."))
			}
			centerHint(c, p, centerL("botInferHelp", "Send this message and permitted reference excerpts to {{model}} at {{endpoint}}. No private chat history or tools. Limit: {{tokens}} output tokens.",
				"model", policy.Model, "endpoint", policy.Endpoint, "tokens", strconv.Itoa(min(policy.MaxOutput, centerBotOutput))))
			refs := job.inputRefs()
			if len(refs) > 0 {
				ui.Scroll(c.Key("bot-inputs")).FillWidth().MaxHeight(112).Children(func() {
					for _, ref := range refs {
						centerHint(c, p, a.roomProjectName(ref.Project)+" · "+centerRefName(ref))
					}
				})
			}
		default:
			centerHint(c, p, centerL("botPrivate", "Private draft. Review the text before sharing it."))
			ui.Scroll(c.Key("bot-draft")).FillWidth().MaxHeight(170).Children(func() {
				ui.Text(c, b.reply).Wrap().FillWidth().TextColor(p.Foreground)
			})
			if job.teamPublishable(b.snapshot) {
				centerHint(c, p, centerL("botAudience", "Posting shares this draft with team “{{team}}” ({{count}} current seats) and anyone later granted access to its history.", "team", b.snapshot.team, "count", strconv.Itoa(len(b.snapshot.audience))))
			} else {
				centerHint(c, p, centerL("botPrivateScope", "This draft refers to material outside the whole team's scope and can't be posted to team chat."))
			}
			for i, target := range job.source.Refs {
				if !job.reviewable(b.snapshot, target) {
					continue
				}
				if centerButton(c, p, "bot-review-"+strconv.Itoa(i), centerL("botReview", "Preview posting to {{target}}", "target", centerRefName(target)), btnGhost, s.foregroundBusy() || s.pending != nil) {
					a.centerBotPreviewReview(s, t, job, target)
				}
			}
		}
		ui.Row(c.Key("bot-buttons")).FillWidth().Wrap().Gap(6).Children(func() {
			if centerButton(c, p, "bot-close", centerL("botClose", "Discard draft"), btnGhost, false) {
				b.close()
				a.centerNextReply(s, t)
				return
			}
			if b.reply == "" && !b.busy {
				if job.grants.allows("post") && centerButton(c, p, "bot-reply", centerL("botReplyNow", "Approve call and reply as @{{bot}}", "bot", job.bot.ID), btnPrimary, false) {
					b.direct = true
					job.remoteApproved = !job.localModel()
					a.centerBotGenerate(s, t, job)
					return
				}
				label := centerL("botGenerate", "Allow this local model call")
				if !job.localModel() {
					label = centerL("remoteConsent", "Allow this remote call")
				}
				if centerButton(c, p, "bot-confirm", label, btnOutline, false) {
					job.remoteApproved = !job.localModel()
					a.centerBotGenerate(s, t, job)
				}
				return
			}
			if b.reply != "" && !b.busy && job.teamPublishable(b.snapshot) &&
				centerButton(c, p, "bot-publish", centerL("botPublish", "Confirm and post to team"), btnOutline, s.foregroundBusy() || s.pending != nil) {
				a.centerPostReply(s, t, b)
			}
		})
	})
}

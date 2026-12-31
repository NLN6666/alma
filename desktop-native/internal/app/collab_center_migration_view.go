package app

import (
	"strconv"

	"github.com/egoist/mygo/ui"
)

func centerLegacyKind(kind string) string {
	switch kind {
	case "team":
		return centerL("migrationKindTeam", "Hosted Team")
	case "p11":
		return centerL("migrationKindP11", "Project Bot room")
	default:
		return centerL("migrationKindUnknown", "Older channel")
	}
}

func (v centerControls) migrations() {
	c, p, s := v.c, v.p, v.s
	ui.Row(c.Key("migration-head")).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, centerL("migrationTitle", "Move an older channel")).Grow(1).MinWidth(128).FontSize(15).FontWeight(600).TextColor(p.Foreground).Wrap()
		if mgBtn(c.Key("scan"), p, btnOpt{V: btnOutline, Sm: true, Icon: cpIcFolderOpen, Label: centerL("migrationScan", "Find my older channels"), Disabled: !s.connected || s.foregroundBusy() || s.pending != nil}).Clicked() {
			s.ui.confirm = ""
			v.do(centerCommand{Op: "scanMigration"})
		}
	})
	d6Xs(c, p, centerL("migrationHelp", "The original organizer can move a shared channel into this project. Each original member must approve in the old channel and on the selected new device. Only shared text history is imported, not private chats or media.")).Wrap().FillWidth()
	if !s.connected {
		centerHint(c, p, centerL("migrationOffline", "Reconnect to review or change migration requests."))
		return
	}
	if s.migration.Notice != "" {
		centerHint(c, p, s.migration.Notice)
	}
	first := true
	for _, request := range s.view.Migrations {
		if v.migrationMySeat(request) == nil {
			continue
		}
		label := centerLegacyKind(request.Kind) + " · " + request.Title + " · " + cpShortID(request.ID)
		if first {
			centerDivider(c, p, "requests")
			centerHeading(c, p, centerL("requests", "Migration requests"))
			first = false
		}
		if v.option("migration-open-"+request.ID, cpIcInbox, label, request.Title, centerLegacyKind(request.Kind)+" · "+cpShortID(request.ID), s.ui.migrationRequest == request.ID, false) {
			if s.ui.migrationRequest == request.ID {
				s.ui.migrationRequest = ""
			} else {
				s.ui.migrationRequest = request.ID
			}
			s.ui.confirm = ""
		}
		if s.ui.migrationRequest == request.ID {
			v.migrationRequest(request)
		}
	}
	draft := &s.migration
	if len(draft.Sources) > 0 {
		centerDivider(c, p, "sources")
		centerHeading(c, p, centerL("sourceChannels", "Source channels"))
	}
	for _, source := range draft.Sources {
		if v.option("migration-source-"+source.Kind+"-"+source.Source, cpIcFolder, centerLegacyKind(source.Kind)+" · "+source.Title, source.Title, centerLegacyKind(source.Kind)+" · "+cpShortID(source.Source), source.Source == draft.Selected, s.foregroundBusy() || s.pending != nil) {
			if draft.Selected != source.Source {
				draft.Selected = source.Source
				draft.Mapping = make(map[string]string, len(source.Seats))
				s.ui.migrationSeat, s.ui.confirm = "", ""
			}
		}
	}
	for _, source := range draft.Sources {
		if source.Source == draft.Selected {
			v.migrationMapping(source)
			break
		}
	}
}

func (v centerControls) migrationDevice(id string) string {
	if d := v.devices[id]; d.Name != "" {
		return d.Name + " · " + id
	}
	return id
}

func (v centerControls) migrationMapping(source centerLegacySource) {
	c, p, s := v.c, v.p, v.s
	draft := &s.migration
	centerDivider(c, p, "migration-source-divider")
	centerHeading(c, p, centerL("mapping", "Match members to devices"))
	centerHint(c, p, centerL("migrationSource", "Old channel: {{kind}} · {{id}}", "kind", centerLegacyKind(source.Kind), "id", source.Source))
	centerHint(c, p, centerL("migrationMembersHelp", "Match every original member to a different device. Confirm account and device IDs with the member; matching display names do not verify identity. Later invitations cannot include the imported history."))
	if len(source.Seats) == 0 {
		centerHint(c, p, centerL("migrationUnavailableSeats", "Could not verify the original member list. Find the channel again before starting."))
		return
	}
	if draft.Mapping == nil {
		draft.Mapping = make(map[string]string, len(source.Seats))
	}
	draft.Mapping[source.Seats[0].ID] = s.view.Device
	valid := source.Kind != "p11" || source.Seats[0].User != "" && source.Seats[0].User == s.view.User
	// Track assignments once. Excluding the current target from the chooser
	// also prevents two original seats from selecting the same new device.
	assigned := make(map[string]string, len(source.Seats))
	for _, seat := range source.Seats {
		if id := draft.Mapping[seat.ID]; id != "" {
			if _, duplicate := assigned[id]; duplicate {
				valid = false
			}
			assigned[id] = seat.ID
		}
	}
	for i, seat := range source.Seats {
		if i > 0 {
			centerDivider(c, p, "seat-divider-"+seat.ID)
		}
		ui.Column(c.Key("legacy-seat-" + seat.ID)).FillWidth().MinWidth(0).Gap(5).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(8).Children(func() {
				ui.Icon(c, cpIcCircleUser).Size(17, 17).TextColor(p.MutedForeground)
				title := seat.Name
				if title == "" {
					title = cpShortID(seat.ID)
				}
				ui.Text(c, title).FontWeight(600).FontSize(14).TextColor(p.Foreground).Grow(1).MinWidth(90).Wrap()
				if i > 0 && v.button("migration-assign", centerL("migrationAssign", "Choose target device")+" · "+cpShortID(seat.ID), btnOutline, false) {
					if s.ui.migrationSeat == seat.ID {
						s.ui.migrationSeat = ""
					} else {
						s.ui.migrationSeat = seat.ID
					}
					s.ui.confirm = ""
				}
			})
			d6Xs(c, p, centerL("migrationSeat", "Original member ID: {{id}}", "id", seat.ID)).Wrap().Selectable()
			if source.Kind == "p11" && seat.User != "" {
				centerHint(c, p, centerL("migrationOriginalAccount", "Original CollabPanel account: {{id}}", "id", seat.User))
			}
			device := draft.Mapping[seat.ID]
			if i == 0 {
				centerHint(c, p, centerL("migrationOrganizer", "Organizer → this device: {{device}}", "device", v.migrationDevice(s.view.Device)))
				return
			}
			if !centerMigrationEligible(source.Kind, seat, v.devices[device]) {
				valid = false
				centerHint(c, p, centerL("migrationUnassigned", "No eligible device selected."))
			} else {
				centerHint(c, p, centerL("migrationDevice", "Selected device: {{device}}", "device", v.migrationDevice(device)))
			}
			v.migrationDevicePicker(source.Kind, seat, assigned)
		})
	}
	if !valid {
		centerHint(c, p, centerL("migrationMappingRequired", "Select one eligible device for every original member to request migration."))
		return
	}
	detail := centerL("migrationRequestHelp", "This requests approval from the mapped members. It does not publish the history or import the channel yet.")
	if source.Kind == "team" {
		detail = centerL("migrationRequestTeamHelp", "This publicly posts a migration request in the old Team channel named above. It does not import any history yet.")
		centerHint(c, p, centerL("migrationTopics", "Turn off topic-triggered replies for the original team before posting migration confirmations."))
	}
	v.confirm("migration-start-"+source.Kind+"-"+source.Source,
		centerL("migrationRequest", "Request migration"),
		detail,
		centerCommand{Op: "migrate", Migration: &centerMigration{Kind: source.Kind, Source: source.Source}})
}

func centerMigrationEligible(kind string, seat centerLegacySeat, device centerDevice) bool {
	return device.Device != "" && (kind != "p11" || (seat.User != "" && device.User == seat.User))
}

func (v centerControls) migrationDevicePicker(kind string, legacy centerLegacySeat, assigned map[string]string) {
	c, p, s := v.c, v.p, v.s
	seat := legacy.ID
	mapping := s.migration.Mapping
	if s.ui.migrationSeat != seat {
		return
	}
	if mapping[seat] != "" && v.button("migration-unassign", centerL("migrationUnassign", "Clear device assignment"), btnGhost, false) {
		delete(mapping, seat)
		s.ui.migrationSeat, s.ui.confirm = "", ""
		return
	}
	offered := false
	for _, d := range s.view.Devices {
		if d.Device == s.view.Device || (assigned[d.Device] != "" && assigned[d.Device] != seat) || !centerMigrationEligible(kind, legacy, d) {
			continue
		}
		offered = true
		if v.option("migration-option-"+d.Device, cpIcMonitor, centerL("migrationUseDevice", "Use device {{id}}", "id", cpShortID(d.Device)), v.migrationDevice(d.Device), centerL("account", "Account {{id}}", "id", d.User), mapping[seat] == d.Device, s.foregroundBusy() || s.pending != nil || !s.connected) {
			mapping[seat] = d.Device
			s.ui.migrationSeat, s.ui.confirm = "", ""
		}
	}
	if !offered {
		centerHint(c, p, centerL("migrationNoDevices", "No other eligible devices are available in this project."))
	}
}

func (v centerControls) migrationMySeat(request centerMigrationView) *centerLegacySeat {
	for i := range request.Seats {
		if request.Seats[i].Device == v.s.view.Device {
			return &request.Seats[i]
		}
	}
	return nil
}

func (v centerControls) migrationRequest(request centerMigrationView) {
	c, p, s := v.c, v.p, v.s
	self := v.migrationMySeat(request)
	if self == nil {
		return
	}
	ui.Column(c.Key("migration-request-"+request.ID)).FillWidth().MinWidth(0).Gap(9).Padding(0, 8).Children(func() {
		centerHint(c, p, centerL("migrationSource", "Old channel: {{kind}} · {{id}}", "kind", centerLegacyKind(request.Kind), "id", request.Source))
		centerHint(c, p, centerL("migrationTarget", "Your target device: {{device}} · Original member ID: {{seat}}", "device", v.migrationDevice(self.Device), "seat", self.ID))
		if request.Team != "" {
			centerHint(c, p, centerL("migrationDone", "Team history imported."))
			if team, ok := s.view.team(request.Team); ok && v.button("migration-open-import", centerL("migrationOpen", "Open imported team"), btnPrimary, false) {
				s.ui.tab, s.ui.confirm = "teams", ""
				v.do(centerCommand{Op: "select", Team: team.ID})
			}
			return
		}
		if request.Status != "pending" {
			label := centerL("migrationClosed", "This migration request is no longer pending.")
			switch request.Status {
			case "declined":
				label = centerL("migrationDeclined", "A member declined this migration request.")
			case "cancelled":
				label = centerL("migrationCancelled", "The organizer cancelled this migration request.")
			case "expired":
				label = centerL("migrationExpired", "This migration request expired.")
			}
			centerHint(c, p, label)
			return
		}
		centerHint(c, p, centerL("migrationExpires", "Request ends {{at}}.", "at", centerTime(request.Until)))
		if !request.Until.After(s.view.Now) {
			centerHint(c, p, centerL("migrationExpired", "This migration request expired."))
			return
		}
		confirmed := 0
		for _, seat := range request.Seats {
			if seat.Confirmed {
				confirmed++
			}
		}
		ui.Column(c.Key("progress")).FillWidth().Gap(7).Padding(6, 0).Children(func() {
			d6Sm(c, p, centerL("migrationProgress", "Confirmed devices: {{confirmed}} of {{total}}.", "confirmed", confirmed, "total", len(request.Seats))).Wrap()
			ui.Box(c).FillWidth().Height(4).Background(p.Muted).Radius(2).Children(func() {
				if confirmed > 0 {
					ui.Box(c).WidthPercent(100 * float32(confirmed) / float32(len(request.Seats))).Height(4).Radius(2).Background(cvCrewGreen(p))
				}
			})
		})
		if self.Confirmed {
			centerHint(c, p, centerL("migrationConfirmed", "This device has confirmed the move."))
		} else {
			v.migrationConsent(request)
		}
		v.actions("migration-decision", func() {
			if request.Owner == self.Device {
				if request.Kind == "team" && confirmed < len(request.Seats) {
					centerHint(c, p, centerL("migrationTopics", "Turn off topic-triggered replies for the original team before posting migration confirmations."))
					v.confirm("migration-announce-"+request.ID,
						centerL("migrationAnnounce", "Retry old channel announcement"),
						centerL("migrationAnnounceHelp", "This publicly posts the migration announcement in the old Team channel named above."),
						centerCommand{Op: "announceMigration", Invite: request.ID})
				}
				if confirmed == len(request.Seats) {
					v.confirm("migration-finish-"+request.ID,
						centerL("migrationFinish", "Import shared history"),
						centerL("migrationFinishHelp", "Import the confirmed shared-channel snapshot into a new project team. The old channel stays separate."),
						centerCommand{Op: "finishMigration", Invite: request.ID})
				}
				v.confirm("migration-cancel-"+request.ID,
					centerL("migrationCancel", "Cancel migration request"),
					centerL("migrationCancelHelp", "Stop this request for all mapped devices. No history from this request will be imported."),
					centerCommand{Op: "cancelMigration", Invite: request.ID})
			} else {
				v.confirm("migration-decline-"+request.ID,
					centerL("migrationDecline", "Decline migration"),
					centerL("migrationDeclineHelp", "Declining stops this request. The organizer cannot import the history without all original members."),
					centerCommand{Op: "declineMigration", Invite: request.ID})
			}
		})
	})
}

func (v centerControls) migrationConsent(request centerMigrationView) {
	proved := v.s.migration.Proved[request.ID]
	step := 1
	if proved {
		step = 2
	}
	ui.Row(v.c.Key("approval-steps")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		for i, label := range []string{centerL("migrationProve", "Approve in old channel"), centerL("migrationConfirm", "Confirm on this device")} {
			if i > 0 {
				ui.Icon(v.c, cpIcArrowRight).Size(14, 14).TextColor(v.p.MutedForeground)
			}
			fg := v.p.MutedForeground
			if i+1 == step {
				fg = v.p.Foreground
			}
			ui.Text(v.c, strconv.Itoa(i+1)+"  "+label).Grow(1).MinWidth(0).Wrap().FontWeight(550).FontSize(13).TextColor(fg)
		}
	})
	if proved {
		centerHint(v.c, v.p, centerL("migrationProofSent", "Confirmed in the original channel. Now confirm on this device."))
	} else {
		centerHint(v.c, v.p, centerL("migrationProofHelp", "First approve in the old channel named above. Then confirm here on this device. Do not approve a different channel or device."))
		if request.Kind == "team" {
			centerHint(v.c, v.p, centerL("migrationTopics", "Turn off topic-triggered replies for the original team before posting migration confirmations."))
		}
	}
	v.actions("migration-steps", func() {
		if !proved {
			q := centerCommand{Op: "proveMigration", Invite: request.ID}
			label := centerL("migrationProve", "Approve in old channel")
			if request.Kind == "team" {
				v.confirm("migration-prove-"+request.ID, label,
					centerL("migrationPublicProof", "This publicly posts your approval in the old Team channel named above for the target device shown here."),
					q)
			} else if v.button("migration-prove", label, btnOutline, false) {
				v.do(q)
			}
		}
		if v.button("migration-confirm-device", centerL("migrationConfirm", "Confirm on this device"), btnPrimary, !proved) {
			v.do(centerCommand{Op: "confirmMigration", Invite: request.ID})
		}
	})
}

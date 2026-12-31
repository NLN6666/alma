//go:build !js

package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/i18n"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

type centerMigrationTester struct {
	t        *testing.T
	view     *ui.Tester
	commands []centerCommand
}

func newCenterMigrationTester(t *testing.T, s *centerState) *centerMigrationTester {
	t.Helper()
	lang := i18n.Language()
	i18n.SetLanguage("en")
	t.Cleanup(func() { i18n.SetLanguage(lang) })
	m := &centerMigrationTester{t: t}
	p := theme.Light()
	m.view = ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Background(p.Background).Padding(12).Children(func() {
			renderCenter(c, p, s, "Morgan · https://panel.test · morgan", "No verified Gitea account.", nil, func(q centerCommand) {
				m.commands = append(m.commands, q)
			})
		})
	}, 900, 1040)
	m.click("Migration")
	return m
}

func (m *centerMigrationTester) frame() {
	m.view.Frame()
	m.view.Frame()
}

func (m *centerMigrationTester) click(label string) {
	m.t.Helper()
	m.frame()
	if err := m.view.Click(label); err != nil {
		m.t.Fatalf("%v: %v", err, m.view.Texts())
	}
	m.frame()
}

func (m *centerMigrationTester) assertVisible(label string, want bool) {
	m.t.Helper()
	m.frame()
	if _, found := m.view.Find(label); found != want {
		m.t.Fatalf("want %q visible=%t: %v", label, want, m.view.Texts())
	}
}

func (m *centerMigrationTester) take(op, id string) centerCommand {
	m.t.Helper()
	if len(m.commands) != 1 || m.commands[0].Op != op || m.commands[0].Invite != id {
		m.t.Fatalf("want %s (%s), got %v", op, id, m.commands)
	}
	q := m.commands[0]
	m.commands = m.commands[:0]
	return q
}

func (m *centerMigrationTester) quiet() {
	m.t.Helper()
	if len(m.commands) != 0 {
		m.t.Fatalf("unexpected command: %v", m.commands)
	}
}

func TestCollabCenterMigrationMappingMyGo(t *testing.T) {
	s := &centerState{project: "project", connected: true, bound: true, view: centerView{
		User: "morgan", Device: "desk",
		Devices: []centerDevice{
			{Device: "desk", User: "morgan", Name: "Desk"},
			{Device: "phone", User: "riley", Name: "Same name"},
			{Device: "tablet", User: "casey", Name: "Same name"},
		},
	}}
	m := newCenterMigrationTester(t, s)
	m.click("Find my older channels")
	m.take("scanMigration", "")
	s.migration.Sources = []centerLegacySource{{Kind: "team", Source: "old-channel", Title: "Release notes", Seats: []centerLegacySeat{
		{ID: "old-organizer", Name: "Morgan"}, {ID: "old-riley", Name: "Same name"}, {ID: "old-casey", Name: "Same name"},
	}}}
	m.click("Hosted Team · Release notes")
	m.assertVisible("Old channel: Hosted Team · old-channel", true)
	m.assertVisible("Request migration", false)
	openPicker := func(id string) {
		m.click("Choose target device · " + cpShortID(id))
	}
	openPicker("old-riley")
	m.click("Use device phone")
	m.assertVisible("Request migration", false)
	openPicker("old-casey")
	m.assertVisible("Use device phone", false)
	m.click("Use device tablet")
	m.assertVisible("Selected device: Same name · tablet", true)
	// With every device assigned, release one first to swap the two targets.
	openPicker("old-riley")
	m.assertVisible("Use device tablet", false)
	m.click("Clear device assignment")
	m.assertVisible("Request migration", false)
	openPicker("old-casey")
	m.click("Use device phone")
	openPicker("old-riley")
	m.click("Use device tablet")
	m.view.SetRendering(true)
	m.frame()
	m.view.Advance(time.Second)
	m.frame()
	overviewShot(t, m.view, "center-migration-mapping")
	m.view.SetRendering(false)
	m.click("Request migration")
	m.quiet()
	m.assertVisible("This publicly posts a migration request in the old Team channel named above. It does not import any history yet.", true)
	m.click("Confirm")
	q := m.take("migrate", "")
	if q.Migration == nil || q.Migration.Source != "old-channel" || q.Migration.Kind != "team" ||
		s.migration.Mapping["old-organizer"] != "desk" || s.migration.Mapping["old-riley"] != "tablet" || s.migration.Mapping["old-casey"] != "phone" {
		t.Fatal("migration did not retain exact channel and device IDs")
	}
	s.migration.Sources = append(s.migration.Sources, centerLegacySource{
		Kind: "p11", Source: "old-room", Title: "Release notes",
		Seats: []centerLegacySeat{
			{ID: "old-organizer-p11", User: "morgan", Name: "Morgan"},
			{ID: "old-riley-p11", User: "riley", Name: "Same name"},
		},
	})
	m.click("Project Bot room · Release notes")
	m.assertVisible("Original CollabPanel account: riley", true)
	m.click("Choose target device · " + cpShortID("old-riley-p11"))
	m.assertVisible("Use device tablet", false)
	m.click("Use device phone")
	m.assertVisible("Request migration", true)
	s.view.Devices[1].User = "different-account"
	m.assertVisible("Request migration", false)
}

func TestCollabCenterMigrationConsentMyGo(t *testing.T) {
	now := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		desc, kind, caption string
		owner               bool
	}{
		{"Team member", "team", "Hosted Team", false},
		{"Team organizer", "team", "Hosted Team", true},
		{"P11 member", "p11", "Project Bot room", false},
		{"P11 organizer", "p11", "Project Bot room", true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			s := &centerState{project: "project", connected: true, bound: true, view: centerView{
				Now: now, Device: "desk",
				Devices: []centerDevice{{Device: "desk", User: "morgan", Name: "Desk"}},
			}}
			owner := "other-desk"
			if tc.owner {
				owner = "desk"
			}
			alreadyConfirmed := tc.kind == "team" && tc.owner
			s.view.Migrations = []centerMigrationView{{
				ID: "request", Kind: tc.kind, Source: "legacy-123", Title: "Release notes", Owner: owner,
				Status: "pending", Until: now.Add(time.Hour),
				Seats: []centerLegacySeat{{ID: "morgan-old", Device: "desk", Confirmed: alreadyConfirmed}, {ID: "other-old", Device: "other-desk"}},
			}, {
				ID: "foreign", Kind: tc.kind, Source: "legacy-other", Title: "Other device", Owner: "other-desk",
				Status: "pending", Until: now.Add(time.Hour),
				Seats: []centerLegacySeat{{ID: "morgan-other", Device: "other-desk"}},
			}}
			m := newCenterMigrationTester(t, s)
			m.assertVisible(tc.caption+" · Other device · foreign", false)
			m.click(tc.caption + " · Release notes · request")
			m.assertVisible("Old channel: "+tc.caption+" · legacy-123", true)
			m.assertVisible("Your target device: Desk · desk · Original member ID: morgan-old", true)
			m.assertVisible("Import shared history", false)
			if alreadyConfirmed {
				m.assertVisible("Approve in old channel", false)
				m.click("Retry old channel announcement")
				m.quiet()
				m.click("Confirm")
				m.take("announceMigration", "request")
			} else {
				m.click("Confirm on this device")
				m.quiet()
				m.click("Approve in old channel")
				publicProof := "This publicly posts your approval in the old Team channel named above for the target device shown here."
				m.assertVisible(publicProof, tc.kind == "team")
				if tc.kind == "team" {
					m.quiet()
					m.click("Confirm")
				}
				m.take("proveMigration", "request")
				// Clicking the old-channel action alone does not establish proof.
				m.click("Confirm on this device")
				m.quiet()
				s.migration.Proved = map[string]bool{"request": true}
				m.click("Confirm on this device")
				m.take("confirmMigration", "request")
				m.assertVisible("This device has confirmed the move.", false)
				s.view.Migrations[0].Seats[0].Confirmed = true
			}
			m.assertVisible("This device has confirmed the move.", true)
			m.assertVisible("Import shared history", false)
			s.view.Migrations[0].Seats[1].Confirmed = true
			m.assertVisible("Import shared history", tc.owner)
			if tc.owner {
				m.click("Import shared history")
				m.quiet()
				m.click("Confirm")
				m.take("finishMigration", "request")
			} else {
				m.click("Decline migration")
				m.quiet()
				m.click("Confirm")
				m.take("declineMigration", "request")
			}
		})
	}
}

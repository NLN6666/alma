package app

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

var centerPickerKinds = [...]string{"project", "node", "file", "knowledge", "pr", "issue", "commit", "code", "folder", "lines", "message", "mention", "member", "bot", "link"}
var centerPickerProviders = [...]string{"", "gitea", "github"}

func centerPickerProviderName(provider string) string {
	switch provider {
	case "gitea":
		return "Gitea"
	case "github":
		return "GitHub"
	default:
		return centerL("pickerProviderAuto", "Default repository")
	}
}

func centerPickerKindName(kind string) string {
	switch kind {
	case "project":
		return centerL("pickerProject", "Projects")
	case "node":
		return centerL("pickerTasks", "Tasks")
	case "file":
		return centerL("pickerFiles", "Project files")
	case "knowledge":
		return centerL("pickerKnowledge", "Project knowledge")
	case "pr":
		return centerL("pickerPRs", "Pull requests")
	case "issue":
		return centerL("pickerIssues", "Issues")
	case "commit":
		return centerL("pickerCommits", "Commits")
	case "code":
		return centerL("pickerCode", "Code files")
	case "folder":
		return centerL("pickerFolders", "Repository folders")
	case "lines":
		return centerL("pickerLines", "Code lines")
	case "message":
		return centerL("pickerMessages", "Team messages")
	case "member":
		return centerL("pickerMembers", "Members")
	case "bot":
		return centerL("pickerBots", "Bots")
	case "everyone":
		return centerL("pickerEveryone", "Everyone")
	case "mention":
		return centerL("pickerMentions", "Members and Bots")
	case "link":
		return centerL("pickerGitLink", "Git link")
	default:
		return centerL("pickerTitle", "Add a reference")
	}
}

func centerPickerQueryLabel(kind string) string {
	switch kind {
	case "link":
		return centerL("pickerLinkInput", "Paste a Git link from a linked repository")
	case "code", "folder":
		return centerL("pickerPath", "Repository path, or SHA:path")
	case "lines":
		return centerL("pickerLinesInput", "Path and line range, e.g. src/main.go#L12-L20")
	case "pr", "issue":
		return centerL("pickerNumberInput", "Search by title or number")
	case "commit":
		return centerL("pickerCommitInput", "Search by title or commit SHA")
	case "mention", "member", "bot":
		return centerL("pickerMentionInput", "Search by name")
	default:
		return centerL("pickerSearch", "Search references")
	}
}

func centerPickerTitle(ref centerRef) string {
	if ref.Title != "" {
		return ref.Title
	}
	if ref.Path != "" {
		return ref.Path
	}
	switch ref.Kind {
	case "pr", "issue", "commit", "message":
		if ref.ID != "" {
			return ref.ID
		}
	}
	return centerPickerKindName(ref.Kind)
}

func centerPickerInput(c *ui.Context, p *theme.Palette, value *string, label string) ui.Element {
	field := ui.TextInputBase(c, value).Label(label).Height(30).Padding(0, 9).Grow(1).MinWidth(0)
	return cvField(field, p, label)
}

func centerPickerSelect(c *ui.Context, p *theme.Palette, value *string, choices []string, label string, name func(string) string) bool {
	sel := ui.SelectBase(c, value)
	sel.Trigger.Label(label).Grow(1).MinWidth(0).Height(30).Padding(0, 9).Radius(6).Border(1, p.Border).
		AlignItems(ui.Center).Gap(6).Children(func() {
		ui.Text(c, name(*value)).FontSize(textSm).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…").TextColor(p.Foreground)
		centerChevron(c, p, true)
	})
	sel.Popup(func(panel ui.Element) {
		panel.Padding(4).Background(p.Popover).Border(1, p.Border).Radius(8)
		ui.Scroll(c.Key("options")).MaxHeight(240).FillWidth().Children(func() {
			for _, choice := range choices {
				label := name(choice)
				item := sel.Item(choice).Label(label).Radius(5).Padding(5, 9).FillWidth()
				if item.Highlighted() || choice == *value {
					item.Background(p.Muted)
				}
				item.Children(func() { ui.Text(c, label).FontSize(textSm).TextColor(p.Foreground).MaxLines(1).Ellipsis("…") })
			}
		})
	})
	return sel.Trigger.Changed()
}

func (a *App) centerPickerUI(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam) {
	picker := &s.resources.picker
	if !picker.open || picker.quick.token != "" || !s.view.Resources || !a.centerCurrent(s, t) {
		return
	}
	if !t.bound(s.project, picker.project) {
		a.centerOpenPicker(s, t, picker.kind, "")
	}
	c = c.Key("ref-picker")
	ui.Column(c).FillWidth().Shrink(0).Gap(6).Padding(8, 10).Radius(9).Border(1, p.Border).Children(func() {
		ui.Row(c.Key("head")).FillWidth().AlignItems(ui.Center).Gap(7).Children(func() {
			ui.Text(c, centerL("pickerTitle", "Add a reference")).Grow(1).MinWidth(0).FontWeight(600).FontSize(textSm).TextColor(p.Foreground)
			if centerButton(c, p, "close", centerL("pickerClose", "Close picker"), btnGhost, false) {
				picker.close()
			}
		})
		if !picker.open {
			return
		}
		ui.Row(c.Key("filters")).FillWidth().Gap(6).Children(func() {
			wasKind := picker.kind
			if centerPickerSelect(c.Key("kind"), p, &picker.kind, centerPickerKinds[:], centerL("pickerType", "Reference type"), centerPickerKindName) {
				picker.automatic = false
				if centerPickerHomeKind(picker.kind) {
					picker.project = s.project
				} else if centerPickerHomeKind(wasKind) {
					picker.project = t.defaultProject(s.project)
				}
				if !centerPickerRepoKind(picker.kind) {
					picker.provider = ""
				}
				picker.resetResults()
				picker.query = ""
				a.centerPickerSearch(s, t, 0)
			}
			if !centerPickerHomeKind(picker.kind) {
				projects, defaultProject := t.projects(s.project), t.defaultProject(s.project)
				name := func(id string) string {
					label := a.collabProjectTitleByID(id)
					if label == "" {
						for i, project := range projects {
							if project == id {
								label = centerL("pickerUnnamedProject", "Project {{number}}", "number", strconv.Itoa(i+1))
								break
							}
						}
					}
					if id == defaultProject {
						return centerL("pickerDefault", "{{name}} (default)", "name", label)
					}
					return label
				}
				if centerPickerSelect(c.Key("project"), p, &picker.project, projects, centerL("pickerProjectFilter", "Reference project"), name) {
					picker.automatic = false
					picker.provider = ""
					picker.resetResults()
					if picker.kind != "link" {
						picker.query = ""
					}
					a.centerPickerSearch(s, t, 0)
				}
			}
			if centerPickerRepoKind(picker.kind) && centerPickerSelect(c.Key("provider"), p, &picker.provider, centerPickerProviders[:], centerL("pickerProvider", "Repository provider"), centerPickerProviderName) {
				picker.resetResults()
				a.centerPickerSearch(s, t, 0)
			}
		})
		if picker.rangeFile.Kind != "" {
			a.centerPickerRangeUI(c, p, s, t)
			return
		}
		if picker.parent.Kind != "" {
			ui.Row(c.Key("parent")).AlignItems(ui.Center).Gap(6).FillWidth().Children(func() {
				title := centerPickerTitle(picker.parent)
				ui.Text(c, title).FontSize(textSm).TextColor(p.Foreground).Grow(1).MinWidth(0).MaxLines(1).Ellipsis("…")
				add := centerL("pickerAddParent", "Add this item")
				if centerButton(c, p, "add-parent", add, btnGhost, picker.wanted != nil) {
					a.centerPickerResolve(s, t, picker.parent, false)
				}
				if centerButton(c, p, "parent-back", centerL("pickerBack", "Back to catalog"), btnGhost, false) {
					picker.resetResults()
					picker.query = ""
					a.centerPickerSearch(s, t, 0)
				}
			})
		}
		label := centerPickerQueryLabel(picker.kind)
		if picker.parent.Kind != "" {
			label = centerL("pickerChildSearch", "Search this item's children")
		}
		ui.Row(c.Key("search")).FillWidth().Gap(6).Children(func() {
			if centerPickerInput(c.Key("query"), p, &picker.query, label).Changed() {
				a.centerPickerSearch(s, t, centerPickerDebounce)
			}
			if picker.query != "" && centerButton(c, p, "clear", centerL("pickerClear", "Clear search"), btnGhost, false) {
				picker.query = ""
				a.centerPickerSearch(s, t, 0)
			}
		})
		a.centerPickerResultUI(c, p, s, t)
		ui.Row(c.Key("uploads")).FillWidth().Gap(6).Children(func() {
			if centerButton(c, p, "upload-files", centerL("pickerUploadFiles", "Upload files"), btnGhost, false) {
				picker.close()
				a.centerPickLocal(s, t, false)
			}
			if centerButton(c, p, "upload-folder", centerL("pickerUploadFolder", "Upload folder"), btnGhost, false) {
				picker.close()
				a.centerPickLocal(s, t, true)
			}
		})
	})
}

func centerPickerStatusUI(c *ui.Context, p *theme.Palette, picker *centerPicker) bool {
	switch {
	case picker.wanted != nil:
		centerHint(c, p, centerL("pickerLoading", "Checking references…"))
	case picker.status == "read":
		centerHint(c, p, centerL("pickerUnavailable", "Could not read this reference. Check the project, search, or access and try again."))
	case picker.status == "query":
		centerHint(c, p, centerL("pickerQueryTooLong", "Shorten the search or link."))
	case picker.status == "add":
		centerHint(c, p, centerL("pickerNotAdded", "Reference not added. Check for a duplicate or remove a reference from the draft."))
	default:
		return false
	}
	return true
}

func (a *App) centerPickerResultUI(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam) {
	picker := &s.resources.picker
	message := centerPickerStatusUI(c, p, picker)
	if picker.wanted != nil {
		return
	}
	if len(picker.results) == 0 && picker.status == "read" && (picker.parent.Kind == "" || picker.parent.Kind == "project") {
		if centerButton(c, p, "retry-search", centerL("pickerRetry", "Retry search"), btnGhost, false) {
			a.centerPickerSearch(s, t, 0)
		}
		return
	}
	filter := ""
	if picker.parent.Kind != "" && picker.parent.Kind != "project" {
		filter = strings.ToLower(strings.TrimSpace(picker.query))
	}
	count := 0
	ui.Scroll(c.Key("results")).MaxHeight(144).FillWidth().Children(func() {
		for i, ref := range picker.results {
			title := centerPickerTitle(ref)
			if filter != "" && !strings.Contains(strings.ToLower(title), filter) && !strings.Contains(strings.ToLower(ref.Path), filter) {
				continue
			}
			if count == centerPickerLimit {
				centerHint(c, p, centerL("pickerMoreMatches", "Refine the search to see more matches."))
				break
			}
			count++
			key := c.Key("row-" + strconv.Itoa(i))
			ui.Row(key).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
				b := ui.ButtonBase(key.Key("attach")).Label(centerL("pickerAttach", "Add {{name}}", "name", title)).
					Grow(1).MinWidth(0).Radius(6).Padding(5, 8).AlignItems(ui.Center).Gap(6)
				if b.Hovered() {
					b.Background(p.Muted)
				}
				b.Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Children(func() {
						ui.Text(c, title).FontSize(textSm).TextColor(p.Foreground).MinWidth(0).MaxLines(1).Ellipsis("…")
						detail := ref.Repo
						if ref.Path != "" && ref.Path != title {
							if detail != "" {
								detail += " · "
							}
							detail += ref.Path
						}
						if detail != "" {
							d6Xs(c, p, detail).MinWidth(0).MaxLines(1).Ellipsis("…")
						}
					})
					d6Xs(c, p, centerPickerKindName(ref.Kind)).MaxLines(1)
				})
				if b.Clicked() {
					a.centerPickerResolve(s, t, ref, false)
				}
				switch {
				case centerPickerCanBrowse(ref):
					if centerButton(key, p, "browse", centerL("pickerBrowse", "Browse"), btnGhost, false) {
						a.centerPickerResolve(s, t, ref, true)
					}
				case ref.Kind == "code":
					if centerButton(key, p, "range", centerL("pickerSelectLines", "Select lines"), btnGhost, false) {
						picker.rangeFile = ref
						picker.firstLine, picker.lastLine, picker.status = "", "", ""
					}
				}
			})
		}
	})
	if count == 0 && !message && !(picker.query == "" && (picker.kind == "link" || picker.kind == "lines")) {
		centerHint(c, p, centerL("pickerNoResults", "No matching references."))
	}
}

func centerPickerCanBrowse(ref centerRef) bool {
	switch ref.Kind {
	case "project", "node", "folder":
		return true
	case "file":
		return strings.HasSuffix(ref.Title, "/") || ref.Path == "" && strings.HasSuffix(strings.ToLower(ref.Title), ".zip")
	default:
		return false
	}
}

func (a *App) centerPickerRangeUI(c *ui.Context, p *theme.Palette, s *centerState, t centerTeam) {
	picker := &s.resources.picker
	centerHint(c, p, centerPickerTitle(picker.rangeFile))
	ui.Row(c.Key("range")).FillWidth().Gap(6).Children(func() {
		first := centerPickerInput(c.Key("first-line"), p, &picker.firstLine, centerL("pickerFirstLine", "First line"))
		last := centerPickerInput(c.Key("last-line"), p, &picker.lastLine, centerL("pickerLastLine", "Last line (optional)"))
		if first.Changed() || last.Changed() {
			picker.cancel()
			picker.status = ""
		}
	})
	ref, ok := centerPickerLineRef(picker.rangeFile, picker.firstLine, picker.lastLine)
	ui.Row(c.Key("range-actions")).FillWidth().Gap(6).Children(func() {
		if centerButton(c, p, "add-range", centerL("pickerAddLines", "Add line range"), btnOutline, !ok || picker.wanted != nil) {
			a.centerPickerResolve(s, t, ref, false)
		}
		if centerButton(c, p, "cancel-range", centerL("pickerCancelLines", "Back to results"), btnGhost, false) {
			picker.cancel()
			picker.rangeFile, picker.status = centerRef{}, ""
		}
	})
	if picker.firstLine != "" && !ok {
		centerHint(c, p, centerL("pickerRangeInvalid", "Enter up to {{limit}} lines, starting at line 1 or later.", "limit", centerRepoMaxLines))
	}
	centerPickerStatusUI(c, p, picker)
}

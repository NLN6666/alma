package app

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"golang.org/x/text/unicode/norm"
)

// Resolve against the visible projection only. Hover never contacts a repository.
type cpRefScope struct {
	members []collab.ProjectMemberView
	nodes   []collab.ProjectTaskView
	refs    []collab.GiteaReferenceView
}

type cpToken struct {
	start, end int
	info, task string
}

func cpRefWord(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || unicode.Is(unicode.Pc, r)
}
func cpRefSummary(ref collab.GiteaReferenceView) string {
	_, _, summary := collab.GiteaRefAction(ref)
	kind := "Issue / PR"
	label := "#" + ref.Target
	switch cpField(ref.Type) {
	case "pull":
		kind = "PR"
	case "issue":
		kind = "Issue"
	}
	if ref.Kind == "commit" {
		kind = "提交"
		label = cpShortID(ref.Target)
	}
	return kind + " " + label + "  " + cpField(ref.Title) + "\n" + summary
}

func (s cpRefScope) tokens(text string) []cpToken {
	var out []cpToken
	for at := 0; at < len(text); {
		rel := strings.IndexAny(text[at:], "@#h")
		if rel < 0 {
			break
		}
		pos := at + rel
		at = pos + 1
		tail := text[at:]
		prev, _ := utf8.DecodeLastRuneInString(text[:pos])
		token := cpToken{start: pos}
		switch text[pos] {
		case '@':
			if strings.HasPrefix(tail, "FILES:") || strings.HasPrefix(tail, "FOLDER:") {
				if cpRefWord(prev) || strings.ContainsRune(".@-", prev) {
					continue
				}
				kind, path, _ := strings.Cut(tail, ":")
				if n := strings.IndexFunc(path, unicode.IsSpace); n >= 0 {
					path = path[:n]
				}
				if path == "" {
					continue
				}
				title := "仓库文件"
				if kind == "FOLDER" {
					title = "仓库目录"
				}
				token.end = at + len(kind) + 1 + len(path)
				token.info = title + "\n" + path
				break
			}
			if m, end := collab.MentionAt(text, pos, s.members); end > pos {
				token.end = end
				token.info = cpMemberInfo(m)
			}
		case '#':
			if cpRefWord(prev) || strings.ContainsRune("/&#", prev) {
				continue
			}
			for _, n := range s.nodes {
				if n.Title == "" || at+len(n.Title) <= token.end || !strings.HasPrefix(tail, n.Title) {
					continue
				}
				next, _ := utf8.DecodeRuneInString(tail[len(n.Title):])
				last, _ := utf8.DecodeLastRuneInString(n.Title)
				if cpRefWord(next) && !unicode.Is(unicode.Han, last) {
					continue
				}
				token.end = at + len(n.Title)
				token.task = n.ID
				token.info = n.Title + "\n状态：" + collabTaskStateText(n)
			}
			if token.end != 0 || len(tail) == 0 || tail[0] < '1' || tail[0] > '9' {
				break
			}
			end := at
			for end < len(text) && text[end] >= '0' && text[end] <= '9' {
				end++
			}
			next, _ := utf8.DecodeRuneInString(text[end:])
			if cpRefWord(next) || end-at > 10 {
				continue
			}
			token.end = end
			token.info = "Issue / PR " + text[pos:end] + "\n暂无同步信息"
			for _, ref := range s.refs {
				if ref.Kind == "number" && ref.Target == text[at:end] {
					token.info = cpRefSummary(ref)
					break
				}
			}
		case 'h':
			if !strings.HasPrefix(tail, "ttps://") && !strings.HasPrefix(tail, "ttp://") {
				continue
			}
			url := text[pos:]
			if n := strings.IndexFunc(url, func(r rune) bool {
				return unicode.IsSpace(r) || strings.ContainsRune("<>\"，。；、！？（）【】", r)
			}); n >= 0 {
				url = url[:n]
			}
			url = cmpLinkTrim(url)
			if len(url) < 8 {
				continue
			}
			token.end = pos + len(url)
			token.info = "链接\n" + url
			base, _, _ := strings.Cut(url, "?")
			base, _, _ = strings.Cut(base, "#")
			base = strings.TrimSuffix(base, "/")
			if _, _, number, ok := collab.ParseGitHubPullURL(base); ok {
				token.info = "PR #" + number + "\n" + url
			} else if repo := collab.ReferenceRepositoryURL(base); repo != "" {
				kind, target, _ := strings.Cut(strings.TrimPrefix(base, repo), "/")
				title := map[string]string{"pulls": "PR #", "issues": "Issue #", "commit": "提交 "}[kind]
				token.info = title + target + "\n" + url
				for _, ref := range s.refs {
					if strings.EqualFold(ref.URL, base) {
						token.info = cpRefSummary(ref)
						break
					}
				}
			}
		}
		if token.end > pos {
			out = append(out, token)
			at = token.end
		}
	}
	return out
}

func (s cpRefScope) note(c *ui.Context, cp cpTheme, text string, size float32, cur *collabNavEntry) {
	tokens := s.tokens(text)
	if len(tokens) == 0 {
		ui.Text(c, text).FontSize(size).TextColor(cp.ink).Wrap().FillWidth()
		return
	}
	ui.RichText(c).FontSize(size).TextColor(cp.ink).Wrap().FillWidth().Children(func() {
		at := 0
		for _, t := range tokens {
			if t.start > at {
				ui.Text(c, text[at:t.start])
			}
			span := ui.Text(c, text[t.start:t.end]).TextColor(cp.brand).TextBackground(cp.brandSoft).Focusable()
			if t.task != "" && cur != nil && span.Clicked() {
				cur.TaskID = t.task
			}
			cpInfo(c, cp, span, t.info)
			at = t.end
		}
		if at < len(text) {
			ui.Text(c, text[at:])
		}
	})
}

type cpSuggestState struct{ caret int }

func (s cpRefScope) editor(c *ui.Context, cp cpTheme, key string, value *string, placeholder string, lines int) {
	ta := g3Textarea(c.Key(key), cp.pal, value, placeholder, lines).FillWidth().Label(placeholder)
	state := ui.Local(ta, cpSuggestState{}, func() cpSuggestState { return cpSuggestState{} })
	if state.caret > 0 {
		ta.Focus().SetTextSelection(state.caret, state.caret)
		state.caret = 0
	}
	text := *value
	at, offset := 0, 0
	for _, t := range s.tokens(text) {
		start := offset + utf8.RuneCountInString(text[at:t.start])
		end := start + utf8.RuneCountInString(text[t.start:t.end])
		at, offset = t.end, end
		ta.TextRanges(ui.TextRange{Start: start, End: end, Color: cp.brand}).TextBoxes(ui.TextBox{Start: start, End: end, Background: cp.brandSoft, Radius: 3})
		if ta.TextAreaRangeHovered(start, end) {
			cpInfo(c, cp, ta, t.info)
		}
	}
	if !ta.Focused() || !strings.ContainsAny(text, "@#") {
		return
	}
	anchor, caret := ta.TextAnchorCaret()
	if anchor != caret || caret == 0 {
		return
	}
	end := 0
	for j := 0; j < caret && end < len(text); j++ {
		_, n := utf8.DecodeRuneInString(text[end:])
		end += n
	}
	start := end
	for start > 0 {
		r, n := utf8.DecodeLastRuneInString(text[:start])
		if unicode.IsSpace(r) {
			break
		}
		start -= n
	}
	if start == end || (text[start] != '@' && text[start] != '#') {
		return
	}
	q := strings.ToLower(norm.NFKC.String(text[start+1 : end]))
	count := 0
	option := func(label, info string) {
		if count >= 8 {
			return
		}
		count++
		row := mgBtn(c.Key(key+"-pick-"+label), cp.pal, btnOpt{V: btnGhost, Sm: true, Label: label, AriaLabel: "插入 " + label}).FillWidth().Justify(ui.Start).KeepFocus()
		cpInfo(c, cp, row, info)
		if row.Clicked() {
			suffix := text[end:]
			next, _ := utf8.DecodeRuneInString(suffix)
			if !unicode.IsSpace(next) {
				suffix = " " + suffix
			}
			prefix := text[:start] + label
			*value = prefix + suffix
			state.caret = utf8.RuneCountInString(prefix) + 1
			c.Invalidate()
		}
	}
	if text[start] == '@' {
		for _, m := range s.members {
			if cpMemberMatch(m, q) {
				option("@"+m.UserName, cpMemberInfo(m))
			}
			if count == 8 {
				break
			}
		}
	} else {
		for _, n := range s.nodes {
			if strings.Contains(strings.ToLower(n.Title), q) {
				option("#"+n.Title, n.Title+"\n状态："+collabTaskStateText(n))
			}
			if count == 8 {
				break
			}
		}
		for _, ref := range s.refs {
			if count == 8 {
				break
			}
			if strings.Contains(strings.ToLower(ref.Target+" "+cpField(ref.Title)), q) && ref.URL != "" {
				option(ref.URL, cpRefSummary(ref))
			}
		}
	}
}

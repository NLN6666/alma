package app

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/collab"
)

// Resolve against the visible projection only. Hover never contacts a repository.
type cpRefScope struct {
	app        *App
	project    string
	noMentions bool
	members    []collab.ProjectMemberView
	nodes      []collab.ProjectTaskView
	refs       []collab.GiteaReferenceView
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
			if _, _, ok := cpPathTrigger(tail); ok {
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
				if strings.EqualFold(kind, "FOLDER") {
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

type cpSuggestState struct {
	caret  int
	search *cpRefSearch
}

type cpRefSearch struct {
	project, kind, query string
	gen                  uint64
	cancel               context.CancelFunc
	pending              bool
	refs                 []collab.GiteaReferenceView
	paths                []collab.GiteaPathEntry
	hint                 string
}

func cpPathTrigger(tail string) (string, string, bool) {
	word, path, ok := strings.Cut(tail, ":")
	if ok && (strings.EqualFold(word, "FILES") || strings.EqualFold(word, "FOLDER")) {
		return strings.ToUpper(word), path, true
	}
	return "", "", false
}

func (st *cpSuggestState) stop() {
	if st.search != nil {
		st.search.cancel()
		st.search = nil
	}
}

func (s cpRefScope) lookup(st *cpSuggestState, kind, q string) *cpRefSearch {
	if s.app == nil {
		return nil
	}
	n := &s.app.collab.native
	if n.session == nil || n.ws.preview.client != nil || n.ws.syncProjID != s.project || s.project == "" {
		st.stop()
		return nil
	}
	if r := st.search; r != nil && r.project == s.project && r.gen == n.gen && r.kind == kind && r.query == q {
		return r
	}
	st.stop()
	ctx, cancel := context.WithTimeout(s.app.collabNativeCtx(), 10*time.Second)
	r := &cpRefSearch{project: s.project, gen: n.gen, kind: kind, query: q, cancel: cancel, pending: true}
	st.search = r
	client := n.session.Client
	go func() {
		defer cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
		var refs collab.GiteaSuggestions
		var paths collab.GiteaPaths
		var err error
		if kind == "#" {
			refs, err = client.ProjectGiteaSuggestions(ctx, s.project, q)
		} else {
			paths, err = client.ProjectGiteaPaths(ctx, s.project, q)
		}
		s.app.update(func() {
			if st.search != r || n.gen != r.gen || n.ws.syncProjID != s.project || n.ws.preview.client != nil {
				return
			}
			r.pending = false
			switch {
			case err != nil:
				if collab.IsUnauthorized(err) {
					s.app.collabNativeRevoked()
					return
				}
				r.hint = "暂时无法读取仓库，请稍后重试。"
			case refs.Error != nil || paths.Error != nil:
				r.hint = "仓库查询失败，请检查绑定和读取权限。"
			case !refs.Bound && !paths.Bound:
				r.hint = "项目尚未绑定 Gitea 仓库。"
			default:
				r.refs, r.paths = refs.Items, paths.Items
			}
		})
	}()
	return r
}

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
	if s.app != nil {
		help := "# 选 PR、Issue 或任务，也可粘贴 PR 链接。"
		if !s.noMentions {
			help += "@ 提醒成员，"
		}
		ui.Text(c, help+"@FILES: 选文件，@FOLDER: 选目录。").FontSize(12).FixedLineHeight(18).TextColor(cp.muted).Wrap().FillWidth()
	}
	if !ta.Focused() || !strings.ContainsAny(text, "@#") {
		state.stop()
		return
	}
	anchor, caret := ta.TextAnchorCaret()
	if anchor != caret || caret == 0 {
		state.stop()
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
		if r == '@' || r == '#' {
			start -= n
			break
		}
		if unicode.IsSpace(r) {
			break
		}
		start -= n
	}
	prev, _ := utf8.DecodeLastRuneInString(text[:start])
	if start == end || (text[start] != '@' && text[start] != '#') || start > 0 && prev < 128 && !unicode.IsSpace(prev) && !strings.ContainsRune("([,;:", prev) {
		state.stop()
		return
	}
	raw := text[start+1 : end]
	q := cpQuery(raw)
	count := 0
	option := func(label, insert, info string, descend bool) {
		count++
		row := mgBtn(c.Key(key+"-pick-"+insert), cp.pal, btnOpt{V: btnGhost, Sm: true, Label: label, AriaLabel: "插入 " + insert}).FillWidth().Justify(ui.Start).KeepFocus()
		cpInfo(c, cp, row, info)
		if row.Clicked() {
			suffix := text[end:]
			next, _ := utf8.DecodeRuneInString(suffix)
			if !descend && !unicode.IsSpace(next) {
				suffix = " " + suffix
			}
			prefix := text[:start] + insert
			*value = prefix + suffix
			state.caret = utf8.RuneCountInString(prefix)
			if !descend {
				state.caret++
			}
			state.stop()
			c.Invalidate()
		}
	}
	hint := func(msg string) { ui.Text(c, msg).FontSize(12).TextColor(cp.muted).Wrap().FillWidth() }
	kind, path, isPath := cpPathTrigger(raw)
	if text[start] == '@' && !isPath {
		state.stop()
		for _, head := range []string{"FILES", "FOLDER"} {
			if strings.HasPrefix(strings.ToLower(head), q) {
				name := "@" + head + ":"
				option(name, name, "继续选择仓库路径", true)
			}
		}
		if s.noMentions {
			return
		}
		if q == "" {
			hint("输入账号、姓名或拼音首字母查找成员。")
			return
		}
		for _, m := range s.members {
			if cpMemberMatch(m, q) {
				option("@"+m.UserName+"  "+cpField(m.RosterName), "@"+m.UserName, cpMemberInfo(m), false)
			}
			if count == 8 {
				break
			}
		}
		if count == 0 {
			hint("没有匹配的可提醒成员。")
		}
		return
	}
	if text[start] == '#' {
		kind, path = "#", raw
	}
	result := s.lookup(state, kind, path)
	if result != nil {
		if result.pending {
			hint("正在查询 Gitea…")
		} else if result.hint != "" {
			hint(result.hint)
		}
	}
	if kind != "#" {
		if result == nil {
			return
		}
		for _, item := range result.paths {
			if kind == "FOLDER" && !item.Directory {
				continue
			}
			value := item.Path
			descend := item.Directory && kind == "FILES"
			if descend {
				value = strings.TrimSuffix(value, "/") + "/"
			}
			option(value, "@"+kind+":"+value, value, descend)
			if count == 32 {
				break
			}
		}
		if !result.pending && result.hint == "" && count == 0 {
			hint("默认分支中没有匹配的路径。")
		}
		return
	}
	list := s.refs
	if result != nil {
		list = result.refs
	}
	for _, ref := range list {
		if ref.URL == "" || result == nil && !strings.Contains(cpQuery(ref.Target+" "+cpField(ref.Title)), q) {
			continue
		}
		k := ref.Kind
		if k == "number" {
			k = cpField(ref.Type)
		}
		label := "Issue #" + ref.Target
		if k == "pull" {
			label = "PR #" + ref.Target
		} else if k == "commit" {
			label = "提交 " + cpShortID(ref.Target)
		}
		option(label+"  "+cpField(ref.Title), ref.URL, ref.URL, false)
	}
	taskCount := 0
	for _, n := range s.nodes {
		if strings.Contains(cpQuery(n.Title), q) {
			option("任务 · "+n.Title, "#"+n.Title, n.Title+"\n状态："+collabTaskStateText(n), false)
			taskCount++
			if taskCount == 8 {
				break
			}
		}
	}
	if count == 0 && result != nil && !result.pending && result.hint == "" {
		hint("没有匹配的 PR、Issue 或任务。")
	}
}

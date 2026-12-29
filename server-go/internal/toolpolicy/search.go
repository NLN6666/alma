package toolpolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// TokenizerVersion and BM25 parameters follow ARC §4 and TS localSearch.ts.
const (
	TokenizerVersion = "bm25-v1"
	BM25K1           = 1.2
	BM25B            = 0.75
	ResourceBonus    = 0.2
	OperationBonus   = 0.1

	DefaultSearchLimit     = 5
	MaxSearchLimit         = 50
	DefaultActivationLimit = 3
	DefaultSchemaBudget    = 32768
)

// SearchInput matches ARC §4 ToolSearchInput.
type SearchInput struct {
	Query        string      `json:"query"`
	Type         string      `json:"type,omitempty"` // "", "all", "builtin", "mcp", "plugin"
	Server       []string    `json:"server,omitempty"`
	Resource     []string    `json:"resource,omitempty"`
	Operation    []Operation `json:"operation,omitempty"`
	Limit        int         `json:"limit,omitempty"`        // 0 = default (5)
	SchemaBudget int         `json:"schemaBudget,omitempty"` // 0 = DefaultSchemaBudget (32768)
	MaxLoad      int         `json:"maxLoad,omitempty"`      // 0 = DefaultActivationLimit (3)
}

// ActivatedTool is a slim descriptor placed in `tools` for next-step loading.
type ActivatedTool struct {
	ID          string  `json:"id"`
	Key         string  `json:"key"`
	Name        string  `json:"name"`
	Type        Source  `json:"type"`
	ServerName  string  `json:"serverName,omitempty"`
	Description string  `json:"description"`
	Score       float64 `json:"score,omitempty"`
}

// CandidateSummary is a read-only candidate descriptor not auto-activated.
type CandidateSummary struct {
	ID         string  `json:"id"`
	Key        string  `json:"key"`
	ServerName string  `json:"serverName,omitempty"`
	Summary    string  `json:"summary"`
	Operation  string  `json:"operation,omitempty"`
	Score      float64 `json:"score,omitempty"`
}

// SearchResult is the structured output of offline BM25 ToolSearch (ARC §4).
type SearchResult struct {
	Query           string             `json:"query"`
	Found           int                `json:"found"`
	Tools           []ActivatedTool    `json:"tools"`
	Candidates      []CandidateSummary `json:"candidates"`
	Servers         []string           `json:"servers,omitempty"`
	CatalogRevision string             `json:"catalogRevision"`
	Tokenizer       string             `json:"tokenizer"`
	Status          string             `json:"status"` // OK, NO_MATCH, STALE_CONTEXT, INVALID_ARGUMENTS, AMBIGUOUS_SERVER, AMBIGUOUS_TOOL, SCOPE_DENIED, WEAK_MATCH, OVER_BUDGET, DISCOVERY_ONLY
	Relaxed         bool               `json:"relaxed,omitempty"`
	Error           string             `json:"error,omitempty"`
	CacheHit        bool               `json:"cacheHit,omitempty"`
}

// SearchIndex holds precomputed document term frequencies and schema byte sizes.
type SearchIndex struct {
	Tokenizer string
	docs      []indexedDoc
}

type indexedDoc struct {
	rec    ToolRecord
	tf     map[string]int
	length int
	bytes  int
}

// Exact shared domain vocabulary aligned with TS electron/tools/localSearch.ts.
var vocabulary = map[string]string{
	"task":          "任务 卡片",
	"get_task":      "任务详情 任务 详情",
	"list_tasks":    "任务列表",
	"search_tasks":  "找卡片 搜索任务",
	"claim":         "领取 认领",
	"submit":        "送审 提交",
	"start":         "启动 开始",
	"delivery":      "交付 交付包",
	"pr":            "合并请求 合入申请",
	"get_pr":        "合并请求 详情",
	"list_prs":      "查找 待审核 合并请求",
	"diff":          "差异 对比",
	"check":         "检查 检查结果 ci",
	"rerun":         "重跑 重新运行 重新执行 流水线",
	"merge":         "合并 head",
	"log":           "日志",
	"comment":       "评论",
	"post":          "添加 发表",
	"dependency":    "前置 依赖",
	"attachment":    "附件",
	"due_date":      "截止 日期",
	"title":         "名字 标题 重命名",
	"item":          "清单 打勾",
	"issue":         "缺陷 工单 问题",
	"close":         "关闭 关掉",
	"approve":       "审查 通过",
	"reviewer":      "审查人",
	"tree":          "目录结构",
	"branch":        "分支",
	"delete":        "删除 移除",
	"tag":           "版本标签 release 标签",
	"file":          "文件",
	"run":           "运行 workflow",
	"project":       "项目",
	"get_project":   "项目 摘要",
	"list_projects": "公开 workspace 项目",
	"member":        "成员 人员",
	"people":        "成员 人员",
	"policy":        "策略",
	"create":        "创建 新建 发个",
	"list":          "列出 有哪些 列表",
	"search":        "搜索 找",
	"get":           "读取 查看",
	"release":       "发布说明",
	"blame":         "修改人",
	"fork":          "分叉",
	"license":       "授权条款",
	"patch":         "补丁",
	"milestone":     "里程碑",
	"repo":          "仓库",
	"board":         "看板",
	"progress":      "完成度 进度",
	"event":         "变更 动态",
	"owner":         "负责",
	"estimate":      "估时",
	"risk":          "风险",
	"priority":      "优先级",
	"label":         "标签",
	"team":          "团队",
	"budget":        "预算",
	"calendar":      "日程",
	"sprint":        "迭代",
	"activity":      "活跃度",
}

func normText(s string) string {
	return strings.ToLower(strings.TrimSpace(norm.NFKC.String(s)))
}

// NormalizeQuery exposes the same normalization used by the local index.
func NormalizeQuery(s string) string { return normText(s) }

var (
	reCamelSplit      = regexp.MustCompile(`([a-z])([A-Z])`)
	reAPIExactShape   = regexp.MustCompile(`^[a-z0-9_-]+__[a-z0-9_-]+$`)
	reRestrictedWeak  = regexp.MustCompile(`(?i)领取|认领|重跑|重新执行|提交|送审|修改|删除|创建|备用服务|\b(?:merge|claim|rerun|delete|create|update|submit)\b`)
	reProjectRef      = regexp.MustCompile(`(?i)(?:项目|project)\s*([a-z0-9_-]+)`)
	reGenericVerbOnly = regexp.MustCompile(`(?i)^(?:get|read|list|search|create|update|delete|查看|读取|搜索|列出|创建|更新|删除)$`)
	reResourceOK      = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)
)

// Tokenize matches TS localSearch.ts tokens():
// NFKC normalize, ASCII camelCase/snake/hyphen split (+ compound form + simple stem),
// Han bigrams (unigram only for single-character runs).
func Tokenize(s string) []string {
	nfkc := norm.NFKC.String(s)
	var out []string
	rs := []rune(nfkc)
	i := 0
	for i < len(rs) {
		r := rs[i]
		if unicode.Is(unicode.Han, r) {
			j := i
			for j < len(rs) && unicode.Is(unicode.Han, rs[j]) {
				j++
			}
			run := rs[i:j]
			if len(run) == 1 {
				out = append(out, string(run[0]))
			} else {
				for k := 1; k < len(run); k++ {
					out = append(out, string(run[k-1:k+1]))
				}
			}
			i = j
			continue
		}
		if isASCIITokenRune(r) {
			j := i
			for j < len(rs) && isASCIITokenRune(rs[j]) {
				j++
			}
			word := string(rs[i:j])
			split := reCamelSplit.ReplaceAllString(word, "${1}_${2}")
			lower := strings.ToLower(split)
			var parts []string
			for _, p := range strings.FieldsFunc(lower, func(c rune) bool { return c == '_' || c == '-' }) {
				if p != "" {
					parts = append(parts, p)
				}
			}
			if len(parts) > 1 {
				out = append(out, normText(word))
			}
			for _, part := range parts {
				out = append(out, stemToken(part))
			}
			i = j
			continue
		}
		i++
	}
	return out
}

func isASCIITokenRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
}

func stemToken(part string) string {
	switch {
	case strings.HasSuffix(part, "ies") && len(part) > 3:
		return strings.TrimSuffix(part, "ies") + "y"
	case strings.HasSuffix(part, "ches") && len(part) > 4:
		return strings.TrimSuffix(part, "ches") + "ch"
	case len(part) >= 2 && part[len(part)-1] == 's' && part[len(part)-2] != 's':
		return part[:len(part)-1]
	}
	return part
}

// BuildSearchIndex builds an offline BM25 index over records matching TS document().
func BuildSearchIndex(records []ToolRecord) *SearchIndex {
	idx := &SearchIndex{
		Tokenizer: TokenizerVersion,
		docs:      make([]indexedDoc, 0, len(records)),
	}
	for _, r := range records {
		resJoined := ""
		if len(r.Resource) > 0 {
			resJoined = r.Resource[0]
		}
		nameSet := map[string]bool{}
		addName := func(k string) {
			if k != "" {
				nameSet[k] = true
			}
		}
		addName(r.NativeName)
		addName(resJoined)
		for _, tok := range Tokenize(r.NativeName) {
			addName(tok)
		}
		for _, tok := range Tokenize(resJoined) {
			addName(tok)
		}
		var aliasParts []string
		for k := range nameSet {
			if v, ok := vocabulary[k]; ok {
				aliasParts = append(aliasParts, v)
			}
		}
		desc := r.Description
		if len([]rune(desc)) > 1024 {
			desc = string([]rune(desc)[:1024])
		}
		fields := []string{r.APIName, r.NativeName, r.ServerID, resJoined}
		fields = append(fields, r.Aliases...)
		fields = append(fields, strings.Join(aliasParts, " "), desc)
		words := Tokenize(strings.Join(fields, " "))
		tf := make(map[string]int, len(words))
		for _, w := range words {
			tf[w]++
		}
		payload, _ := json.Marshal(struct {
			Name        string         `json:"name"`
			Description string         `json:"description,omitempty"`
			Parameters  map[string]any `json:"parameters,omitempty"`
		}{
			Name:        r.APIName,
			Description: r.Description,
			Parameters:  r.InputSchema,
		})
		idx.docs = append(idx.docs, indexedDoc{
			rec:    r,
			tf:     tf,
			length: len(words),
			bytes:  len(payload),
		})
	}
	return idx
}

func (s *Session) Search(in SearchInput) SearchResult {
	s.mu.RLock()
	ctx := s.ctx
	rev := s.catalogRev
	idx := s.search
	registered := s.registered
	s.mu.RUnlock()

	q := normText(in.Query)
	empty := func(status string) SearchResult {
		return SearchResult{
			Query:           in.Query,
			Found:           0,
			Tools:           []ActivatedTool{},
			Candidates:      []CandidateSummary{},
			CatalogRevision: rev,
			Tokenizer:       TokenizerVersion,
			Status:          status,
		}
	}
	if ctx == nil || ctx.isExpired() {
		return empty(string(ReasonStaleContext))
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultSearchLimit
	}
	if q == "" || limit < 1 || limit > MaxSearchLimit {
		r := empty("INVALID_ARGUMENTS")
		r.Error = "invalid query or limit"
		return r
	}
	searchType := strings.ToLower(strings.TrimSpace(in.Type))
	if searchType == "" {
		searchType = "all"
	}
	if searchType != "all" && !IsValidSource(Source(searchType)) {
		r := empty("INVALID_ARGUMENTS")
		r.Error = "invalid type filter"
		return r
	}
	for _, op := range in.Operation {
		if !IsValidOperation(op) {
			r := empty("INVALID_ARGUMENTS")
			r.Error = "invalid operation filter"
			return r
		}
	}
	budget := in.SchemaBudget
	if budget == 0 {
		budget = DefaultSchemaBudget
	}
	maxLoad := in.MaxLoad
	if maxLoad <= 0 {
		maxLoad = DefaultActivationLimit
	}

	// Filter to visible and requested source type.
	visSet := make(map[string]bool)
	for _, v := range ComputeVisible(registered, ctx) {
		if v.PanelPreferred && len(in.Server) == 0 && normText(v.APIName) != q {
			continue
		}
		visSet[v.Key] = true
	}
	var docs []indexedDoc
	for _, d := range idx.docs {
		if !visSet[d.rec.Key] {
			continue
		}
		if searchType != "all" && string(d.rec.Source) != searchType {
			continue
		}
		docs = append(docs, d)
	}

	// Explicit server filter with alias disambiguation.
	if len(in.Server) > 0 {
		servers := map[string]bool{}
		for _, d := range docs {
			if d.rec.Source == SourceMCP && d.rec.ServerID != "" {
				servers[d.rec.ServerID] = true
			}
		}
		wanted := map[string]bool{}
		for _, srv := range in.Server {
			var matches []string
			if servers[srv] {
				matches = []string{srv}
			} else {
				for _, d := range docs {
					if d.rec.Source == SourceMCP && d.rec.ServerAlias == srv && !containsString(matches, d.rec.ServerID) {
						matches = append(matches, d.rec.ServerID)
					}
				}
			}
			if len(matches) != 1 {
				sort.Strings(matches)
				status := "NO_MATCH"
				if len(matches) > 0 {
					status = "AMBIGUOUS_SERVER"
				}
				r := empty(status)
				r.Servers = matches
				return r
			}
			wanted[matches[0]] = true
		}
		filtered := docs[:0]
		for _, d := range docs {
			if d.rec.Source == SourceMCP && wanted[d.rec.ServerID] {
				filtered = append(filtered, d)
			}
		}
		docs = filtered
	}

	// Exact API name check: `<server>__<tool>` must match exactly one visible tool.
	var exact []indexedDoc
	for _, d := range docs {
		if normText(d.rec.APIName) == q {
			exact = append(exact, d)
		}
	}
	if reAPIExactShape.MatchString(q) && len(exact) != 1 {
		return empty("NO_MATCH")
	}
	if len(exact) == 0 && len(in.Server) > 0 {
		for _, d := range docs {
			if normText(d.rec.NativeName) == q {
				exact = append(exact, d)
			}
		}
	}

	// Partitioned cache lookup (stores only ranked API names; re-checks visible above).
	cacheKey := buildSearchCacheKey(rev, ctx, in, searchType, limit, docs)
	var ids []string
	cacheHit := false
	if s.cache != nil {
		if cIDs, ok := s.cache.GetIDs(cacheKey); ok {
			ids = cIDs
			cacheHit = true
		}
	}

	if !cacheHit {
		if len(exact) == 1 {
			ids = []string{exact[0].rec.APIName}
		} else {
			termSet := map[string]bool{}
			for _, t := range Tokenize(in.Query) {
				termSet[t] = true
			}
			totalLen := 0
			for _, d := range docs {
				totalLen += d.length
			}
			avg := 1.0
			if len(docs) > 0 && totalLen > 0 {
				avg = float64(totalLen) / float64(len(docs))
			}
			nDocs := float64(len(docs))
			scores := make([]float64, len(docs))
			for term := range termSet {
				df := 0
				for _, d := range docs {
					if d.tf[term] > 0 {
						df++
					}
				}
				if df == 0 {
					continue
				}
				idf := math.Log(1.0 + (nDocs-float64(df)+0.5)/(float64(df)+0.5))
				for i, d := range docs {
					f := float64(d.tf[term])
					if f <= 0 {
						continue
					}
					scores[i] += (idf * f * (BM25K1 + 1.0)) / (f + BM25K1*(1.0-BM25B+BM25B*(float64(d.length)/avg)))
				}
			}
			maxScore := 0.0
			for _, sc := range scores {
				if sc > maxScore {
					maxScore = sc
				}
			}
			if maxScore == 0 {
				maxScore = 1.0
			}
			type rankedItem struct {
				rec   ToolRecord
				score float64
			}
			var ranked []rankedItem
			for i, d := range docs {
				resHit := len(in.Resource) > 0 && matchesAnyResource(d.rec, in.Resource)
				opHit := len(in.Operation) > 0 && matchesAnyOp(d.rec, in.Operation)
				if scores[i] <= 0 && !resHit {
					continue
				}
				sc := scores[i] / maxScore
				if resHit {
					sc += ResourceBonus
				}
				if opHit {
					sc += OperationBonus
				}
				ranked = append(ranked, rankedItem{rec: d.rec, score: sc})
			}
			sort.Slice(ranked, func(i, j int) bool {
				if ranked[i].score != ranked[j].score {
					return ranked[i].score > ranked[j].score
				}
				return ranked[i].rec.Key < ranked[j].rec.Key
			})
			ids = make([]string, len(ranked))
			for i, it := range ranked {
				ids[i] = it.rec.APIName
			}
		}
		if s.cache != nil {
			s.cache.SetIDs(cacheKey, ids)
		}
	}

	if len(ids) == 0 {
		return empty("NO_MATCH")
	}

	byName := make(map[string]indexedDoc, len(docs))
	for _, d := range docs {
		byName[d.rec.APIName] = d
	}

	// Keep only IDs still in the filtered visible docs (defensive post-cache filter).
	liveIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := byName[id]; ok {
			liveIDs = append(liveIDs, id)
		}
	}
	if len(liveIDs) == 0 {
		return empty("NO_MATCH")
	}

	hitCount := limit
	if hitCount > len(liveIDs) {
		hitCount = len(liveIDs)
	}
	hits := make([]indexedDoc, hitCount)
	for i := 0; i < hitCount; i++ {
		hits[i] = byName[liveIDs[i]]
	}

	// Restricted-role unauthorized intent / out-of-scope project check.
	if ctx.Role == RoleReadOnlyReviewer {
		weak := reRestrictedWeak.MatchString(q) || (strings.Contains(q, "合并") && !strings.Contains(q, "合并请求"))
		if m := reProjectRef.FindStringSubmatch(q); len(m) == 2 {
			if ctx.Workspace != "" && m[1] != normText(ctx.Workspace) {
				weak = true
			}
		}
		if weak {
			return empty("SCOPE_DENIED")
		}
	}

	// Build summary items for all top-limit hits.
	tools := make([]ActivatedTool, 0, maxLoad)
	cands := make([]CandidateSummary, 0, len(hits))
	toActivated := func(d indexedDoc) ActivatedTool {
		return ActivatedTool{
			ID:          d.rec.APIName,
			Key:         d.rec.Key,
			Name:        d.rec.NativeName,
			Type:        d.rec.Source,
			ServerName:  d.rec.ServerID,
			Description: truncateSummary(d.rec.Description),
		}
	}
	toCandidate := func(d indexedDoc) CandidateSummary {
		return CandidateSummary{
			ID:         d.rec.APIName,
			Key:        d.rec.Key,
			ServerName: d.rec.ServerID,
			Summary:    truncateSummary(d.rec.Description),
			Operation:  string(d.rec.Operation),
		}
	}

	if reGenericVerbOnly.MatchString(q) && len(exact) == 0 {
		for _, d := range hits {
			cands = append(cands, toCandidate(d))
		}
		return SearchResult{
			Query:           in.Query,
			Found:           len(hits),
			Tools:           []ActivatedTool{},
			Candidates:      cands,
			CatalogRevision: rev,
			Tokenizer:       TokenizerVersion,
			Status:          "WEAK_MATCH",
			CacheHit:        cacheHit,
		}
	}

	// Conservative cross-server disambiguation (matches TS localSearch.ts):
	// if any other tool in liveIDs shares hits[0]'s native name, activate nothing.
	hasDuplicateName := func(apiName, nativeName string) bool {
		for _, id := range liveIDs {
			if id != apiName && byName[id].rec.NativeName == nativeName {
				return true
			}
		}
		return false
	}
	ambiguous := len(exact) != 1 && hasDuplicateName(liveIDs[0], hits[0].rec.NativeName)

	count := 0
	remBudget := budget
	capLoad := maxLoad
	if capLoad > DefaultActivationLimit {
		capLoad = DefaultActivationLimit
	}
	for _, d := range hits {
		if ambiguous || count >= capLoad || remBudget < d.bytes || hasDuplicateName(d.rec.APIName, d.rec.NativeName) {
			break
		}
		remBudget -= d.bytes
		count++
	}

	for i, d := range hits {
		if i < count {
			tools = append(tools, toActivated(d))
		} else {
			cands = append(cands, toCandidate(d))
		}
	}

	status := "OK"
	if ambiguous {
		status = "AMBIGUOUS_TOOL"
	} else if count == 0 {
		if maxLoad > 0 {
			status = "OVER_BUDGET"
		} else {
			status = "DISCOVERY_ONLY"
		}
	}

	return SearchResult{
		Query:           in.Query,
		Found:           len(hits),
		Tools:           tools,
		Candidates:      cands,
		CatalogRevision: rev,
		Tokenizer:       TokenizerVersion,
		Status:          status,
		CacheHit:        cacheHit,
	}
}

func matchesAnyResource(rec ToolRecord, filter []string) bool {
	for _, f := range filter {
		lf := normText(f)
		for _, r := range rec.Resource {
			if normText(r) == lf {
				return true
			}
		}
	}
	return false
}

func matchesAnyOp(rec ToolRecord, filter []Operation) bool {
	for _, op := range filter {
		if rec.Operation == op {
			return true
		}
	}
	return false
}

func truncateSummary(desc string) string {
	d := strings.TrimSpace(desc)
	rs := []rune(d)
	if len(rs) <= 160 {
		return d
	}
	return string(rs[:160])
}

// ServiceSummary generates the compact server summary strictly from visible tools (PRD R2).
func ServiceSummary(visible []ToolRecord) string {
	type srvInfo struct {
		tags map[string]bool
	}
	order := []string{}
	bySrv := map[string]*srvInfo{}
	for _, r := range visible {
		if r.Source != SourceMCP || r.ServerID == "" || r.PanelPreferred {
			continue
		}
		info, ok := bySrv[r.ServerID]
		if !ok {
			info = &srvInfo{tags: map[string]bool{}}
			bySrv[r.ServerID] = info
			order = append(order, r.ServerID)
		}
		info.tags[string(r.Operation)] = true
		for _, res := range r.Resource {
			if reResourceOK.MatchString(res) {
				info.tags[res] = true
			}
		}
	}
	var lines []string
	for _, s := range order {
		name := s
		if len(name) > 64 {
			name = name[:64]
		}
		nb, _ := json.Marshal(name)
		tags := strings.Join(sortedKeys(bySrv[s].tags), " ")
		if len(tags) > 180 {
			tags = tags[:180]
		}
		lines = append(lines, string(nb)+" "+tags)
	}
	joined := strings.Join(lines, "\n")
	if len(joined) > 1536 {
		joined = joined[:1536]
	}
	return joined
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func buildSearchCacheKey(catalogRev string, ctx *PrincipalContext, in SearchInput, searchType string, limit int, docs []indexedDoc) string {
	docKeys := make([]string, len(docs))
	for i, d := range docs {
		docKeys[i] = d.rec.Key
	}
	servers := normSortedUnique(in.Server)
	resources := normSortedUnique(in.Resource)
	opStrs := make([]string, len(in.Operation))
	for i, op := range in.Operation {
		opStrs[i] = string(op)
	}
	ops := normSortedUnique(opStrs)

	payload := struct {
		CatalogRev string   `json:"c"`
		Tokenizer  string   `json:"tz"`
		Principal  string   `json:"p"`
		Delegation string   `json:"d"`
		Role       Role     `json:"r"`
		PolicyRev  string   `json:"pr"`
		Workspace  string   `json:"w"`
		Mode       string   `json:"m"`
		DocKeys    []string `json:"dk"`
		Query      string   `json:"q"`
		Type       string   `json:"t"`
		Servers    []string `json:"s"`
		Resources  []string `json:"rs"`
		Ops        []string `json:"o"`
		Limit      int      `json:"l"`
	}{
		CatalogRev: catalogRev,
		Tokenizer:  TokenizerVersion,
		Principal:  ctx.PrincipalID,
		Delegation: ctx.DelegationID,
		Role:       ctx.Role,
		PolicyRev:  ctx.PolicyRevision,
		Workspace:  ctx.Workspace,
		Mode:       ctx.Mode,
		DocKeys:    docKeys,
		Query:      normText(in.Query),
		Type:       searchType,
		Servers:    servers,
		Resources:  resources,
		Ops:        ops,
		Limit:      limit,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

func normSortedUnique(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		ns := normText(s)
		if ns != "" && !seen[ns] {
			seen[ns] = true
			out = append(out, ns)
		}
	}
	sort.Strings(out)
	return out
}

type cachedSearchEntry struct {
	expires time.Time
	ids     []string
}

// ResultCache stores partitioned ranked API-name lists (never authorization decisions).
type ResultCache struct {
	mu      sync.Mutex
	entries map[string]cachedSearchEntry
	maxSize int
	ttl     time.Duration
}

// NewResultCache creates a bounded, TTL-backed ResultCache.
func NewResultCache(maxSize int, ttl time.Duration) *ResultCache {
	return &ResultCache{
		entries: make(map[string]cachedSearchEntry),
		maxSize: maxSize,
		ttl:     ttl,
	}
}

// GetIDs retrieves a non-expired cached ranked ID list copy.
func (c *ResultCache) GetIDs(key string) ([]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ent, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if time.Now().After(ent.expires) {
		delete(c.entries, key)
		return nil, false
	}
	return append([]string(nil), ent.ids...), true
}

// SetIDs stores a copy of ids under key.
func (c *ResultCache) SetIDs(key string, ids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= c.maxSize {
		c.entries = make(map[string]cachedSearchEntry)
	}
	c.entries[key] = cachedSearchEntry{
		expires: time.Now().Add(c.ttl),
		ids:     append([]string(nil), ids...),
	}
}

// Invalidate clears all cached results immediately (used on revoke / catalog update).
func (c *ResultCache) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]cachedSearchEntry)
}

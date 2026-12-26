package memories

// Shared memory scope, visibility, isolation, and lineage contract.
// Mirrors shared/lib/memoryScope.ts; pinned by
// shared/lib/testdata/memory_scope_vectors.json.

import (
	"database/sql"
	"strings"

	"github.com/yetone/alma/server-go/internal/jsonx"
	"github.com/yetone/alma/server-go/internal/toolmodel"
)

type resolvedScope struct {
	scope            string
	projectID        string
	agentID          string
	visibility       string
	lineageStatus    string
	hasExplicitScope bool
	isActivity       bool
}

type scopeQueryCtx struct {
	currentProjectID   string
	onlyProject        string
	memProjectName     string
	agentID            string
	botScoped          bool
	scopeFilter        string
	isolationMode      string // soft | strict | project_only
	includeCandidates  bool
	includeInvalidated bool
}

func normalizeAgentID(botID, agentID string) string {
	a := strings.TrimSpace(agentID)
	if a != "" && a != "alma" {
		return a
	}
	b := strings.TrimSpace(botID)
	if b != "" && b != "alma" {
		return b
	}
	return ""
}

func normalizeIsolationMode(v any) string {
	s, _ := v.(string)
	switch strings.TrimSpace(s) {
	case "strict":
		return "strict"
	case "project_only":
		return "project_only"
	default:
		return "soft"
	}
}

func isRestrictedScope(s string) bool {
	return s == "project" || s == "avatar" || s == "candidate" || s == "team"
}

func isRestrictedVisibility(v string) bool {
	return v == "private" || v == "project"
}

func isSuppressedLineage(status string) bool {
	return status == "invalidated" || status == "superseded" || status == "frozen"
}

func metaStr(meta *jsonx.Object, key string) string {
	if meta == nil {
		return ""
	}
	s, _ := meta.Val(key).(string)
	return strings.TrimSpace(s)
}

func resolveMemoryScopeMeta(meta *jsonx.Object, resolvedThreadProjectID string) resolvedScope {
	scope := metaStr(meta, "scope")
	metaProjectID := metaStr(meta, "projectId")
	threadProjectID := strings.TrimSpace(resolvedThreadProjectID)
	projectID := metaProjectID
	if projectID == "" {
		projectID = threadProjectID
	}
	agentID := normalizeAgentID(metaStr(meta, "botId"), metaStr(meta, "agentId"))
	visibility := metaStr(meta, "visibility")
	lineageStatus := metaStr(meta, "lineageStatus")
	if lineageStatus == "" {
		lineageStatus = "active"
	}
	isActivity := metaStr(meta, "activitySource") == "activity_session"
	hasExplicit := isRestrictedScope(scope) || isRestrictedVisibility(visibility) ||
		(metaProjectID != "" && (scope == "project" || visibility == "project"))
	return resolvedScope{
		scope:            scope,
		projectID:        projectID,
		agentID:          agentID,
		visibility:       visibility,
		lineageStatus:    lineageStatus,
		hasExplicitScope: hasExplicit,
		isActivity:       isActivity,
	}
}

func memoryAllowedInContext(mem resolvedScope, ctx scopeQueryCtx) bool {
	lineage := mem.lineageStatus
	if lineage == "" {
		lineage = "active"
	}
	if !ctx.includeInvalidated && isSuppressedLineage(lineage) {
		return false
	}
	scope := strings.TrimSpace(mem.scope)
	visibility := strings.TrimSpace(mem.visibility)
	memProjectID := strings.TrimSpace(mem.projectID)
	memAgentID := normalizeAgentID("", mem.agentID)
	currentProjectID := strings.TrimSpace(ctx.currentProjectID)
	onlyProject := strings.TrimSpace(ctx.onlyProject)
	callerAgentID := normalizeAgentID("", ctx.agentID)
	scopeFilter := strings.TrimSpace(ctx.scopeFilter)

	if scopeFilter != "" {
		if scopeFilter == "personal" {
			if scope != "" && scope != "personal" {
				return false
			}
		} else if scope != scopeFilter {
			return false
		}
	}
	if scope == "candidate" && !ctx.includeCandidates && scopeFilter != "candidate" {
		return false
	}
	if scope == "avatar" {
		if memAgentID == "" || memAgentID != callerAgentID {
			return false
		}
	} else if ctx.botScoped && memAgentID != callerAgentID {
		return false
	}
	if onlyProject != "" {
		nameMatch := ctx.memProjectName != "" && strings.EqualFold(strings.TrimSpace(ctx.memProjectName), onlyProject)
		if memProjectID != onlyProject && !nameMatch {
			return false
		}
	}
	if scope == "project" || visibility == "project" {
		if currentProjectID == "" && onlyProject == "" {
			return false
		}
		if currentProjectID != "" && memProjectID != currentProjectID {
			return false
		}
	}
	if visibility == "private" {
		if memProjectID != "" && memProjectID != currentProjectID && memProjectID != onlyProject {
			return false
		}
		if memAgentID != "" && memAgentID != callerAgentID {
			return false
		}
	}
	if scope == "team" && memProjectID != "" {
		if currentProjectID == "" && onlyProject == "" {
			return false
		}
		if currentProjectID != "" && memProjectID != currentProjectID {
			return false
		}
	}
	if ctx.isolationMode == "project_only" && currentProjectID != "" {
		return memProjectID == currentProjectID
	}
	if ctx.isolationMode == "strict" && currentProjectID != "" {
		if memProjectID != "" && memProjectID != currentProjectID {
			return false
		}
	}
	return true
}

func sleepPartitionKey(meta *jsonx.Object, resolvedProjectID string) string {
	r := resolveMemoryScopeMeta(meta, resolvedProjectID)
	scope := r.scope
	if scope == "personal" {
		scope = ""
	}
	activity := "0"
	if r.isActivity {
		activity = "1"
	}
	lineage := r.lineageStatus
	if lineage == "" {
		lineage = "active"
	}
	return scope + "\x00" + r.projectID + "\x00" + r.agentID + "\x00" + activity + "\x00" + lineage
}

// workspaceIsolationMode reads project_config.memoryIsolation on the workspace
// if present, falling back to settings.memory.projectIsolation (default "soft").
func workspaceIsolationMode(db *sql.DB, projectID string) string {
	if db == nil {
		return "soft"
	}
	if projectID != "" {
		var raw sql.NullString
		if err := db.QueryRow(`SELECT project_config FROM workspaces WHERE id = ?`, projectID).Scan(&raw); err == nil && raw.Valid && raw.String != "" {
			if cfg, err := jsonx.Parse([]byte(raw.String)); err == nil {
				if o, ok := jsonx.AsObject(cfg); ok && o != nil {
					if m, ok := o.Val("memoryIsolation").(string); ok && m != "" {
						return normalizeIsolationMode(m)
					}
				}
			}
		}
	}
	v, err := toolmodel.Setting(db, "memory", "projectIsolation")
	if err != nil || v == nil {
		return "soft"
	}
	return normalizeIsolationMode(v)
}

func isMemoryObjectAllowed(m *jsonx.Object, p memProject, o searchOpts) bool {
	meta, _ := jsonx.AsObject(m.Val("metadata"))
	rs := resolveMemoryScopeMeta(meta, p.id)
	memProjectName := p.name
	if memProjectName == "" {
		memProjectName = metaStr(meta, "projectName")
	}
	mode := o.isolationMode
	if mode == "" {
		mode = "soft"
	}
	if o.strictProject && mode == "soft" {
		mode = "strict"
	}
	return memoryAllowedInContext(rs, scopeQueryCtx{
		currentProjectID:   o.project.id,
		onlyProject:        o.onlyProject,
		memProjectName:     memProjectName,
		agentID:            o.botID,
		botScoped:          o.botScoped,
		scopeFilter:        o.scopeFilter,
		isolationMode:      mode,
		includeCandidates:  o.includeCandidates,
		includeInvalidated: o.includeInvalidated,
	})
}

func hasRestrictedOrSuppressedMemories(q rowQuerier) bool {
	if q == nil {
		return false
	}
	var one int
	err := q.QueryRow(`SELECT 1 FROM memories
		WHERE ifnull(instr(metadata, '"scope":'), 0) > 0
		   OR ifnull(instr(metadata, '"visibility":'), 0) > 0
		   OR ifnull(instr(metadata, '"lineageStatus":'), 0) > 0
		LIMIT 1`).Scan(&one)
	return err == nil
}

func memoryNeedsExpandedFetch(q rowQuerier, o searchOpts) bool {
	return o.botScoped || o.byProject() || o.scopeFilter != "" || o.strictProject ||
		o.isolationMode == "strict" || o.isolationMode == "project_only" ||
		hasRestrictedOrSuppressedMemories(q)
}

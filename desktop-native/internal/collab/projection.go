package collab

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ProjectionSchemaVersion = 26
	MaxManifestEntries      = 2048
	MaxFrameBytes           = 16 << 20
	maxActivities           = 256
)

var ErrSyncResync = errors.New("collab: sync baseline invalidated, full snapshot required")

type syncPart struct {
	key         string
	fingerprint string
	kind        string
	project     *ProjectSyncMetadata
	node        *ProjectTaskView
	edges       []ProjectEdgeView
	members     []ProjectMemberView
	removable   []RemovableProjectMember
	role        *ProjectRoleView
	rules       []ProjectDirectTimeZoneGrant
	module      *ProjectModuleView
}

type AppliedProject struct {
	Projection ProjectProjection
	Cursor     ProjectSyncCursor
	Activities []ProjectActivity
	parts      map[string]syncPart
}

func ValidFingerprint(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func ManifestDigest(manifest []ProjectManifestEntry) string {
	var b strings.Builder
	for _, entry := range manifest {
		b.WriteString(entry.Key)
		b.WriteByte(':')
		b.WriteString(entry.Fingerprint)
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return fmt.Sprintf("%X", sum)
}

func parseTimeRFC3339(raw string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t, true
	}
	return time.Time{}, false
}

func samePermissionVersion(a, b ProjectPermissionVersion) bool {
	return a.Global == b.Global && a.Project == b.Project
}

func compareEdges(a, b ProjectEdgeView) int {
	if c := cmp.Compare(a.FromNodeID, b.FromNodeID); c != 0 {
		return c
	}
	return cmp.Compare(a.ToNodeID, b.ToNodeID)
}

func FromSnapshot(snap ProjectSnapshot) (*AppliedProject, error) {
	if snap.ProjectionSchemaVersion != ProjectionSchemaVersion ||
		!ValidFingerprint(snap.ViewDigest) ||
		!ValidFingerprint(snap.BaselineProof) ||
		len(snap.Manifest) > MaxManifestEntries {
		return nil, ErrSyncResync
	}
	if _, ok := parseTimeRFC3339(snap.ValidUntil); !ok {
		return nil, ErrSyncResync
	}
	fingerprints := make(map[string]string, len(snap.Manifest))
	for i, entry := range snap.Manifest {
		if !ValidFingerprint(entry.Fingerprint) || (i > 0 && snap.Manifest[i-1].Key >= entry.Key) {
			return nil, ErrSyncResync
		}
		fingerprints[entry.Key] = entry.Fingerprint
	}
	rootFP, ok := fingerprints["project"]
	if !ok {
		return nil, ErrSyncResync
	}

	parts := make(map[string]syncPart, len(snap.Manifest))
	expected := 0
	add := func(p syncPart) {
		expected++
		if p.fingerprint != "" {
			parts[p.key] = p
		}
	}

	meta := ProjectSyncMetadata{
		Name:               snap.Name,
		GraphRevision:      snap.GraphRevision,
		LayoutRevision:     snap.LayoutRevision,
		TimeZone:           snap.TimeZone,
		SettingsRevision:   snap.SettingsRevision,
		ArchivedAt:         snap.ArchivedAt,
		ArchiveRevision:    snap.ArchiveRevision,
		Progress:           snap.Progress,
		Capabilities:       snap.Capabilities,
		HasConfiguredEdges: snap.ConfiguredEdges != nil,
		Ownership:          snap.Ownership,
	}
	add(syncPart{key: "project", fingerprint: rootFP, kind: "project", project: &meta})

	for i := range snap.Nodes {
		node := snap.Nodes[i]
		key := "node:" + node.ID
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "node", node: &node})
	}
	effGroups := groupSlice(snap.EffectiveEdges, func(e ProjectEdgeView) string { return e.ToNodeID })
	for id, edges := range effGroups {
		key := "effective:" + id
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "edges", edges: edges})
	}
	if snap.ConfiguredEdges != nil {
		cfgGroups := groupSlice(snap.ConfiguredEdges, func(e ProjectEdgeView) string { return e.ToNodeID })
		for id, edges := range cfgGroups {
			key := "configured:" + id
			add(syncPart{key: key, fingerprint: fingerprints[key], kind: "edges", edges: edges})
		}
	}
	for i := range snap.Roles {
		role := snap.Roles[i]
		key := "role:" + role.ID
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "role", role: &role})
	}
	for i := range snap.Modules {
		mod := snap.Modules[i]
		key := "module:" + mod.ID
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "module", module: &mod})
	}
	memGroups := groupSlice(snap.AssignableMembers, func(m ProjectMemberView) string { return firstChar(m.UserID) })
	for id, rows := range memGroups {
		key := "members:" + id
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "members", members: rows})
	}
	remGroups := groupSlice(snap.RemovableMembers, func(m RemovableProjectMember) string { return firstChar(m.UserID) })
	for id, rows := range remGroups {
		key := "removable:" + id
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "removable", removable: rows})
	}
	ruleGroups := groupSlice(snap.DirectTimeZoneGrants, func(r ProjectDirectTimeZoneGrant) string { return firstChar(r.UserID) })
	for id, rows := range ruleGroups {
		key := "rules:" + id
		add(syncPart{key: key, fingerprint: fingerprints[key], kind: "rules", rules: rows})
	}

	if len(parts) != expected || len(parts) != len(snap.Manifest) || ManifestDigest(snap.Manifest) != snap.ViewDigest {
		return nil, ErrSyncResync
	}
	proj, err := assembleProjection(parts, snap.ProjectID, snap.Seq, snap.StreamEpoch, snap.PermissionVersion)
	if err != nil {
		return nil, err
	}
	manifest := slices.Clone(snap.Manifest)
	cursor := ProjectSyncCursor{
		ProjectID:               snap.ProjectID,
		ContextID:               snap.ContextID,
		StreamEpoch:             snap.StreamEpoch,
		LastAppliedSeq:          snap.Seq,
		ViewDigest:              snap.ViewDigest,
		ProjectionSchemaVersion: snap.ProjectionSchemaVersion,
		PermissionVersion:       snap.PermissionVersion,
		ValidUntil:              snap.ValidUntil,
		BaselineProof:           snap.BaselineProof,
		Manifest:                manifest,
	}
	return &AppliedProject{Projection: proj, Cursor: cursor, parts: parts}, nil
}

// ApplyProjectBatch verifies and applies an incremental sync.batch frame.
// Returns (next, authorityOrNodeChanged, err). If the batch is a replay or
// already applied, it returns (cur, false, nil).
func ApplyProjectBatch(cur *AppliedProject, frame ProjectSyncBatch) (*AppliedProject, bool, error) {
	if cur == nil {
		return nil, false, ErrSyncResync
	}
	c := cur.Cursor
	if frame.ContextID != c.ContextID || frame.StreamEpoch != c.StreamEpoch || frame.ProjectionSchemaVersion != c.ProjectionSchemaVersion {
		return nil, false, ErrSyncResync
	}
	if frame.TargetSeq < c.LastAppliedSeq || frame.BaselineProof == c.BaselineProof {
		return cur, false, nil
	}
	if c.LastAppliedSeq != frame.BaseSeq ||
		c.ViewDigest != frame.BaseViewDigest ||
		c.BaselineProof != frame.BaseProof ||
		!ValidFingerprint(frame.TargetViewDigest) ||
		!ValidFingerprint(frame.BaselineProof) {
		return nil, false, ErrSyncResync
	}
	if _, ok := parseTimeRFC3339(frame.ValidUntil); !ok {
		return nil, false, ErrSyncResync
	}
	prev := c.LastAppliedSeq
	for _, act := range frame.Activities {
		if act.Seq <= prev || act.Seq > frame.TargetSeq {
			return nil, false, ErrSyncResync
		}
		prev = act.Seq
	}
	if len(frame.Patch.Upsert) > MaxManifestEntries || len(frame.Patch.Remove) > MaxManifestEntries {
		return nil, false, ErrSyncResync
	}

	nextParts := make(map[string]syncPart, len(cur.parts)+len(frame.Patch.Upsert))
	for k, v := range cur.parts {
		nextParts[k] = v
	}
	changed := make(map[string]bool, len(frame.Patch.Remove)+len(frame.Patch.Upsert))
	removedNode := false
	for _, key := range frame.Patch.Remove {
		if key == "project" {
			return nil, false, ErrSyncResync
		}
		if _, exists := nextParts[key]; !exists {
			return nil, false, ErrSyncResync
		}
		delete(nextParts, key)
		changed[key] = true
		if strings.HasPrefix(key, "node:") {
			removedNode = true
		}
	}
	for _, raw := range frame.Patch.Upsert {
		if changed[raw.Key] || !ValidFingerprint(raw.Fingerprint) {
			return nil, false, ErrSyncResync
		}
		part, err := decodeSyncPart(raw)
		if err != nil {
			return nil, false, ErrSyncResync
		}
		changed[raw.Key] = true
		nextParts[raw.Key] = part
	}
	if len(nextParts) > MaxManifestEntries {
		return nil, false, ErrSyncResync
	}

	manifest := make([]ProjectManifestEntry, 0, len(nextParts))
	for _, p := range nextParts {
		manifest = append(manifest, ProjectManifestEntry{Key: p.key, Fingerprint: p.fingerprint})
	}
	slices.SortFunc(manifest, func(a, b ProjectManifestEntry) int {
		return cmp.Compare(a.Key, b.Key)
	})
	if ManifestDigest(manifest) != frame.TargetViewDigest {
		return nil, false, ErrSyncResync
	}
	proj, err := assembleProjection(nextParts, c.ProjectID, frame.TargetSeq, c.StreamEpoch, frame.PermissionVersion)
	if err != nil {
		return nil, false, ErrSyncResync
	}

	authChanged := !samePermissionVersion(frame.PermissionVersion, c.PermissionVersion) || frame.ValidUntil != c.ValidUntil
	var activities []ProjectActivity
	if !authChanged && !removedNode {
		activities = append(slices.Clone(cur.Activities), frame.Activities...)
		if len(activities) > maxActivities {
			activities = activities[len(activities)-maxActivities:]
		}
	}
	nextCursor := c
	nextCursor.LastAppliedSeq = frame.TargetSeq
	nextCursor.ViewDigest = frame.TargetViewDigest
	nextCursor.BaselineProof = frame.BaselineProof
	nextCursor.PermissionVersion = frame.PermissionVersion
	nextCursor.ValidUntil = frame.ValidUntil
	nextCursor.Manifest = manifest
	return &AppliedProject{
		Projection: proj,
		Cursor:     nextCursor,
		Activities: activities,
		parts:      nextParts,
	}, authChanged || removedNode, nil
}

func decodeSyncPart(raw ProjectSyncUpsertRaw) (syncPart, error) {
	p := syncPart{key: raw.Key, fingerprint: raw.Fingerprint, kind: raw.Kind}
	switch raw.Kind {
	case "project":
		if raw.Key != "project" {
			return p, ErrSyncResync
		}
		var meta ProjectSyncMetadata
		if err := json.Unmarshal(raw.Data, &meta); err != nil {
			return p, err
		}
		p.project = &meta
	case "node":
		var node ProjectTaskView
		if err := json.Unmarshal(raw.Data, &node); err != nil || raw.Key != "node:"+node.ID {
			return p, ErrSyncResync
		}
		p.node = &node
	case "role":
		var role ProjectRoleView
		if err := json.Unmarshal(raw.Data, &role); err != nil || raw.Key != "role:"+role.ID {
			return p, ErrSyncResync
		}
		p.role = &role
	case "module":
		var mod ProjectModuleView
		if err := json.Unmarshal(raw.Data, &mod); err != nil || raw.Key != "module:"+mod.ID {
			return p, ErrSyncResync
		}
		p.module = &mod
	case "edges":
		var edges []ProjectEdgeView
		if err := json.Unmarshal(raw.Data, &edges); err != nil || len(edges) == 0 {
			return p, ErrSyncResync
		}
		to := edges[0].ToNodeID
		if raw.Key != "effective:"+to && raw.Key != "configured:"+to {
			return p, ErrSyncResync
		}
		for _, e := range edges {
			if e.ToNodeID != to {
				return p, ErrSyncResync
			}
		}
		p.edges = edges
	case "members":
		var rows []ProjectMemberView
		if err := json.Unmarshal(raw.Data, &rows); err != nil || len(rows) == 0 {
			return p, ErrSyncResync
		}
		first := firstChar(rows[0].UserID)
		if first == "" || raw.Key != "members:"+first {
			return p, ErrSyncResync
		}
		for _, m := range rows {
			if firstChar(m.UserID) != first {
				return p, ErrSyncResync
			}
		}
		p.members = rows
	case "removable":
		var rows []RemovableProjectMember
		if err := json.Unmarshal(raw.Data, &rows); err != nil || len(rows) == 0 {
			return p, ErrSyncResync
		}
		first := firstChar(rows[0].UserID)
		if first == "" || raw.Key != "removable:"+first {
			return p, ErrSyncResync
		}
		for _, m := range rows {
			if firstChar(m.UserID) != first {
				return p, ErrSyncResync
			}
		}
		p.removable = rows
	case "rules":
		var rows []ProjectDirectTimeZoneGrant
		if err := json.Unmarshal(raw.Data, &rows); err != nil || len(rows) == 0 {
			return p, ErrSyncResync
		}
		first := firstChar(rows[0].UserID)
		if first == "" || raw.Key != "rules:"+first {
			return p, ErrSyncResync
		}
		for _, r := range rows {
			if firstChar(r.UserID) != first {
				return p, ErrSyncResync
			}
		}
		p.rules = rows
	default:
		return p, ErrSyncResync
	}
	return p, nil
}

func assembleProjection(parts map[string]syncPart, projectID string, seq Int64, streamEpoch string, perm ProjectPermissionVersion) (ProjectProjection, error) {
	root, ok := parts["project"]
	if !ok || root.project == nil {
		return ProjectProjection{}, ErrSyncResync
	}
	meta := root.project
	nodes := []ProjectTaskView{}
	effective := []ProjectEdgeView{}
	configured := []ProjectEdgeView{}
	members := []ProjectMemberView{}
	removable := []RemovableProjectMember{}
	roles := []ProjectRoleView{}
	rules := []ProjectDirectTimeZoneGrant{}
	modules := []ProjectModuleView{}

	for _, p := range parts {
		switch p.kind {
		case "node":
			if p.node != nil {
				nodes = append(nodes, *p.node)
			}
		case "role":
			if p.role != nil {
				roles = append(roles, *p.role)
			}
		case "module":
			if p.module != nil {
				modules = append(modules, *p.module)
			}
		case "edges":
			if strings.HasPrefix(p.key, "configured:") {
				configured = append(configured, p.edges...)
			} else {
				effective = append(effective, p.edges...)
			}
		case "members":
			members = append(members, p.members...)
		case "removable":
			removable = append(removable, p.removable...)
		case "rules":
			rules = append(rules, p.rules...)
		}
	}

	active := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		if n.ArchivedAt == nil {
			active[n.ID] = true
		}
	}
	for _, e := range effective {
		if !active[e.FromNodeID] || !active[e.ToNodeID] {
			return ProjectProjection{}, ErrSyncResync
		}
	}
	for _, e := range configured {
		if !active[e.FromNodeID] || !active[e.ToNodeID] {
			return ProjectProjection{}, ErrSyncResync
		}
	}
	if !meta.HasConfiguredEdges && len(configured) > 0 {
		return ProjectProjection{}, ErrSyncResync
	}
	moduleIDs := make(map[string]bool, len(modules))
	for _, m := range modules {
		moduleIDs[m.ID] = true
	}
	for _, n := range nodes {
		if n.ModuleID != nil && !moduleIDs[*n.ModuleID] {
			return ProjectProjection{}, ErrSyncResync
		}
	}

	slices.SortFunc(nodes, func(a, b ProjectTaskView) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(effective, compareEdges)
	slices.SortFunc(configured, compareEdges)
	slices.SortFunc(members, func(a, b ProjectMemberView) int { return cmp.Compare(a.UserID, b.UserID) })
	slices.SortFunc(removable, func(a, b RemovableProjectMember) int {
		if c := cmp.Compare(a.UserName, b.UserName); c != 0 {
			return c
		}
		return cmp.Compare(a.UserID, b.UserID)
	})
	slices.SortFunc(roles, func(a, b ProjectRoleView) int { return cmp.Compare(a.Rank, b.Rank) })
	slices.SortFunc(rules, func(a, b ProjectDirectTimeZoneGrant) int {
		if c := cmp.Compare(a.UserName, b.UserName); c != 0 {
			return c
		}
		return cmp.Compare(a.UserID, b.UserID)
	})
	slices.SortFunc(modules, func(a, b ProjectModuleView) int {
		if c := cmp.Compare(a.Order, b.Order); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	var cfgOut []ProjectEdgeView
	if meta.HasConfiguredEdges {
		cfgOut = configured
	}
	return ProjectProjection{
		ProjectID:            projectID,
		Name:                 meta.Name,
		GraphRevision:        meta.GraphRevision,
		LayoutRevision:       meta.LayoutRevision,
		Seq:                  seq,
		StreamEpoch:          streamEpoch,
		TimeZone:             meta.TimeZone,
		SettingsRevision:     meta.SettingsRevision,
		ArchivedAt:           meta.ArchivedAt,
		ArchiveRevision:      meta.ArchiveRevision,
		Progress:             meta.Progress,
		PermissionVersion:    perm,
		Capabilities:         meta.Capabilities,
		AssignableMembers:    members,
		Nodes:                nodes,
		EffectiveEdges:       effective,
		ConfiguredEdges:      cfgOut,
		RemovableMembers:     removable,
		Roles:                roles,
		DirectTimeZoneGrants: rules,
		Ownership:            meta.Ownership,
		Modules:              modules,
	}, nil
}

func groupSlice[T any](items []T, key func(T) string) map[string][]T {
	out := make(map[string][]T)
	for _, item := range items {
		k := key(item)
		out[k] = append(out[k], item)
	}
	return out
}

func firstChar(s string) string {
	if s == "" {
		return ""
	}
	return s[:1]
}

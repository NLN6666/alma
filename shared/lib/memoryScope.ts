/**
 * Shared memory scope, visibility, isolation, and lineage contract.
 *
 * Mirrors server-go/internal/memories/scope.go; the test vectors in
 * shared/lib/testdata/memory_scope_vectors.json pin both implementations.
 */

export type MemoryScope = 'personal' | 'project' | 'avatar' | 'candidate' | 'team';
export type MemoryVisibility = 'private' | 'project' | 'shared';
export type MemoryLineageStatus = 'active' | 'disputed' | 'invalidated' | 'superseded' | 'frozen';
export type ProjectIsolationMode = 'soft' | 'strict' | 'project_only';

export type MemoryLineageRelation = 'derived_from' | 'supersedes' | 'contradicts';
export type MemoryLineageSourceKind = 'task_node' | 'memory' | 'archive' | 'evidence';

const RESTRICTED_SCOPES = new Set<string>(['project', 'avatar', 'candidate', 'team']);
const RESTRICTED_VISIBILITIES = new Set<string>(['private', 'project']);
const SUPPRESSED_LINEAGE = new Set<string>(['invalidated', 'superseded', 'frozen']);

function asNonEmptyString(v: unknown): string {
    return typeof v === 'string' ? v.trim() : '';
}

/**
 * Normalizes an agent/bot identifier. The default Alma agent ("alma" or empty)
 * maps to "" so memories authored by the default agent match regardless of
 * whether botId was omitted or set to "alma".
 */
export function normalizeAgentId(botId?: unknown, agentId?: unknown): string {
    const a = asNonEmptyString(agentId);
    if (a && a !== 'alma') return a;
    const b = asNonEmptyString(botId);
    if (b && b !== 'alma') return b;
    return '';
}

export function normalizeIsolationMode(v: unknown): ProjectIsolationMode {
    if (v === 'strict' || v === 'project_only' || v === 'soft') return v;
    return 'soft';
}

export interface ResolvedMemoryScope {
    scope: string;
    projectId: string;
    agentId: string;
    visibility: string;
    lineageStatus: string;
    hasExplicitScope: boolean;
    isActivity: boolean;
}

/**
 * Extracts effective scope/isolation/lineage attributes from memory metadata
 * JSON and an optional thread-derived projectId.
 */
export function resolveMemoryScopeMeta(
    meta: Record<string, unknown> | null | undefined,
    resolvedThreadProjectId?: string
): ResolvedMemoryScope {
    const m = meta && typeof meta === 'object' && !Array.isArray(meta) ? meta : {};
    const scope = asNonEmptyString(m.scope);
    const metaProjectId = asNonEmptyString(m.projectId);
    const threadProjectId = asNonEmptyString(resolvedThreadProjectId);
    const projectId = metaProjectId || threadProjectId;
    const agentId = normalizeAgentId(m.botId, m.agentId);
    const visibility = asNonEmptyString(m.visibility);
    const lineageStatus = asNonEmptyString(m.lineageStatus) || 'active';
    const isActivity = m.activitySource === 'activity_session';
    const hasExplicitScope =
        RESTRICTED_SCOPES.has(scope) || RESTRICTED_VISIBILITIES.has(visibility) || Boolean(metaProjectId && (scope === 'project' || visibility === 'project'));

    return {
        scope,
        projectId,
        agentId,
        visibility,
        lineageStatus,
        hasExplicitScope,
        isActivity,
    };
}

/** True when a memory's lineage status suppresses it from default recall. */
export function isMemoryLineageSuppressed(meta: Record<string, unknown> | null | undefined): boolean {
    if (!meta || typeof meta !== 'object' || Array.isArray(meta)) return false;
    const status = asNonEmptyString(meta.lineageStatus);
    return SUPPRESSED_LINEAGE.has(status);
}

export interface MemoryQueryContext {
    currentProjectId: string;
    onlyProject?: string;
    currentProjectName?: string;
    memProjectName?: string;
    agentId?: string;
    botScoped?: boolean;
    scopeFilter?: string;
    isolationMode: ProjectIsolationMode;
    includeCandidates?: boolean;
    includeInvalidated?: boolean;
}

/**
 * Decides whether a memory row may enter search/retrieval results for queryCtx.
 * Preserves legacy soft-ranking behavior ONLY when isolationMode is 'soft' and
 * the memory has no explicit restricted scope/visibility.
 */
export function memoryAllowedInContext(
    mem: {
        scope: string;
        projectId: string;
        agentId: string;
        visibility: string;
        lineageStatus: string;
        hasExplicitScope: boolean;
    },
    queryCtx: MemoryQueryContext
): boolean {
    const lineageStatus = mem.lineageStatus || 'active';
    if (!queryCtx.includeInvalidated && SUPPRESSED_LINEAGE.has(lineageStatus)) {
        return false;
    }

    const scope = asNonEmptyString(mem.scope);
    const visibility = asNonEmptyString(mem.visibility);
    const memProjectId = asNonEmptyString(mem.projectId);
    const memAgentId = normalizeAgentId(undefined, mem.agentId);
    const currentProjectId = asNonEmptyString(queryCtx.currentProjectId);
    const onlyProject = asNonEmptyString(queryCtx.onlyProject);
    const callerAgentId = normalizeAgentId(undefined, queryCtx.agentId);
    const scopeFilter = asNonEmptyString(queryCtx.scopeFilter);

    // Explicit scope filter requested by caller.
    if (scopeFilter) {
        if (scopeFilter === 'personal') {
            if (scope && scope !== 'personal') return false;
        } else if (scope !== scopeFilter) {
            return false;
        }
    }

    // Candidate memories stay out of normal retrieval unless explicitly requested.
    if (scope === 'candidate' && !queryCtx.includeCandidates && scopeFilter !== 'candidate') {
        return false;
    }

    // Avatar memories are strictly scoped to their owning agent/avatar.
    if (scope === 'avatar') {
        if (!memAgentId || memAgentId !== callerAgentId) {
            return false;
        }
    } else if (queryCtx.botScoped && memAgentId !== callerAgentId) {
        return false;
    }

    // Explicit project filter (`--project <id|name>`).
    if (onlyProject) {
        const nameMatch =
            Boolean(queryCtx.memProjectName) &&
            queryCtx.memProjectName!.trim().toLowerCase() === onlyProject.toLowerCase();
        if (memProjectId !== onlyProject && !nameMatch) {
            return false;
        }
    }

    // Explicit project-scoped or project-visible memory: NEVER leak to another
    // project or to a non-project/global conversation.
    if (scope === 'project' || visibility === 'project') {
        if (!currentProjectId && !onlyProject) {
            return false;
        }
        if (currentProjectId && memProjectId !== currentProjectId) {
            return false;
        }
    }

    // Explicit private memory with a projectId stays in that project; with an
    // agentId stays with that agent.
    if (visibility === 'private') {
        if (memProjectId && memProjectId !== currentProjectId && memProjectId !== onlyProject) {
            return false;
        }
        if (memAgentId && memAgentId !== callerAgentId) {
            return false;
        }
    }

    // Explicit team memory only enters matching project contexts.
    if (scope === 'team' && memProjectId) {
        if (!currentProjectId && !onlyProject) {
            return false;
        }
        if (currentProjectId && memProjectId !== currentProjectId) {
            return false;
        }
    }

    // Workspace/global isolation mode applies to ALL memories (including legacy
    // thread-derived project memories without explicit metadata.scope).
    if (queryCtx.isolationMode === 'project_only' && currentProjectId) {
        return memProjectId === currentProjectId;
    }
    if (queryCtx.isolationMode === 'strict' && currentProjectId) {
        if (memProjectId && memProjectId !== currentProjectId) {
            return false;
        }
    }

    return true;
}

/**
 * Canonical partition key for Memory Sleep Layer 1/2/3 deduplication and
 * clustering. Memories with different keys MUST NEVER be deduplicated or
 * merged together (even when dedupAcrossUserIds is true).
 *
 * Legacy unscoped non-activity active memories share "\0\0\00\0active".
 */
export function memorySleepPartitionKey(
    meta: Record<string, unknown> | null | undefined,
    resolvedProjectId?: string
): string {
    const r = resolveMemoryScopeMeta(meta, resolvedProjectId);
    const scope = r.scope === 'personal' ? '' : r.scope;
    const activity = r.isActivity ? '1' : '0';
    // Treat active/disputed/invalidated/superseded/frozen distinctly so a
    // healthy fact never merges with a disputed or invalidated one.
    const lineageBucket = r.lineageStatus || 'active';
    return `${scope}\0${r.projectId}\0${r.agentId}\0${activity}\0${lineageBucket}${r.visibility ? `\0${r.visibility}` : ''}`;
}

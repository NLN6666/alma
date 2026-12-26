/**
 * P2 Memory lineage store and recursive invalidation propagation.
 *
 * Mirrors server-go/internal/memories/lineage.go. Tables are created lazily
 * via ensureMemoryLineageTables() so schema.golden stays untouched.
 *
 * Supported relations (minimal closed loop):
 *   - derived_from: memory depends on a task_node, archive, evidence, or parent memory
 *   - supersedes:   memory replaces an older memory (marks target 'superseded')
 *   - contradicts:  memory conflicts with an existing memory (marks target 'disputed')
 */
import type Database from 'better-sqlite3';
import { randomBytes } from 'node:crypto';
import type { MemoryLineageRelation, MemoryLineageSourceKind, MemoryMetadata } from './database-schema';

export type { MemoryLineageRelation, MemoryLineageSourceKind };

export interface MemoryLineageEdge {
    id: string;
    memoryId: string;
    sourceKind: MemoryLineageSourceKind;
    sourceId: string;
    relation: MemoryLineageRelation;
    projectId: string | null;
    note: string | null;
    createdAt: string;
}

export interface AddLineageEdgeInput {
    memoryId: string;
    sourceKind: MemoryLineageSourceKind;
    sourceId: string;
    relation: MemoryLineageRelation;
    projectId?: string | null;
    note?: string | null;
}

export interface PropagateInvalidationInput {
    sourceKind: MemoryLineageSourceKind;
    sourceId: string;
    reason?: string;
    status?: 'invalidated' | 'frozen' | 'disputed';
}

const VALID_RELATIONS = new Set<string>(['derived_from', 'supersedes', 'contradicts']);
const VALID_SOURCE_KINDS = new Set<string>(['task_node', 'memory', 'archive', 'evidence']);
const ensuredDbs = new WeakSet<object>();

export function ensureMemoryLineageTables(sqlite: Database.Database): void {
    if (ensuredDbs.has(sqlite)) return;
    sqlite.exec(`
        CREATE TABLE IF NOT EXISTS memory_lineage_edges (
            id TEXT PRIMARY KEY,
            memory_id TEXT NOT NULL,
            source_kind TEXT NOT NULL,
            source_id TEXT NOT NULL,
            relation TEXT NOT NULL,
            project_id TEXT,
            note TEXT,
            created_at TEXT NOT NULL
        );
        CREATE INDEX IF NOT EXISTS idx_memory_lineage_memory ON memory_lineage_edges(memory_id);
        CREATE INDEX IF NOT EXISTS idx_memory_lineage_source ON memory_lineage_edges(source_kind, source_id);
        CREATE UNIQUE INDEX IF NOT EXISTS idx_memory_lineage_uniq ON memory_lineage_edges(memory_id, source_kind, source_id, relation);
    `);
    ensuredDbs.add(sqlite);
}

function newEdgeId(): string {
    return `ml_${Date.now().toString(36)}_${randomBytes(4).toString('hex')}`;
}

function parseMeta(raw: string | null | undefined): MemoryMetadata {
    if (!raw) return {};
    try {
        const parsed = JSON.parse(raw);
        return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? (parsed as MemoryMetadata) : {};
    } catch {
        return {};
    }
}

function patchMemoryMetadata(sqlite: Database.Database, memoryId: string, patch: Partial<MemoryMetadata>, now: string): boolean {
    const row = sqlite.prepare('SELECT metadata FROM memories WHERE id = ?').get(memoryId) as { metadata: string } | undefined;
    if (!row) return false;
    const next: MemoryMetadata = { ...parseMeta(row.metadata), ...patch };
    sqlite.prepare('UPDATE memories SET metadata = ?, updated_at = ? WHERE id = ?').run(JSON.stringify(next), now, memoryId);
    return true;
}

function rowToEdge(row: Record<string, unknown>): MemoryLineageEdge {
    return {
        id: String(row.id ?? ''),
        memoryId: String(row.memory_id ?? ''),
        sourceKind: String(row.source_kind ?? 'evidence') as MemoryLineageSourceKind,
        sourceId: String(row.source_id ?? ''),
        relation: String(row.relation ?? 'derived_from') as MemoryLineageRelation,
        projectId: typeof row.project_id === 'string' && row.project_id ? row.project_id : null,
        note: typeof row.note === 'string' && row.note ? row.note : null,
        createdAt: String(row.created_at ?? ''),
    };
}

export function addLineageEdge(sqlite: Database.Database, input: AddLineageEdgeInput): MemoryLineageEdge {
    ensureMemoryLineageTables(sqlite);
    const memoryId = input.memoryId.trim();
    const sourceId = input.sourceId.trim();
    if (!memoryId) throw new Error('memoryId is required');
    if (!sourceId) throw new Error('sourceId is required');
    if (!VALID_SOURCE_KINDS.has(input.sourceKind)) throw new Error(`invalid sourceKind: ${input.sourceKind}`);
    if (!VALID_RELATIONS.has(input.relation)) throw new Error(`invalid relation: ${input.relation}`);

    const now = new Date().toISOString();
    const tx = sqlite.transaction(() => {
        const existing = sqlite
            .prepare(
                `SELECT id, memory_id, source_kind, source_id, relation, project_id, note, created_at
                 FROM memory_lineage_edges
                 WHERE memory_id = ? AND source_kind = ? AND source_id = ? AND relation = ?`
            )
            .get(memoryId, input.sourceKind, sourceId, input.relation) as Record<string, unknown> | undefined;

        let edge: MemoryLineageEdge;
        if (existing) {
            edge = rowToEdge(existing);
        } else {
            const id = newEdgeId();
            sqlite
                .prepare(
                    `INSERT INTO memory_lineage_edges (id, memory_id, source_kind, source_id, relation, project_id, note, created_at)
                     VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
                )
                .run(id, memoryId, input.sourceKind, sourceId, input.relation, input.projectId ?? null, input.note ?? null, now);
            edge = {
                id,
                memoryId,
                sourceKind: input.sourceKind,
                sourceId,
                relation: input.relation,
                projectId: input.projectId ?? null,
                note: input.note ?? null,
                createdAt: now,
            };
        }

        if (input.relation === 'supersedes' && input.sourceKind === 'memory' && sourceId !== memoryId) {
            patchMemoryMetadata(sqlite, sourceId, { lineageStatus: 'superseded', supersededBy: memoryId }, now);
        } else if (input.relation === 'contradicts' && input.sourceKind === 'memory' && sourceId !== memoryId) {
            patchMemoryMetadata(sqlite, sourceId, { lineageStatus: 'disputed' }, now);
        }
        return edge;
    });
    return tx();
}

/**
 * Parses CLI-style "<sourceKind>:<sourceId>" references. Defaults bare strings
 * without a known prefix to sourceKind = 'evidence'.
 */
export function parseLineageRef(raw: string): { sourceKind: MemoryLineageSourceKind; sourceId: string } {
    const trimmed = raw.trim();
    const colon = trimmed.indexOf(':');
    if (colon > 0) {
        const prefix = trimmed.slice(0, colon);
        const rest = trimmed.slice(colon + 1).trim();
        if (VALID_SOURCE_KINDS.has(prefix) && rest) {
            return { sourceKind: prefix as MemoryLineageSourceKind, sourceId: rest };
        }
    }
    return { sourceKind: 'evidence', sourceId: trimmed };
}

/**
 * Recursively finds every memory transitively derived from (sourceKind, sourceId)
 * and marks it invalidated/frozen/disputed inside a single transaction.
 */
export function propagateSourceInvalidation(
    sqlite: Database.Database,
    input: PropagateInvalidationInput
): { invalidatedMemoryIds: string[] } {
    ensureMemoryLineageTables(sqlite);
    const sourceId = input.sourceId.trim();
    if (!sourceId) return { invalidatedMemoryIds: [] };
    if (!VALID_SOURCE_KINDS.has(input.sourceKind)) throw new Error(`invalid sourceKind: ${input.sourceKind}`);
    const status = input.status ?? 'invalidated';
    const reason = input.reason?.trim() || `Source ${input.sourceKind}:${sourceId} ${status}`;
    const invalidatedBy = `${input.sourceKind}:${sourceId}`;
    const now = new Date().toISOString();

    const tx = sqlite.transaction(() => {
        const rows = sqlite
            .prepare(
                `WITH RECURSIVE impacted(memory_id, depth) AS (
                    SELECT memory_id, 1
                    FROM memory_lineage_edges
                    WHERE source_kind = ? AND source_id = ? AND relation = 'derived_from'
                    UNION
                    SELECT e.memory_id, i.depth + 1
                    FROM memory_lineage_edges e
                    JOIN impacted i ON e.source_kind = 'memory' AND e.source_id = i.memory_id
                    WHERE e.relation = 'derived_from' AND i.depth < 16
                )
                SELECT DISTINCT memory_id FROM impacted`
            )
            .all(input.sourceKind, sourceId) as Array<{ memory_id: string }>;

        const ids = new Set<string>(rows.map(r => r.memory_id));
        if (input.sourceKind === 'memory') {
            ids.add(sourceId);
        }

        const updated: string[] = [];
        for (const memId of ids) {
            if (
                patchMemoryMetadata(
                    sqlite,
                    memId,
                    {
                        lineageStatus: status,
                        invalidatedBy,
                        invalidatedAt: now,
                        invalidationReason: reason,
                    },
                    now
                )
            ) {
                updated.push(memId);
            }
        }
        return updated;
    });

    return { invalidatedMemoryIds: tx() };
}

export function verifyMemoryLineage(sqlite: Database.Database, memoryId: string, verifiedBy: string, note?: string): boolean {
    const id = memoryId.trim();
    if (!id) return false;
    const now = new Date().toISOString();
    return patchMemoryMetadata(
        sqlite,
        id,
        {
            lineageStatus: 'active',
            verifiedBy: verifiedBy.trim() || 'manual',
            invalidatedBy: undefined,
            invalidatedAt: undefined,
            invalidationReason: note?.trim() || undefined,
        },
        now
    );
}

export function getMemoryLineage(
    sqlite: Database.Database,
    memoryId: string
): {
    memoryId: string;
    status: string;
    incoming: MemoryLineageEdge[];
    outgoing: MemoryLineageEdge[];
    impactedDownstream: string[];
} {
    ensureMemoryLineageTables(sqlite);
    const id = memoryId.trim();
    const row = sqlite.prepare('SELECT metadata FROM memories WHERE id = ?').get(id) as { metadata: string } | undefined;
    const meta = parseMeta(row?.metadata);

    const incomingRows = sqlite
        .prepare(
            `SELECT id, memory_id, source_kind, source_id, relation, project_id, note, created_at
             FROM memory_lineage_edges
             WHERE memory_id = ?
             ORDER BY created_at ASC`
        )
        .all(id) as Array<Record<string, unknown>>;

    const outgoingRows = sqlite
        .prepare(
            `SELECT id, memory_id, source_kind, source_id, relation, project_id, note, created_at
             FROM memory_lineage_edges
             WHERE source_kind = 'memory' AND source_id = ?
             ORDER BY created_at ASC`
        )
        .all(id) as Array<Record<string, unknown>>;

    const downstreamRows = sqlite
        .prepare(
            `WITH RECURSIVE impacted(memory_id, depth) AS (
                SELECT memory_id, 1
                FROM memory_lineage_edges
                WHERE source_kind = 'memory' AND source_id = ? AND relation = 'derived_from'
                UNION
                SELECT e.memory_id, i.depth + 1
                FROM memory_lineage_edges e
                JOIN impacted i ON e.source_kind = 'memory' AND e.source_id = i.memory_id
                WHERE e.relation = 'derived_from' AND i.depth < 16
            )
            SELECT DISTINCT memory_id FROM impacted WHERE memory_id != ?`
        )
        .all(id, id) as Array<{ memory_id: string }>;

    return {
        memoryId: id,
        status: typeof meta.lineageStatus === 'string' && meta.lineageStatus ? meta.lineageStatus : 'active',
        incoming: incomingRows.map(rowToEdge),
        outgoing: outgoingRows.map(rowToEdge),
        impactedDownstream: downstreamRows.map(r => r.memory_id),
    };
}

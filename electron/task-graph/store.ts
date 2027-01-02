/**
 * SQLite store for structured task/experiment graphs (P1).
 *
 * Mirrors server-go/internal/taskgraph/store.go. Tables are created lazily
 * via ensureTaskGraphTables() so schema.golden stays untouched.
 *
 * Database rows are the single source of truth; Mermaid text is always
 * rendered deterministically from them via shared/lib/taskGraphMermaid.ts.
 */
import * as fs from 'node:fs';
import type Database from 'better-sqlite3';
import { localCompactionArchivePath } from '../compaction-archive';
import { propagateSourceInvalidation } from '../memory-lineage';
import {
    formatTaskGraphContext,
    renderTaskGraphMermaid,
    VALID_EDGE_RELATIONS,
    VALID_NODE_STATUSES,
    VALID_NODE_TYPES,
    type TaskEdgeRelation,
    type TaskEvidenceRef,
    type TaskGraphEdge,
    type TaskGraphNode,
    type TaskGraphSnapshot,
    type TaskNodeStatus,
    type TaskNodeType,
} from '../../shared/lib/taskGraphMermaid';

export type { TaskGraphNode, TaskGraphEdge, TaskGraphSnapshot, TaskEvidenceRef };

export class TaskGraphError extends Error {
    constructor(
        readonly status: number,
        readonly code: string,
        message: string
    ) {
        super(message);
    }
}

export interface UpsertTaskNodeInput {
    graphId: string;
    id: string;
    scope?: 'personal' | 'project' | 'swarm' | 'team';
    projectId?: string | null;
    swarmId?: string | null;
    threadId?: string | null;
    agentId?: string | null;
    type?: TaskNodeType;
    title?: string;
    status?: TaskNodeStatus;
    expect?: string | null;
    actual?: string | null;
    summary?: string | null;
    evidence?: Array<TaskEvidenceRef | string>;
    allowPromotion?: boolean;
    needsReverify?: boolean;
    updatedBy?: string | null;
    expectedRevision?: number;
    dependsOn?: string[];
    derivedFrom?: string[];
    contradicts?: string[];
    supersedes?: string[];
    verifies?: string[];
}

const ensuredDbs = new WeakSet<object>();

export function ensureTaskGraphTables(sqlite: Database.Database): void {
    if (ensuredDbs.has(sqlite)) return;
    sqlite.exec(`
        CREATE TABLE IF NOT EXISTS task_graph_meta (
            graph_id TEXT PRIMARY KEY,
            scope TEXT NOT NULL DEFAULT 'project',
            project_id TEXT,
            swarm_id TEXT,
            revision INTEGER NOT NULL DEFAULT 0,
            updated_at TEXT NOT NULL
        );
        CREATE TABLE IF NOT EXISTS task_graph_nodes (
            graph_id TEXT NOT NULL,
            id TEXT NOT NULL,
            scope TEXT NOT NULL DEFAULT 'project',
            project_id TEXT,
            swarm_id TEXT,
            thread_id TEXT,
            agent_id TEXT,
            type TEXT NOT NULL DEFAULT 'task',
            title TEXT NOT NULL,
            status TEXT NOT NULL DEFAULT 'pending',
            expect_text TEXT,
            actual_text TEXT,
            summary_text TEXT,
            evidence_json TEXT NOT NULL DEFAULT '[]',
            revision INTEGER NOT NULL DEFAULT 1,
            allow_promotion INTEGER NOT NULL DEFAULT 0,
            needs_reverify INTEGER NOT NULL DEFAULT 0,
            updated_by TEXT,
            created_at TEXT NOT NULL,
            updated_at TEXT NOT NULL,
            PRIMARY KEY (graph_id, id)
        );
        CREATE INDEX IF NOT EXISTS idx_task_graph_nodes_project ON task_graph_nodes(project_id);
        CREATE INDEX IF NOT EXISTS idx_task_graph_nodes_swarm ON task_graph_nodes(swarm_id);
        CREATE TABLE IF NOT EXISTS task_graph_edges (
            graph_id TEXT NOT NULL,
            from_node_id TEXT NOT NULL,
            to_node_id TEXT NOT NULL,
            relation TEXT NOT NULL,
            note TEXT,
            created_at TEXT NOT NULL,
            PRIMARY KEY (graph_id, from_node_id, to_node_id, relation)
        );
        CREATE INDEX IF NOT EXISTS idx_task_graph_edges_to ON task_graph_edges(graph_id, to_node_id);
    `);
    ensuredDbs.add(sqlite);
}

function parseEvidence(raw: unknown): TaskEvidenceRef[] {
    if (!raw) return [];
    let arr: unknown[] = [];
    if (typeof raw === 'string') {
        try {
            const parsed = JSON.parse(raw);
            if (Array.isArray(parsed)) arr = parsed;
        } catch {
            return [];
        }
    } else if (Array.isArray(raw)) {
        arr = raw;
    }
    const out: TaskEvidenceRef[] = [];
    arr.forEach((item, idx) => {
        if (typeof item === 'string') {
            const ref = item.trim();
            if (!ref) return;
            const kind: TaskEvidenceRef['kind'] = ref.startsWith('#')
                ? 'post'
                : localCompactionArchivePath(ref)
                  ? 'archive'
                  : 'report';
            out.push({ id: `ev-${idx + 1}`, kind, ref });
            return;
        }
        if (!item || typeof item !== 'object') return;
        const o = item as Record<string, unknown>;
        const ref = typeof o.ref === 'string' ? o.ref.trim() : '';
        if (!ref) return;
        const id = typeof o.id === 'string' && o.id.trim() ? o.id.trim() : `ev-${idx + 1}`;
        const kind = typeof o.kind === 'string' ? (o.kind as TaskEvidenceRef['kind']) : undefined;
        const note = typeof o.note === 'string' && o.note.trim() ? o.note.trim() : undefined;
        out.push({ id, ref, ...(kind ? { kind } : {}), ...(note ? { note } : {}) });
    });
    return out;
}

function rowToNode(r: Record<string, unknown>): TaskGraphNode {
    return {
        graphId: String(r.graph_id ?? ''),
        id: String(r.id ?? ''),
        scope: (String(r.scope ?? 'project') as TaskGraphNode['scope']) || 'project',
        projectId: typeof r.project_id === 'string' && r.project_id ? r.project_id : null,
        swarmId: typeof r.swarm_id === 'string' && r.swarm_id ? r.swarm_id : null,
        threadId: typeof r.thread_id === 'string' && r.thread_id ? r.thread_id : null,
        agentId: typeof r.agent_id === 'string' && r.agent_id ? r.agent_id : null,
        type: (VALID_NODE_TYPES.has(String(r.type)) ? String(r.type) : 'task') as TaskNodeType,
        title: String(r.title ?? ''),
        status: (VALID_NODE_STATUSES.has(String(r.status)) ? String(r.status) : 'pending') as TaskNodeStatus,
        expect: typeof r.expect_text === 'string' ? r.expect_text : null,
        actual: typeof r.actual_text === 'string' ? r.actual_text : null,
        summary: typeof r.summary_text === 'string' ? r.summary_text : null,
        evidence: parseEvidence(r.evidence_json),
        revision: Number(r.revision ?? 1),
        allowPromotion: Boolean(r.allow_promotion),
        needsReverify: Boolean(r.needs_reverify),
        updatedBy: typeof r.updated_by === 'string' && r.updated_by ? r.updated_by : null,
        createdAt: String(r.created_at ?? ''),
        updatedAt: String(r.updated_at ?? ''),
    };
}

function rowToEdge(r: Record<string, unknown>): TaskGraphEdge {
    return {
        graphId: String(r.graph_id ?? ''),
        fromNodeId: String(r.from_node_id ?? ''),
        toNodeId: String(r.to_node_id ?? ''),
        relation: (VALID_EDGE_RELATIONS.has(String(r.relation)) ? String(r.relation) : 'depends_on') as TaskEdgeRelation,
        note: typeof r.note === 'string' && r.note ? r.note : null,
        createdAt: String(r.created_at ?? ''),
    };
}

function bumpGraphRevision(
    sqlite: Database.Database,
    graphId: string,
    scope: string,
    projectId: string | null,
    swarmId: string | null,
    now: string
): number {
    const existing = sqlite
        .prepare('SELECT revision FROM task_graph_meta WHERE graph_id = ?')
        .get(graphId) as { revision: number } | undefined;
    const nextRev = (existing?.revision ?? 0) + 1;
    if (existing) {
        sqlite
            .prepare('UPDATE task_graph_meta SET revision = ?, updated_at = ?, project_id = COALESCE(?, project_id), swarm_id = COALESCE(?, swarm_id) WHERE graph_id = ?')
            .run(nextRev, now, projectId, swarmId, graphId);
    } else {
        sqlite
            .prepare('INSERT INTO task_graph_meta (graph_id, scope, project_id, swarm_id, revision, updated_at) VALUES (?, ?, ?, ?, ?, ?)')
            .run(graphId, scope, projectId, swarmId, nextRev, now);
    }
    return nextRev;
}

export function upsertTaskNode(
    sqlite: Database.Database,
    input: UpsertTaskNodeInput
): {
    node: TaskGraphNode;
    revision: number;
    reverifyNodes: string[];
    invalidatedMemoryIds: string[];
} {
    ensureTaskGraphTables(sqlite);
    const graphId = String(input.graphId ?? '').trim();
    const id = String(input.id ?? '').trim();
    if (!graphId) throw new TaskGraphError(400, 'bad_graph', 'graphId is required');
    if (!id) throw new TaskGraphError(400, 'bad_node', 'node id is required');
    if (input.type && !VALID_NODE_TYPES.has(input.type)) throw new TaskGraphError(400, 'bad_type', `invalid node type: ${input.type}`);
    if (input.status && !VALID_NODE_STATUSES.has(input.status)) throw new TaskGraphError(400, 'bad_status', `invalid node status: ${input.status}`);

    const now = new Date().toISOString();
    let reverifyNodes: string[] = [];
    let invalidatedMemoryIds: string[] = [];

    const tx = sqlite.transaction(() => {
        const prevRow = sqlite
            .prepare('SELECT * FROM task_graph_nodes WHERE graph_id = ? AND id = ?')
            .get(graphId, id) as Record<string, unknown> | undefined;
        const prev = prevRow ? rowToNode(prevRow) : null;

        if (input.expectedRevision !== undefined && prev && prev.revision !== input.expectedRevision) {
            throw new TaskGraphError(
                409,
                'revision_conflict',
                `node ${id} is at revision ${prev.revision}, expected ${input.expectedRevision}`
            );
        }

        const scope = input.scope ?? prev?.scope ?? (input.swarmId ? 'swarm' : 'project');
        const projectId = input.projectId !== undefined ? input.projectId : (prev?.projectId ?? null);
        const swarmId = input.swarmId !== undefined ? input.swarmId : (prev?.swarmId ?? null);
        const rev = bumpGraphRevision(sqlite, graphId, scope, projectId, swarmId, now);

        const node: TaskGraphNode = {
            graphId,
            id,
            scope,
            projectId,
            swarmId,
            threadId: input.threadId !== undefined ? input.threadId : (prev?.threadId ?? null),
            agentId: input.agentId !== undefined ? input.agentId : (prev?.agentId ?? null),
            type: input.type ?? prev?.type ?? 'task',
            title: input.title !== undefined && input.title.trim() ? input.title.trim() : (prev?.title ?? id),
            status: input.status ?? prev?.status ?? 'pending',
            expect: input.expect !== undefined ? input.expect : (prev?.expect ?? null),
            actual: input.actual !== undefined ? input.actual : (prev?.actual ?? null),
            summary: input.summary !== undefined ? input.summary : (prev?.summary ?? null),
            evidence: input.evidence !== undefined ? parseEvidence(input.evidence) : (prev?.evidence ?? []),
            revision: rev,
            allowPromotion: input.allowPromotion !== undefined ? Boolean(input.allowPromotion) : (prev?.allowPromotion ?? false),
            needsReverify: input.needsReverify !== undefined ? Boolean(input.needsReverify) : (prev?.needsReverify ?? false),
            updatedBy: input.updatedBy !== undefined ? input.updatedBy : (prev?.updatedBy ?? null),
            createdAt: prev?.createdAt ?? now,
            updatedAt: now,
        };

        sqlite
            .prepare(
                `INSERT INTO task_graph_nodes (
                    graph_id, id, scope, project_id, swarm_id, thread_id, agent_id,
                    type, title, status, expect_text, actual_text, summary_text,
                    evidence_json, revision, allow_promotion, needs_reverify, updated_by,
                    created_at, updated_at
                ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(graph_id, id) DO UPDATE SET
                    scope = excluded.scope,
                    project_id = excluded.project_id,
                    swarm_id = excluded.swarm_id,
                    thread_id = excluded.thread_id,
                    agent_id = excluded.agent_id,
                    type = excluded.type,
                    title = excluded.title,
                    status = excluded.status,
                    expect_text = excluded.expect_text,
                    actual_text = excluded.actual_text,
                    summary_text = excluded.summary_text,
                    evidence_json = excluded.evidence_json,
                    revision = excluded.revision,
                    allow_promotion = excluded.allow_promotion,
                    needs_reverify = excluded.needs_reverify,
                    updated_by = excluded.updated_by,
                    updated_at = excluded.updated_at`
            )
            .run(
                node.graphId,
                node.id,
                node.scope,
                node.projectId,
                node.swarmId,
                node.threadId,
                node.agentId,
                node.type,
                node.title,
                node.status,
                node.expect,
                node.actual,
                node.summary,
                JSON.stringify(node.evidence),
                node.revision,
                node.allowPromotion ? 1 : 0,
                node.needsReverify ? 1 : 0,
                node.updatedBy,
                node.createdAt,
                node.updatedAt
            );

        const replaceEdges = (relation: TaskEdgeRelation, targets: string[] | undefined) => {
            if (!targets) return;
            sqlite.prepare('DELETE FROM task_graph_edges WHERE graph_id = ? AND from_node_id = ? AND relation = ?').run(graphId, id, relation);
            const ins = sqlite.prepare(
                'INSERT OR IGNORE INTO task_graph_edges (graph_id, from_node_id, to_node_id, relation, note, created_at) VALUES (?, ?, ?, ?, ?, ?)'
            );
            for (const t of targets) {
                const target = String(t ?? '').trim();
                if (target && target !== id) ins.run(graphId, id, target, relation, null, now);
            }
        };
        replaceEdges('depends_on', input.dependsOn);
        replaceEdges('derived_from', input.derivedFrom);
        replaceEdges('contradicts', input.contradicts);
        replaceEdges('supersedes', input.supersedes);
        replaceEdges('verifies', input.verifies);

        // Cascade when a node is rejected or invalidated.
        if (node.status === 'rejected' || node.status === 'invalidated') {
            const downstream = sqlite
                .prepare(
                    `WITH RECURSIVE impacted(node_id, depth) AS (
                        SELECT from_node_id, 1
                        FROM task_graph_edges
                        WHERE graph_id = ? AND to_node_id = ? AND relation IN ('depends_on', 'derived_from')
                        UNION
                        SELECT e.from_node_id, i.depth + 1
                        FROM task_graph_edges e
                        JOIN impacted i ON e.graph_id = ? AND e.to_node_id = i.node_id
                        WHERE e.relation IN ('depends_on', 'derived_from') AND i.depth < 16
                    )
                    SELECT DISTINCT node_id FROM impacted WHERE node_id != ?`
                )
                .all(graphId, id, graphId, id) as Array<{ node_id: string }>;

            for (const d of downstream) {
                const res = sqlite
                    .prepare(
                        `UPDATE task_graph_nodes
                         SET needs_reverify = 1, revision = ?, updated_at = ?
                         WHERE graph_id = ? AND id = ? AND status IN ('done', 'in_progress')`
                    )
                    .run(rev, now, graphId, d.node_id);
                if (res.changes > 0) reverifyNodes.push(d.node_id);
            }
        }

        return { node, rev };
    });

    const { node, rev } = tx.immediate();

    if (node.status === 'rejected' || node.status === 'invalidated') {
        const reason = node.actual || node.summary || `Node ${node.id} ${node.status}`;
        invalidatedMemoryIds = propagateSourceInvalidation(sqlite, {
            sourceKind: 'task_node',
            sourceId: `${graphId}:${node.id}`,
            reason,
            status: 'invalidated',
        }).invalidatedMemoryIds;
    }

    return { node, revision: rev, reverifyNodes, invalidatedMemoryIds };
}

export function upsertTaskEdge(
    sqlite: Database.Database,
    input: { graphId: string; fromNodeId: string; toNodeId: string; relation: TaskEdgeRelation; note?: string | null; remove?: boolean }
): { revision: number } {
    ensureTaskGraphTables(sqlite);
    const graphId = String(input.graphId ?? '').trim();
    const fromNodeId = String(input.fromNodeId ?? '').trim();
    const toNodeId = String(input.toNodeId ?? '').trim();
    if (!graphId || !fromNodeId || !toNodeId) {
        throw new TaskGraphError(400, 'bad_edge', 'graphId, fromNodeId, and toNodeId are required');
    }
    if (!VALID_EDGE_RELATIONS.has(input.relation)) {
        throw new TaskGraphError(400, 'bad_relation', `invalid relation: ${input.relation}`);
    }
    const now = new Date().toISOString();
    const tx = sqlite.transaction(() => {
        if (input.remove) {
            sqlite
                .prepare('DELETE FROM task_graph_edges WHERE graph_id = ? AND from_node_id = ? AND to_node_id = ? AND relation = ?')
                .run(graphId, fromNodeId, toNodeId, input.relation);
        } else {
            sqlite
                .prepare(
                    `INSERT INTO task_graph_edges (graph_id, from_node_id, to_node_id, relation, note, created_at)
                     VALUES (?, ?, ?, ?, ?, ?)
                     ON CONFLICT(graph_id, from_node_id, to_node_id, relation) DO UPDATE SET note = excluded.note`
                )
                .run(graphId, fromNodeId, toNodeId, input.relation, input.note ?? null, now);
        }
        return bumpGraphRevision(sqlite, graphId, 'project', null, null, now);
    });
    return { revision: tx.immediate() };
}

export function getTaskGraph(
    sqlite: Database.Database,
    query: { graphId?: string; swarmId?: string; projectId?: string; sinceRevision?: number }
): TaskGraphSnapshot & { mermaid: string; context: string } {
    ensureTaskGraphTables(sqlite);
    let graphId = (query.graphId || '').trim();
    if (!graphId && query.swarmId) graphId = query.swarmId.trim();
    if (!graphId && query.projectId) graphId = `proj_${query.projectId.trim()}`;
    if (!graphId) throw new TaskGraphError(400, 'bad_graph', 'graphId, swarmId, or projectId is required');

    const meta = sqlite.prepare('SELECT * FROM task_graph_meta WHERE graph_id = ?').get(graphId) as Record<string, unknown> | undefined;
    if (query.projectId && meta?.project_id && String(meta.project_id) !== query.projectId.trim()) {
        throw new TaskGraphError(403, 'forbidden_project', 'graph belongs to a different project');
    }

    const nodeRows = sqlite
        .prepare('SELECT * FROM task_graph_nodes WHERE graph_id = ? ORDER BY id ASC')
        .all(graphId) as Array<Record<string, unknown>>;
    const edgeRows = sqlite
        .prepare('SELECT * FROM task_graph_edges WHERE graph_id = ? ORDER BY relation ASC, from_node_id ASC, to_node_id ASC')
        .all(graphId) as Array<Record<string, unknown>>;

    const nodes = nodeRows.map(rowToNode);
    const edges = edgeRows.map(rowToEdge);
    const revision = Number(meta?.revision ?? 0);
    const since = typeof query.sinceRevision === 'number' && Number.isFinite(query.sinceRevision) ? query.sinceRevision : undefined;
    const changedNodes = since !== undefined ? nodes.filter(n => n.revision > since) : nodes;

    const snap: TaskGraphSnapshot = {
        graphId,
        scope: typeof meta?.scope === 'string' ? meta.scope : undefined,
        projectId: typeof meta?.project_id === 'string' ? meta.project_id : (query.projectId ?? null),
        swarmId: typeof meta?.swarm_id === 'string' ? meta.swarm_id : (query.swarmId ?? null),
        revision,
        nodes,
        edges,
        changedNodes,
    };
    return {
        ...snap,
        mermaid: renderTaskGraphMermaid(nodes, edges),
        context: formatTaskGraphContext(snap, { sinceRevision: since }),
    };
}

export function getTaskNodeEvidence(
    sqlite: Database.Database,
    graphId: string,
    nodeId: string
): {
    node: TaskGraphNode;
    resolvedEvidence: Array<TaskEvidenceRef & { exists?: boolean; excerpt?: string }>;
} {
    ensureTaskGraphTables(sqlite);
    const row = sqlite
        .prepare('SELECT * FROM task_graph_nodes WHERE graph_id = ? AND id = ?')
        .get(graphId.trim(), nodeId.trim()) as Record<string, unknown> | undefined;
    if (!row) throw new TaskGraphError(404, 'node_not_found', `no node ${nodeId} in graph ${graphId}`);
    const node = rowToNode(row);
    const resolvedEvidence = node.evidence.map(ev => {
        // Safely allow reading local compaction archive files ONLY (no arbitrary host file access).
        const archivePath = localCompactionArchivePath(ev.ref);
        if (archivePath) {
            try {
                if (fs.existsSync(archivePath)) {
                    const text = fs.readFileSync(archivePath, 'utf8');
                    return { ...ev, exists: true, excerpt: text.slice(0, 2000) };
                }
                return { ...ev, exists: false };
            } catch {
                return { ...ev, exists: false };
            }
        }
        return { ...ev };
    });
    return { node, resolvedEvidence };
}

/**
 * Mirrors an entire Swarm graph snapshot into SQLite so cross-session queries
 * and memory lineage invalidations stay unified.
 */
export function syncSwarmGraphToSqlite(
    sqlite: Database.Database,
    swarmId: string,
    projectId: string | null,
    graph: { revision: number; nodes: TaskGraphNode[]; edges: TaskGraphEdge[] }
): void {
    ensureTaskGraphTables(sqlite);
    const now = new Date().toISOString();
    const tx = sqlite.transaction(() => {
        sqlite
            .prepare(
                `INSERT INTO task_graph_meta (graph_id, scope, project_id, swarm_id, revision, updated_at)
                 VALUES (?, 'swarm', ?, ?, ?, ?)
                 ON CONFLICT(graph_id) DO UPDATE SET project_id = COALESCE(excluded.project_id, project_id), revision = excluded.revision, updated_at = excluded.updated_at`
            )
            .run(swarmId, projectId, swarmId, graph.revision, now);

        const insNode = sqlite.prepare(
            `INSERT INTO task_graph_nodes (
                graph_id, id, scope, project_id, swarm_id, thread_id, agent_id,
                type, title, status, expect_text, actual_text, summary_text,
                evidence_json, revision, allow_promotion, needs_reverify, updated_by,
                created_at, updated_at
            ) VALUES (?, ?, 'swarm', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
            ON CONFLICT(graph_id, id) DO UPDATE SET
                project_id = excluded.project_id,
                agent_id = excluded.agent_id,
                type = excluded.type,
                title = excluded.title,
                status = excluded.status,
                expect_text = excluded.expect_text,
                actual_text = excluded.actual_text,
                summary_text = excluded.summary_text,
                evidence_json = excluded.evidence_json,
                revision = excluded.revision,
                allow_promotion = excluded.allow_promotion,
                needs_reverify = excluded.needs_reverify,
                updated_by = excluded.updated_by,
                updated_at = excluded.updated_at`
        );
        for (const n of graph.nodes) {
            insNode.run(
                swarmId,
                n.id,
                projectId,
                swarmId,
                n.threadId ?? null,
                n.agentId ?? null,
                n.type,
                n.title,
                n.status,
                n.expect ?? null,
                n.actual ?? null,
                n.summary ?? null,
                JSON.stringify(n.evidence ?? []),
                n.revision,
                n.allowPromotion ? 1 : 0,
                n.needsReverify ? 1 : 0,
                n.updatedBy ?? null,
                n.createdAt || now,
                n.updatedAt || now
            );
        }

        sqlite.prepare('DELETE FROM task_graph_edges WHERE graph_id = ?').run(swarmId);
        const insEdge = sqlite.prepare(
            'INSERT OR IGNORE INTO task_graph_edges (graph_id, from_node_id, to_node_id, relation, note, created_at) VALUES (?, ?, ?, ?, ?, ?)'
        );
        for (const e of graph.edges) {
            insEdge.run(swarmId, e.fromNodeId, e.toNodeId, e.relation, e.note ?? null, e.createdAt || now);
        }
    });
    tx.immediate();

    for (const n of graph.nodes) {
        if (n.status === 'rejected' || n.status === 'invalidated') {
            propagateSourceInvalidation(sqlite, {
                sourceKind: 'task_node',
                sourceId: `${swarmId}:${n.id}`,
                reason: n.actual || n.summary || `Swarm node ${n.id} ${n.status}`,
                status: 'invalidated',
            });
        }
    }
}

import fs from 'node:fs';
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import type Database from 'better-sqlite3';
import { describe, expect, it } from 'vitest';

// node:sqlite (Node 22+) stands in for better-sqlite3, which is built for Electron.
const { DatabaseSync } = createRequire(import.meta.url)('node:sqlite') as {
    DatabaseSync: new (p: string) => {
        exec(sql: string): void;
        prepare(sql: string): { run(...args: unknown[]): { changes: number }; get(...args: unknown[]): unknown; all(...args: unknown[]): unknown[] };
    };
};

function openTestDb(): Database.Database {
    const raw = new DatabaseSync(':memory:');
    let sp = 0;
    const norm = (args: unknown[]) => args.map(a => (a === undefined ? null : a));
    const db = {
        exec: (sql: string) => raw.exec(sql),
        prepare: (sql: string) => {
            const stmt = raw.prepare(sql);
            return {
                run: (...args: unknown[]) => stmt.run(...norm(args)),
                get: (...args: unknown[]) => stmt.get(...norm(args)),
                all: (...args: unknown[]) => stmt.all(...norm(args)),
            };
        },
        transaction: <T extends (...args: unknown[]) => unknown>(fn: T) => {
            const run = (...args: Parameters<T>) => {
                const name = `sp_${++sp}`;
                raw.exec(`SAVEPOINT ${name}`);
                try {
                    const out = fn(...args);
                    raw.exec(`RELEASE SAVEPOINT ${name}`);
                    return out;
                } catch (err) {
                    raw.exec(`ROLLBACK TO SAVEPOINT ${name}`);
                    raw.exec(`RELEASE SAVEPOINT ${name}`);
                    throw err;
                }
            };
            return Object.assign(run, { immediate: run, deferred: run, exclusive: run });
        },
    };
    return db as unknown as Database.Database;
}
import { renderTaskGraphMermaid, type TaskGraphEdge, type TaskGraphNode } from '../shared/lib/taskGraphMermaid';
import { getTaskGraph, getTaskNodeEvidence, TaskGraphError, upsertTaskNode } from './task-graph/store';
import { addLineageEdge } from './memory-lineage';
import { SwarmService } from './swarm/swarm';

const vectorsPath = path.resolve(process.cwd(), 'shared/lib/testdata/task_graph_vectors.json');
const vectors = JSON.parse(fs.readFileSync(vectorsPath, 'utf8')) as {
    scenarios: Array<{ name: string; nodes: TaskGraphNode[]; edges: TaskGraphEdge[]; wantMermaid: string }>;
};

describe('taskGraphMermaid shared vectors', () => {
    for (const sc of vectors.scenarios) {
        it(`renders ${sc.name}`, () => {
            expect(renderTaskGraphMermaid(sc.nodes, sc.edges)).toBe(sc.wantMermaid);
        });
    }
});

describe('task-graph SQLite store & rejection cascade', () => {
    function makeDb() {
        const db = openTestDb();
        db.exec(`
            CREATE TABLE memories (
                id TEXT PRIMARY KEY,
                content TEXT NOT NULL,
                metadata TEXT NOT NULL,
                thread_id TEXT,
                message_id TEXT,
                user_id TEXT,
                created_at TEXT NOT NULL,
                updated_at TEXT NOT NULL
            );
        `);
        return db;
    }

    it('stores AquaGPT DAG, checks revision conflicts, and cascades rejection to downstream nodes and memories', () => {
        const db = makeDb();
        upsertTaskNode(db, { graphId: 'sw_aqua', id: 'N01', title: 'Vector baseline', type: 'task', status: 'done', agentId: 'agent-01' });
        upsertTaskNode(db, { graphId: 'sw_aqua', id: 'N03', title: 'Reranker experiment', type: 'experiment', status: 'in_progress', dependsOn: ['N01'], agentId: 'agent-02' });
        const n04 = upsertTaskNode(db, { graphId: 'sw_aqua', id: 'N04', title: 'Downstream on N03', type: 'experiment', status: 'done', dependsOn: ['N03'], agentId: 'agent-03' });

        // Optimistic lock conflict on stale revision
        expect(() =>
            upsertTaskNode(db, { graphId: 'sw_aqua', id: 'N04', title: 'Stale write', expectedRevision: n04.node.revision - 1 })
        ).toThrow(TaskGraphError);

        // Derived memory linked to N03
        db.prepare(`INSERT INTO memories (id, content, metadata, created_at, updated_at) VALUES ('m_n03', 'Reranker helps', '{"scope":"project","projectId":"aqua"}', '2026-12-26T00:00:00Z', '2026-12-26T00:00:00Z')`).run();
        addLineageEdge(db, { memoryId: 'm_n03', sourceKind: 'task_node', sourceId: 'sw_aqua:N03', relation: 'derived_from' });

        // Rejecting N03 flags N04 needsReverify and invalidates m_n03
        const rej = upsertTaskNode(db, {
            graphId: 'sw_aqua',
            id: 'N03',
            status: 'rejected',
            actual: 'Recall dropped 4%',
            evidence: [{ id: 'report-003', kind: 'report', ref: 'reports/rerank.md' }],
        });
        expect(rej.reverifyNodes).toEqual(['N04']);
        expect(rej.invalidatedMemoryIds).toEqual(['m_n03']);

        const snap = getTaskGraph(db, { graphId: 'sw_aqua', sinceRevision: n04.revision });
        expect(snap.mermaid).toContain('N03{{"N03 · Reranker experiment');
        expect(snap.context).toContain('Rejected / invalidated paths');
        expect(snap.changedNodes.map(n => n.id).sort()).toEqual(['N03', 'N04']);

        const ev = getTaskNodeEvidence(db, 'sw_aqua', 'N03');
        expect(ev.resolvedEvidence[0]?.id).toBe('report-003');
    });
});

describe('SwarmService structured task graph integration', () => {
    it('persists graph.json, exposes graph/evidence/snapshot, and injects context on worker add', async () => {
        const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'alma-swarm-graph-'));
        const started: string[] = [];
        const herdr = {
            online: () => true,
            snapshot: () => ({
                panes: [
                    { pane_id: 'p1', workspace_id: 'wa', agent: 'claude', agent_status: 'idle', cwd: dir },
                    { pane_id: 'p2', workspace_id: 'wa', agent: 'claude', agent_status: 'idle', cwd: dir },
                ],
            }),
            start: async (b: { text: string; pane?: string }) => {
                started.push(b.text);
                return { pane_id: b.pane || 'p2', workspace_id: 'wa', agent: 'claude' };
            },
            call: async () => ({}),
            join: () => () => {},
        };
        const svc = new SwarmService({ dir, herdr: () => herdr as any });
        try {
            await svc.add({ pane: 'p1', name: 'base', brief: 'build baseline' });
            const res = svc.upsertNode({
                pane: 'p1',
                id: 'N03',
                title: 'Reranker test',
                type: 'experiment',
                status: 'rejected',
                actual: 'worse than RRF',
                evidence: ['#1'],
            });
            expect(res.revision).toBe(1);

            const snap = svc.snapshot({ pane: 'p1' }) as { etag: string; graph: { revision: number; mermaid: string } | null };
            expect(snap.graph?.revision).toBe(1);
            expect(snap.etag).toContain('|g1|');

            const ev = svc.evidence({ pane: 'p1', node: 'N03' }) as { resolvedEvidence: Array<{ exists?: boolean; excerpt?: string }> };
            expect(ev.resolvedEvidence[0]?.exists).toBe(true);
            expect(ev.resolvedEvidence[0]?.excerpt).toContain('#1');

            // Adding a new worker injects the task graph Mermaid block automatically
            await svc.add({ pane: 'p1', name: 'rrf', brief: 'try RRF fusion' });
            expect(started.at(-1)).toContain('```mermaid');
            expect(started.at(-1)).toContain('N03');
        } finally {
            svc.stop();
            fs.rmSync(dir, { recursive: true, force: true });
        }
    });
});

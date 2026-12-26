import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import type Database from 'better-sqlite3';
import { describe, expect, it, vi } from 'vitest';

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
            return (...args: Parameters<T>) => {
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
        },
    };
    return db as unknown as Database.Database;
}
import {
    memoryAllowedInContext,
    memorySleepPartitionKey,
    resolveMemoryScopeMeta,
    type ProjectIsolationMode,
} from '../shared/lib/memoryScope';
import {
    addLineageEdge,
    getMemoryLineage,
    propagateSourceInvalidation,
    verifyMemoryLineage,
} from './memory-lineage';
import { mcpMemorySearch } from './mcpMemory';
import { mcpClientManager } from './mcp-client';

const vectorsPath = path.resolve(process.cwd(), 'shared/lib/testdata/memory_scope_vectors.json');
const vectors = JSON.parse(fs.readFileSync(vectorsPath, 'utf8')) as {
    allowCases: Array<{
        name: string;
        mem: { scope: string; projectId: string; agentId: string; visibility: string; lineageStatus: string; hasExplicitScope: boolean };
        ctx: {
            currentProjectId: string;
            onlyProject?: string;
            memProjectName?: string;
            agentId?: string;
            botScoped?: boolean;
            scopeFilter?: string;
            isolationMode: ProjectIsolationMode;
            includeCandidates?: boolean;
            includeInvalidated?: boolean;
        };
        want: boolean;
    }>;
    sleepKeyCases: Array<{
        name: string;
        meta: Record<string, unknown>;
        resolvedProjectId: string;
        want: string;
    }>;
};

describe('memoryScope shared vectors', () => {
    for (const tc of vectors.allowCases) {
        it(`allow: ${tc.name}`, () => {
            expect(memoryAllowedInContext(tc.mem, tc.ctx)).toBe(tc.want);
        });
    }
    for (const tc of vectors.sleepKeyCases) {
        it(`sleepKey: ${tc.name}`, () => {
            expect(memorySleepPartitionKey(tc.meta, tc.resolvedProjectId)).toBe(tc.want);
        });
    }
});

describe('memory lineage & recursive invalidation', () => {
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
        const ins = db.prepare(
            `INSERT INTO memories (id, content, metadata, created_at, updated_at) VALUES (?, ?, ?, '2026-12-26T00:00:00Z', '2026-12-26T00:00:00Z')`
        );
        ins.run('m1', 'Reranker boosts recall', JSON.stringify({ scope: 'project', projectId: 'aqua' }));
        ins.run('m2', 'Use reranker in prod', JSON.stringify({ scope: 'project', projectId: 'aqua' }));
        ins.run('m3', 'Unrelated personal preference', JSON.stringify({ scope: 'personal' }));
        return db;
    }

    it('propagates derived_from invalidation transitively without touching unrelated memories', () => {
        const db = makeDb();
        addLineageEdge(db, { memoryId: 'm1', sourceKind: 'task_node', sourceId: 'sw_aqua:N03', relation: 'derived_from' });
        addLineageEdge(db, { memoryId: 'm2', sourceKind: 'memory', sourceId: 'm1', relation: 'derived_from' });

        const res = propagateSourceInvalidation(db, {
            sourceKind: 'task_node',
            sourceId: 'sw_aqua:N03',
            reason: 'N03 rejected in blind test',
        });
        expect(res.invalidatedMemoryIds.sort()).toEqual(['m1', 'm2']);

        const metaOf = (id: string) =>
            JSON.parse((db.prepare('SELECT metadata FROM memories WHERE id = ?').get(id) as { metadata: string }).metadata);
        expect(metaOf('m1').lineageStatus).toBe('invalidated');
        expect(metaOf('m2').lineageStatus).toBe('invalidated');
        expect(metaOf('m3').lineageStatus).toBeUndefined();

        const lin = getMemoryLineage(db, 'm1');
        expect(lin.status).toBe('invalidated');
        expect(lin.impactedDownstream).toEqual(['m2']);

        expect(verifyMemoryLineage(db, 'm1', 'agent-01', 're-verified')).toBe(true);
        expect(metaOf('m1').lineageStatus).toBe('active');
        expect(metaOf('m1').verifiedBy).toBe('agent-01');
    });

    it('marks supersedes and contradicts targets accurately', () => {
        const db = makeDb();
        addLineageEdge(db, { memoryId: 'm2', sourceKind: 'memory', sourceId: 'm1', relation: 'supersedes' });
        const meta1 = JSON.parse((db.prepare('SELECT metadata FROM memories WHERE id = ?').get('m1') as { metadata: string }).metadata);
        expect(meta1.lineageStatus).toBe('superseded');
        expect(meta1.supersededBy).toBe('m2');

        addLineageEdge(db, { memoryId: 'm2', sourceKind: 'memory', sourceId: 'm3', relation: 'contradicts' });
        const meta3 = JSON.parse((db.prepare('SELECT metadata FROM memories WHERE id = ?').get('m3') as { metadata: string }).metadata);
        expect(meta3.lineageStatus).toBe('disputed');
        expect(resolveMemoryScopeMeta(meta3).lineageStatus).toBe('disputed');
    });
});

describe('MCP memory project_only guard', () => {
    it('blocks unscoped external MCP search in project_only mode', async () => {
        const spyTools = vi.spyOn(mcpClientManager, 'getServerTools').mockReturnValue([
            { name: 'memory_search', inputSchema: { properties: { query: { type: 'string' } } } },
        ] as any);
        const spyCall = vi.spyOn(mcpClientManager, 'callTool').mockResolvedValue({ content: [{ type: 'text', text: 'secret' }] } as any);
        try {
            const out = await mcpMemorySearch('ext', 'q', 5, 1000, { projectId: 'aqua', isolationMode: 'project_only' });
            expect(out).toEqual([]);
            expect(spyCall).not.toHaveBeenCalled();
        } finally {
            spyTools.mockRestore();
            spyCall.mockRestore();
        }
    });

    it('forwards project_id when the MCP tool supports it', async () => {
        const spyTools = vi.spyOn(mcpClientManager, 'getServerTools').mockReturnValue([
            { name: 'memory_search', inputSchema: { properties: { query: { type: 'string' }, project_id: { type: 'string' } } } },
        ] as any);
        const spyCall = vi.spyOn(mcpClientManager, 'callTool').mockResolvedValue({ content: [{ type: 'text', text: '["ok"]' }] } as any);
        try {
            const out = await mcpMemorySearch('ext', 'q', 5, 1000, { projectId: 'aqua', isolationMode: 'project_only' });
            expect(out).toEqual([{ id: 'mcp-0', content: 'ok' }]);
            expect(spyCall).toHaveBeenCalledWith('ext', 'memory_search', { query: 'q', project_id: 'aqua' });
        } finally {
            spyTools.mockRestore();
            spyCall.mockRestore();
        }
    });
});

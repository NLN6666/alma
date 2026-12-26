import type { Application, Request, Response } from 'express';
import type Database from 'better-sqlite3';
import { getTaskGraph, getTaskNodeEvidence, TaskGraphError, upsertTaskEdge, upsertTaskNode, type UpsertTaskNodeInput } from './store';
import type { TaskEdgeRelation } from '../../shared/lib/taskGraphMermaid';

function handle(res: Response, fn: () => unknown): void {
    try {
        res.json(fn());
    } catch (err) {
        if (err instanceof TaskGraphError) {
            res.status(err.status).json({ error: { code: err.code, message: err.message } });
            return;
        }
        res.status(500).json({ error: { code: 'internal', message: err instanceof Error ? err.message : String(err) } });
    }
}

export function registerTaskGraphRoutes(app: Application, getSqlite: () => Database.Database | null): void {
    const needDb = (): Database.Database => {
        const db = getSqlite();
        if (!db) throw new TaskGraphError(503, 'db_unavailable', 'Database not initialized');
        return db;
    };

    app.get('/api/task-graph', (req: Request, res: Response) => {
        handle(res, () => {
            const sinceRaw = typeof req.query.sinceRev === 'string' ? Number(req.query.sinceRev) : undefined;
            return getTaskGraph(needDb(), {
                graphId: typeof req.query.graphId === 'string' ? req.query.graphId : undefined,
                swarmId: typeof req.query.swarmId === 'string' ? req.query.swarmId : undefined,
                projectId: typeof req.query.projectId === 'string' ? req.query.projectId : undefined,
                sinceRevision: sinceRaw !== undefined && Number.isFinite(sinceRaw) ? sinceRaw : undefined,
            });
        });
    });

    app.post('/api/task-graph/node', (req: Request, res: Response) => {
        handle(res, () => {
            const body = (req.body ?? {}) as Record<string, unknown>;
            const result = upsertTaskNode(needDb(), body as unknown as UpsertTaskNodeInput);
            const snap = getTaskGraph(needDb(), { graphId: result.node.graphId });
            return { ...result, mermaid: snap.mermaid, context: snap.context };
        });
    });

    app.post('/api/task-graph/edge', (req: Request, res: Response) => {
        handle(res, () => {
            const body = (req.body ?? {}) as Record<string, unknown>;
            const out = upsertTaskEdge(needDb(), {
                graphId: String(body.graphId ?? ''),
                fromNodeId: String(body.fromNodeId ?? ''),
                toNodeId: String(body.toNodeId ?? ''),
                relation: String(body.relation ?? 'depends_on') as TaskEdgeRelation,
                note: typeof body.note === 'string' ? body.note : null,
                remove: Boolean(body.remove),
            });
            return { ok: true, ...out };
        });
    });

    app.get('/api/task-graph/evidence', (req: Request, res: Response) => {
        handle(res, () => {
            const graphId = typeof req.query.graphId === 'string' ? req.query.graphId : '';
            const nodeId = typeof req.query.nodeId === 'string' ? req.query.nodeId : '';
            if (!graphId || !nodeId) {
                throw new TaskGraphError(400, 'bad_query', 'graphId and nodeId are required');
            }
            return getTaskNodeEvidence(needDb(), graphId, nodeId);
        });
    });
}

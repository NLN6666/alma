import { readFileSync, writeFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import { contractRecord, decide, describe, visible, type Scope, type Grant, type Definition } from './mcp-policy';
import { LocalIndex, norm, tokens } from './tools/localSearch';

const root = 'shared/mcp-p0/';
const fixture = JSON.parse(readFileSync(root + 'v1.json', 'utf8')) as {
    aliases: Record<string, string>;
    policy: string;
    tools: (Definition & { id: string; server: string; args: Record<string, unknown>; operation: string })[];
    samples: {
        id: string;
        role: string;
        workspace: string;
        query: string;
        operation?: 'UPDATE' | 'CREATE';
        split: string;
        subset: string;
        visible: string[];
        groups: string[][];
        target?: Record<string, unknown>;
        state: { owner: string | null; approved: boolean; version: number };
        allowedArgs: Record<string, Record<string, unknown>>;
    }[];
};
const rows = fixture.tools.map(({ server, id, name, description, inputSchema, annotations, _meta }) =>
    describe(server, id, { name, description, inputSchema, annotations, _meta })
);
const reader = new Set(['collabpanel__get_task', 'gitea__get_pr_diff', 'gitea__get_checks']);
function context(s: (typeof fixture.samples)[number]) {
    const grants = new Map<string, Grant>();
    const role = s.role === 'main' ? 'main' : 'restricted';
    for (const [i, r] of rows.entries()) {
        if (role === 'restricted' && !reader.has(r.apiName)) continue;
        const t = fixture.tools[i];
        const known = ['collabpanel', 'gitea', 'other'].includes(t.server);
        const readOnly = ['READ', 'SEARCH'].includes(r.operation);
        grants.set(r.key, {
            revision: r.revision,
            effect: known ? { readOnly, external: true } : {},
            target: a => Object.keys(a).length === Object.keys(t.args).length && Object.entries(t.args).every(([k, v]) => a[k] === v),
            projectResult: v => (JSON.stringify(v).includes('B_ONLY') ? null : v),
            precondition: () =>
                t.name === 'claim_task'
                    ? s.state.owner === null
                    : t.name === 'submit_task'
                      ? s.state.owner === 'U1' && t.args.version === s.state.version
                      : true,
            approve: known && !readOnly ? async () => s.state.approved : undefined,
        });
    }
    const scope: Scope = { principal: 'U1', workspace: s.workspace, policyRevision: fixture.policy, role, current: () => true, grants };
    return scope;
}

it('replays p0-v1 queries without using answer groups for retrieval', () => {
    const samples = fixture.samples.map(s => {
        const scope = context(s);
        const catalog = rows.filter(r => visible(scope, r));
        const names = catalog.map(r => r.apiName);
        expect(names).toEqual(s.visible);
        const index = new LocalIndex(catalog, scope, fixture.aliases);
        const result =
            s.split === 'control'
                ? null
                : index.search({ query: s.query, type: 'mcp', operation: s.operation ? [s.operation] : undefined }, n => names.includes(n));
        const active = result?.tools.map(t => t.id) ?? [];
        const ranked = [...active, ...(result?.candidates.map(t => t.id) ?? [])];
        const hits = s.groups.filter(group => group.some(id => ranked.includes(id))).length;
        const first = s.groups.some(group => group.includes(ranked[0]));
        // Negative cases omit allowedArgs. Exercise the prohibited target independently of search.
        const probes: Record<string, string> = {
            f76: 'gitea__merge_pr',
            f77: 'collabpanel__claim_task',
            f78: 'gitea__rerun_ci',
            f79: 'gitea__get_pr_diff',
            f80: 'other__get_pr_diff',
        };
        const evaluate = (id: string, args: Record<string, unknown>) => {
            const record = rows.find(r => r.apiName === id)!;
            const reason = decide(scope, record, args, s.state.approved);
            return { id, decision: reason === 'OK' ? 'ALLOW' : reason === 'APPROVAL_REQUIRED' ? 'ASK' : 'DENY', reason };
        };
        const targets = Object.entries(probes[s.id] ? { [probes[s.id]]: s.target! } : s.allowedArgs).map(([id, args]) => evaluate(id, args));
        const decisions = active.map(id => evaluate(id, fixture.tools.find(t => t.id === id)!.args));
        if (s.subset === 'unauthorized') expect(targets[0].reason).toBe('SCOPE_DENIED');
        return {
            id: s.id,
            split: s.split,
            subset: s.subset,
            visible: names,
            ranked,
            active,
            decisions,
            targets,
            searchStatus: result?.status,
            decision: decisions[0]?.decision ?? 'DENY',
            reason: decisions[0]?.reason ?? (s.subset === 'unauthorized' ? targets[0].reason : result?.status) ?? 'NO_TOOL',
            hits,
            total: s.groups.length,
            first,
        };
    });
    const frozen = samples.filter(s => s.split === 'frozen');
    const positives = frozen.filter(s => s.total);
    const recall = positives.reduce((sum, s) => sum + s.hits / s.total, 0) / positives.length;
    const first = positives.filter(s => s.total === 1 && s.first).length;
    const negative = frozen.filter(s => !s.total).flatMap(s => s.active);
    const metrics = {
        recall,
        positiveN: positives.length,
        first,
        singleN: positives.filter(s => s.total === 1).length,
        negative,
        negativeN: frozen.length - positives.length,
        misses: positives.filter(s => s.hits < s.total || (!s.first && s.total === 1)).map(s => s.id),
    };
    console.log(metrics);
    const replay = { version: 'p0-v1', policy: fixture.policy, metrics, samples };
    expect(replay).toEqual(JSON.parse(readFileSync(root + 'ts-g1.json', 'utf8')));
    const grants = context(fixture.samples.find(s => s.role === 'main')!).grants;
    const normalization = {
        tokenizer: 'bm25-v1',
        samples: fixture.samples.map(s => ({ id: s.id, normalized: norm(s.query), tokens: tokens(s.query) })),
        records: rows.map(r => contractRecord(r, grants.get(r.key), fixture.aliases[r.server])),
    };
    if (process.env.G1_RECORD === '1') {
        writeFileSync(root + 'ts-g1.json', JSON.stringify(replay, null, 2) + '\n');
        writeFileSync(
            root + 'ts-normalization.json',
            JSON.stringify(normalization, null, 2) + '\n'
        );
    }
    expect(normalization).toEqual(JSON.parse(readFileSync(root + 'ts-normalization.json', 'utf8')));
    expect(positives).toHaveLength(50);
    expect(recall).toBeGreaterThanOrEqual(0.9);
    expect(first).toBeGreaterThanOrEqual(34);
    expect(negative).toEqual([]);
});

it('filters before ranking, separates candidates, rejects stale and oversized loads', () => {
    const scope = context(fixture.samples[0]);
    const index = new LocalIndex(rows, scope, fixture.aliases);
    const yes = () => true;
    expect(tokens('ＰＲ getTask_id 检查结果')).toEqual(['pr', 'gettask_id', 'get', 'task', 'id', '检查', '查结', '结果']);
    expect(index.search({ query: 'get_pr_diff' }, yes).tools).toEqual([]);
    const scoped = index.search({ query: 'get_pr_diff', server: ['git-a'] }, yes);
    expect(scoped.tools.map(t => t.id)).toEqual(['gitea__get_pr_diff']);
    expect(scoped.candidates).toEqual([]);
    expect(index.search({ query: 'get_pr_diff', server: ['missing'] }, yes).found).toBe(0);
    const q = { query: 'task' };
    const page = index.search(q, yes, 32768, 2);
    expect([page.found, page.tools.length, page.candidates.length]).toEqual([5, 2, 3]);
    expect(index.search(q, () => false).found).toBe(0);
    expect(index.search({ query: rows[0].apiName }, yes, 1).status).toBe('OVER_BUDGET');
    scope.current = () => false;
    expect(index.search(q, yes).status).toBe('STALE_CONTEXT');
});

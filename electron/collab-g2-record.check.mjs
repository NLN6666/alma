import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { assemble, verify, decision } from './collab-g2-record.mjs';

const expected = assemble();
const read = p => readFileSync(p, 'utf8').replaceAll('\r\n', '\n');
const record = JSON.parse(read('shared/mcp-g2/r8/g2-record.json'));
test('commander candidate matches measured bundle', () => verify(record, expected));
test('explicit rollback closes a measured candidate', () => {
    const prior = process.env.ALMA_MCP_SEARCH;
    try {
        process.env.ALMA_MCP_SEARCH = 'legacy';
        assert.equal(assemble().status, 'incomplete');
    } finally {
        if (prior === undefined) delete process.env.ALMA_MCP_SEARCH;
        else process.env.ALMA_MCP_SEARCH = prior;
    }
});
for (const [name, change] of Object.entries({
    failed: r => (r.status = 'failed'),
    rollback: r => (r.rolledBack = true),
    revision: r => (r.base = ''),
    source: r => (r.source = ''),
    config: r => (r.policy = 'other'),
    runtime: r => (r.runtime.node = 'other'),
    omitted: r => delete r.cases.C35,
    failedProbe: r => (r.cases.C37.passed = false),
    g1: r => r.g1.count--,
    artifact: r => delete r.artifacts['shared/mcp-g2/r8/normal.jsonl'],
    completion: r => (r.model.B3.success = 0),
    latency: r => (r.model.B3.p95 = r.model.B0.p95 * 1.06),
    hot: r => (r.fixed.B2.p95 = r.fixed.B1.p95),
    wrong: r => r.wrong++,
    unauthorized: r => r.unauthorized++,
    fallback: r => r.nativeFallback++,
}))
    test('reject ' + name, () => {
        const copy = structuredClone(record);
        change(copy);
        assert.throws(() => verify(copy, expected));
        if (!['failed', 'revision', 'source', 'config', 'runtime', 'artifact'].includes(name)) assert.ok(decision(copy).length);
    });
test('missing raw sample fails reconstruction', () =>
    assert.throws(() => assemble(p => (p.endsWith('/r8/normal.jsonl') ? read(p).split('\n').slice(1).join('\n') : read(p)))));
test('failed host probe cannot qualify', () => {
    const failed = assemble(p => (p.endsWith('/r8/regression.txt') ? read(p).replaceAll('C31 8 reads=1', 'C31 8 reads=2') : read(p)));
    assert.equal(failed.status, 'incomplete');
    assert.equal(failed.cases.C31.passed, false);
});

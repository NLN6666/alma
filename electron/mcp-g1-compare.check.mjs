import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { compare, compareContracts } from './mcp-g1-compare.mjs';
test('effective records and ordered tokens are mandatory', () => {
    const a = JSON.parse(readFileSync('shared/mcp-p0/ts-normalization.json', 'utf8'));
    const b = structuredClone(a);
    delete b.records[0]._meta;
    b.records[1].revision += 'x';
    b.samples.find(s => new Set(s.tokens).size > 1).tokens.reverse();
    assert.deepEqual(
        compareContracts(a, b)
            .differences.map(d => d.field)
            .sort(),
        ['_meta', 'revision', 'tokens']
    );
});
const baseline = JSON.parse(readFileSync('shared/mcp-p0/ts-g1.json', 'utf8'));
test('full replay is order independent only for sets and sample IDs', () => {
    const peer = structuredClone(baseline);
    peer.samples.reverse();
    peer.samples[0].visible.reverse();
    assert.equal(compare(baseline, peer).equal, true);
    peer.samples.push(peer.samples[0]);
    assert.throws(() => compare(baseline, peer), /Duplicate/);
    assert.throws(() => compare(peer, baseline), /Duplicate/);
});
test('rejects missing probes on either side, stale totals, hidden tools and secondary reason drift', () => {
    for (const edit of [
        r => r.decisions.pop(),
        r => r.targets.pop(),
        r => (r.decisions[1].reason = 'STALE_CONTEXT'),
        r => r.active.reverse(),
        r => r.hits++,
        r => (r.dispatched = 1),
        (_, p) => p.metrics.first++,
    ]) {
        const peer = structuredClone(baseline);
        edit(
            peer.samples.find(s => s.active.length > 1),
            peer
        );
        assert.equal(compare(baseline, peer).equal, false);
        assert.equal(compare(peer, baseline).equal, false);
    }
    const peer = structuredClone(baseline);
    peer.samples[0].ranked.push('hidden__tool');
    assert.throws(() => compare(baseline, peer), /Invalid ranked/);
});

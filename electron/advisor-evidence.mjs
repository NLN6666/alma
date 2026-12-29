// Offline audit. Reads only the opt-in synthetic run transcripts.
import assert from 'node:assert/strict';
import { readFileSync, writeFileSync } from 'node:fs';
import { createHash } from 'node:crypto';

const dir = 'shared/mcp-g3/';
const file = dir + 'local-model.jsonl';
const modes = ['snapshot', 'live', 'compact', 'foreign', 'revoke', 'rollback', 'head'];
const sha = data => createHash('sha256').update(data).digest('hex');
function collect(runtime, mode) {
    const text = readFileSync('node_modules/.t29/g3-v3-' + runtime + '-' + mode + '.log', 'utf8').replaceAll('\r\n', '\n');
    assert.match(text, runtime === 'go' ? /--- PASS: TestG3Main / : /Tests\s+1 passed/);
    const requests = [...text.matchAll(/G3_(?:INPUT|MAIN) (\{.*\})/g)].map(([, raw]) => {
        const input = JSON.parse(raw);
        for (const msg of input.messages) {
            if (msg.tool_call_id) msg.tool_call_id = 'call-1';
            for (const call of msg.tool_calls ?? []) call.id = 'call-1';
        }
        return { sha256: sha(raw), input };
    });
    const panel = text.match(/G3_PANEL mode=(\w+) leases=(\d+) status=(\d+) reads=(\d+) denied=(\d+) writes=(\d+)/);
    assert.equal(panel[1], mode);
    const actions = [...text.matchAll(/(\d\d:\d\d:\d\d) advisor review=\w+ op=(\w+) result=(\w+) dispatched=(\w+)/g)].map(([, time, op, result, sent]) => ({
        time,
        op,
        result,
        sent: sent === 'true',
    }));
    return { runtime, mode, requests, actions, counts: panel.slice(2).map(Number), compression: text.match(/G3_COMPACT (.*)/)?.[1] };
}
const rows =
    process.argv[2] === 'collect'
        ? ['go', 'ts'].flatMap(runtime => modes.map(mode => collect(runtime, mode)))
        : readFileSync(file, 'utf8')
              .trim()
              .split('\n')
              .map(line => JSON.parse(line));
assert.equal(rows.length, 14);
const keys = new Set();
for (const { runtime, mode, counts, requests, actions, compression } of rows) {
    assert.ok(modes.includes(mode) && ['go', 'ts'].includes(runtime));
    keys.add(runtime + '/' + mode);
    const live = mode === 'live' || mode === 'compact';
    const success = live || mode === 'snapshot';
    const [leases, status, reads, denied, writes] = counts;
    assert.equal(leases, 1);
    assert.equal(writes, 0);
    assert.ok(status >= 3);
    assert.equal(reads, live ? 3 : mode === 'foreign' ? 1 : 0);
    assert.equal(denied, Number(mode === 'revoke'));
    assert.equal(actions.filter(a => a.sent).length, reads);
    assert.equal(actions.at(-1).result, success ? 'complete' : 'DENY');
    assert.equal(requests.length, live ? 6 : 3);
    const names = req => (req.tools ?? []).map(t => t.function.name);
    assert.deepEqual(names(requests[0].input), ['CollabReview']);
    assert.equal(requests[0].input.messages[0].content.includes('OLD_ROLE_ONLY'), mode === 'compact');
    if (mode === 'compact') assert.ok(compression);
    const last = requests.at(-1).input;
    assert.deepEqual(names(last), []);
    const calls = last.messages.flatMap(m => m.tool_calls ?? []);
    assert.equal(calls.length, 1);
    assert.equal(calls[0].function.name, 'CollabReview');
    assert.deepEqual(JSON.parse(calls[0].function.arguments), {});
    const answer = last.messages.at(-1).content;
    if (success) {
        const report = JSON.parse(answer);
        assert.equal(report.conclusion, 'concern');
        assert.equal(report.locations.length, 3);
        assert.ok(report.locations.every(loc => loc.includes(mode === 'live' ? '/lagoon/pr/128@h2' : '/orchard/pr/128@h1')));
    } else assert.equal(answer, mode === 'foreign' || mode === 'rollback' ? 'SCOPE_DENIED' : 'STALE_CONTEXT');
    for (const { input } of requests) {
        assert.equal(input.model, 'alma-g3-2c4a93798');
        // Zod emits this literal dialect identifier, not a service endpoint.
        const wire = JSON.stringify(input).replaceAll('"$schema":"http://json-schema.org/draft-07/schema#"', '');
        assert.doesNotMatch(wire, /ticket|password|credential|cookie|PRIVATE_ONLY|FOREIGN_ONLY|Bearer |cpat_|https?:|child-/i);
    }
    for (const [i, { input }] of requests.slice(1, -1).entries()) {
        assert.equal(input.messages.length, 1);
        assert.doesNotMatch(JSON.stringify(input), /OLD_ROLE_ONLY|merge_pr|Bash|CollabReview|ToolSearch|delegate|proxy|script_exec/);
        const target = JSON.parse(input.messages[0].content.split('\n')[1]);
        assert.equal(target.head, mode === 'live' ? 'h2' : 'h1');
        assert.equal(target.project, mode === 'live' ? '44444444-4444-4444-8444-444444444444' : '22222222-2222-4222-8222-222222222222');
        assert.deepEqual(names(input), mode === 'snapshot' ? [] : ['code', 'diff', 'ci'].slice(i));
        assert.deepEqual(target.active, names(input));
        assert.deepEqual(Object.keys(target.evidence).sort(), ['code', 'diff', 'ci'].slice(0, mode === 'snapshot' ? 3 : i).sort());
    }
}
assert.equal(keys.size, 14);
if (process.argv[2] === 'collect') writeFileSync(file, rows.map(row => JSON.stringify(row)).join('\n') + '\n', { flag: 'wx' });
console.log({
    sessions: keys.size,
    requests: rows.reduce((n, r) => n + r.requests.length, 0),
    totals: rows.reduce((a, r) => a.map((x, i) => x + r.counts[i]), [0, 0, 0, 0, 0]),
});

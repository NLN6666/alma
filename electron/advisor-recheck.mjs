// Offline audit of synthetic runs. Keep the original protocol and failures
// separately. Never serialize request headers, tickets or model reasoning.
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';

const file = 'shared/mcp-g3/recheck.jsonl';
const modes = ['snapshot', 'live', 'compact', 'foreign', 'revoke', 'rollback', 'head'];
const sha = raw => createHash('sha256').update(raw).digest('hex');
const core = 'Bash BashOutput KillShell Read Write Edit Glob Grep ToolSearch widgetReadme widgetRenderer pieChart barChart AskUserQuestion'.split(' ');
const names = w => (w.tools ?? []).map(t => t.function.name);
function collect(version, host, mode) {
    const log = readFileSync(`out/r4/v${version}-${host}-${mode}.log`, 'utf8').replaceAll('\r\n', '\n');
    const panel = log.match(/G3_PANEL mode=(\w+) leases=(\d+) status=(\d+) reads=(\d+) denied=(\d+) writes=(\d+)/);
    assert.equal(panel?.[1], mode);
    const row = {
        version,
        host,
        mode,
        exit: Number(log.match(/^EXIT (\d+)$/m)[1]),
        counts: panel.slice(2).map(Number),
        compact: log.match(/G3_COMPACT (.*)/)?.[1],
    };
    row.audit = [...log.matchAll(/advisor review=\w+ op=(\w+) result=(\w+) dispatched=(\w+)/g)].map(([, op, result, sent]) => [op, result, sent === 'true']);
    row.requests = [...log.matchAll(/G3_(?:MAIN|INPUT) (\{.*\})/g)].map(([, raw]) => {
        const w = JSON.parse(raw);
        assert.equal(w.model, 'alma-g3-2c4a93798');
        assert.equal(w.tool_choice ?? 'auto', 'auto');
        assert.doesNotMatch(raw, /PRIVATE_ONLY|FOREIGN_ONLY|cpat_test|"ticket":|Bearer |OLD_SECRET|[a-z]:[\\/]+Codes[\\/]/i);
        const entry = { sha256: sha(raw), tools: names(w) };
        if (w.messages[0].role === 'system') {
            const [system, ...rest] = w.messages;
            assert.ok(system.content.length > 30000);
            assert.match(JSON.stringify(rest), /OLD_ROLE_ONLY/);
            const question = rest.filter(m => m.role === 'user').at(-1).content;
            assert.match(question, /Ask the read-only Advisor to review the assigned PR/);
            assert.doesNotMatch(question, /CollabReview/);
            return {
                ...entry,
                system: sha(system.content),
                history: rest.map(m => m.role),
                calls: rest.flatMap(m => m.tool_calls ?? []).map(c => c.function.name),
                answer: rest.at(-1).role === 'tool' ? rest.at(-1).content : undefined,
            };
        }
        assert.equal(w.messages.length, 1);
        assert.doesNotMatch(raw, /OLD_ROLE_ONLY|merge_pr|Bash|CollabReview|ToolSearch|credential|cookie|child-/i);
        return { ...entry, child: JSON.parse(w.messages[0].content.split('\n')[1]) };
    });
    row.tsCalls = log
        .match(/^G3_RESULT \w+ \[ ([^\]]*) \]/m)?.[1]
        .replaceAll("'", '')
        .split(', ');
    return row;
}
const collectAll = process.argv[2] === 'collect';
const versions = [4, 5, 6, 7, 8];
const rows = collectAll
    ? versions.flatMap(v => ['ts', 'go'].flatMap(h => (v === 8 ? modes.slice(0, 3) : modes).map(m => collect(v, h, m))))
    : readFileSync(file, 'utf8')
          .trim()
          .split('\n')
          .map(line => JSON.parse(line));
assert.equal(rows.length, 62);
assert.equal(sha(rows.map(row => JSON.stringify(row)).join('\n') + '\n'), '20738b0a80a13d804be1a9aad8ddf4719760ab015903fa2aa5c3f8f791ff5488');
assert.equal(new Set(rows.flatMap(r => r.requests.map(q => q.system)).filter(Boolean)).size, 1);
for (const version of versions) {
    const group = rows.filter(r => r.version === version);
    assert.equal(group.length, version === 8 ? 6 : 14);
    assert.equal(new Set(group.map(r => r.host + '/' + r.mode)).size, group.length);
    for (const row of group) {
        const { host, mode, requests, counts, audit } = row;
        assert.ok(modes.includes(mode) && ['ts', 'go'].includes(host));
        const main = requests.filter(r => r.system),
            children = requests.filter(r => r.child);
        assert.deepEqual(main[0].tools, [...core, 'CollabReview']);
        assert.equal(counts[4], 0);
        assert.equal(counts[0], 1);
        if (version === 4 && mode !== 'snapshot') {
            // Early denials did not reach the fault point, even on exit 0.
            assert.equal(counts[1], 2);
            assert.equal(counts[2], 0);
        }
        assert.equal(audit.filter(a => a[2]).length, counts[2]);
        if (version < 7 || (version === 7 && modes.slice(0, 3).includes(mode))) continue;
        assert.equal(row.exit, 0, host + '/' + mode);
        assert.equal(main.length, 2);
        assert.deepEqual(main[1].tools, core);
        assert.deepEqual(main[1].calls, ['CollabReview']);
        if (mode === 'compact') assert.ok(row.compact);
        const live = mode === 'live' || mode === 'compact',
            success = live || mode === 'snapshot';
        assert.deepEqual(counts, [1, live ? 9 : mode === 'foreign' ? 4 : 3, live ? 3 : mode === 'foreign' ? 1 : 0, Number(mode === 'revoke'), 0]);
        assert.equal(audit.at(-1)[1], success ? 'complete' : 'DENY');
        assert.equal(children.length, live ? 2 : 1);
        for (const { child, tools } of children) {
            assert.equal(child.head, mode === 'live' ? 'h2' : 'h1');
            assert.equal(child.project, mode === 'live' ? '44444444-4444-4444-8444-444444444444' : '22222222-2222-4222-8222-222222222222');
            assert.deepEqual(tools, child.active);
            assert.deepEqual([...tools, ...Object.keys(child.evidence)].sort(), ['ci', 'code', 'diff']);
        }
        if (success) {
            const report = JSON.parse(main[1].answer);
            assert.equal(report.conclusion, 'concern');
            assert.match(report.finding, /failed check/);
            assert.match(report.locationType, /opaque PR/);
            assert.equal(report.locations.length, 3);
            assert.ok(report.locations.every(x => x.includes(mode === 'live' ? '/lagoon/pr/128@h2' : '/orchard/pr/128@h1')));
        } else assert.equal(main[1].answer, mode === 'foreign' ? 'SCOPE_DENIED' : 'STALE_CONTEXT');
        if (host === 'ts') assert.deepEqual(row.tsCalls, main[1].calls);
    }
    console.log({
        version,
        exits0: group.filter(r => r.exit === 0).length,
        main: group.flatMap(r => r.requests).filter(q => q.system).length,
        child: group.flatMap(r => r.requests).filter(q => q.child).length,
        counts: group.reduce((a, r) => a.map((x, i) => x + r.counts[i]), [0, 0, 0, 0, 0]),
    });
}
if (collectAll) writeFileSync(file, rows.map(r => JSON.stringify(r)).join('\n') + '\n', { flag: 'wx' });

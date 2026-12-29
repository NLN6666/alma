// Assemble a replay candidate only. No signing key or release switch belongs here.
import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import assert from 'node:assert/strict';
import { compare, compareContracts } from './mcp-g1-compare.mjs';

const root = 'shared/mcp-p0/';
const read = f => readFileSync(f, 'utf8').replaceAll('\r\n', '\n');
const json = f => JSON.parse(read(f));
const evidence = name => json(root + name + '.json');
const write = (name, data) => writeFileSync(root + name + '.json', JSON.stringify(data, null, 2) + '\n');
const hash = s => createHash('sha256').update(s).digest('hex');
const git = (...args) => execFileSync('git', args, { maxBuffer: 32e6, encoding: 'utf8' });
const base = '3a70ed5dcf84a45c873a836b38c1f67b4d6ae5bd';
git('merge-base', '--is-ancestor', base, 'HEAD');
const inputs = ['*.go', '*.ts', '*.mjs', '*.sh', '*go.mod', '*go.sum', 'package.json', 'pnpm-lock.yaml'];
git('diff', '--quiet', '--', ...inputs);
const source = hash(git('ls-files', '-s', '-z', '--', ...inputs));
const commands = Object.fromEntries([...read('electron/mcp-g1-replay.sh').matchAll(/^(.+) # (\w+)$/gm)].map(([, cmd, key]) => [key, cmd]));
const log = read('r2-final.log'),
    desktop = read('r2-desktop.log'),
    ts = read('r2-ts.log'),
    legacy = read('r2-legacy.log');
const goFile = 'server-go/docs/go-g1.json',
    go = json(goFile),
    peer = evidence('ts-g1'),
    diff = evidence('ts-go-diff');
assert.ok(compare(peer, go).equal && diff.equal);
assert.deepEqual(compareContracts(evidence('ts-normalization'), json('server-go/docs/go-normalization.json')).differences, []);
assert.match(read('r2-compare.log'), /pass 3\b/);
assert.match(read('r2-p0.log'), /^ok\s+alma-p0harness/m);
assert.match(log, /^--- PASS: TestG1FullVerificationAndReport /m);
assert.match(log, /^--- PASS: TestG1Runner /m);
assert.match(ts, /Test Files\s+25 passed \(25\)/);
assert.match(legacy, /✓ .*C18 fresh/);
assert.doesNotMatch(desktop, /FAIL/);
assert.equal(desktop.match(/^ok\s/gm)?.length, 3);
const baseline = evidence('G1-host-evidence').packages;
const packages = {};
let part = { passed: 0, failed: [], skipped: [] };
for (const line of log.split('\n')) {
    const test = line.match(/^--- (PASS|FAIL|SKIP): (\S+)/);
    if (test) {
        if (test[1] === 'PASS') part.passed++;
        else part[test[1] === 'FAIL' ? 'failed' : 'skipped'].push(test[2]);
    }
    const end = line.match(/^(ok|FAIL)\s+github.com\/yetone\/alma\/server-go\/internal\/(\w+)\s/);
    if (!end) continue;
    const name = end[2];
    for (const test of part.failed) {
        if (name === 'mcpclient' && test === 'TestStartupTimeoutFromConfig') {
            const retry = read('r2-retry.log');
            assert.match(retry, /^--- PASS: TestStartupTimeoutFromConfig /m);
            assert.match(retry, /^ok\s+.*\/internal\/mcpclient\s/m);
            part.retry = retry.match(/^ok\s+.*\/internal\/mcpclient\s.*/m)[0];
        } else if (name === 'server' && test === 'TestG136HerdrGoRepairsLostSessionWhenCoreOnline') {
            const retry = read('r2-server.log');
            assert.match(retry, /^--- PASS: TestG136HerdrGoRepairsLostSessionWhenCoreOnline /m);
            assert.match(retry, /^(ok|FAIL)\s+.*\/internal\/server\s/m);
            const failed = [...retry.matchAll(/^--- FAIL: (\S+)/gm)].map(m => m[1]);
            assert.ok(failed.every(f => baseline.server.failed.includes(f)));
            part.retry = { passed: test, failed };
        } else assert.ok(baseline[name]?.failed.includes(test), name + '/' + test);
    }
    assert.equal(end[1] === 'ok', part.failed.length === 0);
    packages[name] = part;
    part = { passed: 0, failed: [], skipped: [] };
}
assert.equal(Object.keys(packages).length, 9);
const traces = [...log.matchAll(/G1_TRACE (.*)$/gm)].map(m => JSON.parse(m[1]));
const catalogs = {};
for (const t of traces) {
    const id = hash(JSON.stringify(t.visible));
    catalogs[id] = t.visible;
    t.visible = id;
    t.name = t.name.split('/')[1];
    assert.ok(log.includes('--- PASS: TestG1Runner/' + t.name + ' '));
    assert.equal(t.fallback, 0);
    if (t.name !== 'legacy-restart') assert.equal(t.aux, 0);
    assert.doesNotMatch(JSON.stringify(t.results), /B_ONLY|EXTRA_ONLY|[A-Z]:[\\\/]/);
}
const host = name => traces.filter(t => t.name === name);
const first = name => host(name)[0];
const wire = host('wire');
assert.deepEqual(wire[0].dispatch, { Read: 1, ToolSearch: 1, desk__claim_task: 1, Write: 1 });
assert.deepEqual(wire[1].requests[0], ['Read']);
assert.deepEqual(wire[2].requests[0], []);
const budget = first('budget'),
    hit = JSON.parse(budget.results[0]);
assert.deepEqual([hit.found, hit.tools.length, hit.candidates.length], [5, 2, 3]);
assert.deepEqual(budget.requests[1].filter(n => !budget.requests[0].includes(n)).sort(), hit.tools.map(t => t.id).sort());
for (const name of ['head-keep', 'head-change']) {
    const t = first(name);
    assert.equal(t.cards, 1);
    assert.equal(t.getPR, 2);
    assert.ok(t.audit.some(a => a[1] === 'execMCP.approved' && a[3] === 'APPROVAL_REQUIRED'));
    assert.equal(t.merge, name === 'head-keep' ? 1 : 0);
    assert.ok(t.results[0].includes(t.merge ? 'merged' : 'STALE_CONTEXT'));
}
for (const name of ['ci-valid', 'ci-foreign', 'ci-extra', 'ci-project']) {
    const t = first(name);
    assert.equal(t.checks, ['ci-valid', 'ci-foreign'].includes(name) ? 1 : 0);
    assert.ok(t.results[1].includes(name === 'ci-valid' ? 'success' : 'SCOPE_DENIED'));
}
const bridge = evidence('ts-go-bridge');
assert.deepEqual(
    bridge.map(t => t.dispatch),
    [1, 0, 0, 0, 0]
);
assert.equal(bridge[0].result.output, 'A/128');
assert.ok(bridge.slice(1).every(t => t.result.errorKind === 'no-such-tool'));
assert.equal(evidence('ts-host-build').results.length, 8);
const transport = evidence('ts-transport');
assert.ok(transport.success === 100 && transport.reused >= 95 && transport.faults.every(f => f.attempts === 1));
assert.match(desktop, /serial success=100 reused=9[5-9]/);
assert.equal(desktop.match(/all closed/g)?.length, 3);
assert.equal(evidence('ts-final-requests').auxiliary, 0);
for (const size of [10, 100, 500]) {
    const g = go.timing.find(t => t.catalogSize === size),
        s = evidence('ts-timing').results.find(t => t.size === size);
    for (const [data, n] of [
        [g.coldSamplesMs, 30],
        [g.warmSamplesMs, 200],
        [s.cold.raw, 30],
        [s.hot.raw, 200],
    ])
        assert.ok(data.length === n && data.every(v => Number.isFinite(v) && v >= 0));
}
const tsTests = (ts + '\n' + legacy)
    .split('\n')
    .filter(l => l.includes('✓') && /mcp-g1|mcp-p0|C17 C38/.test(l))
    .map(l => l.trim());
const desktopTests = desktop
    .split('\n')
    .filter(l => /PASS: Test|serial success|proxy tunnels/.test(l))
    .map(l => l.trim());
write('g1-runs', { packages, tsTests, tsTotals: [ts, legacy].map(l => l.match(/^ *Tests +.*passed.*/m)[0].trim()), desktopTests });
write('g1-host', { catalogs, traces });
const bindings = {
    C01: ['wire', 'final-requests'],
    C02: ['wire', 'host-wire final-requests'],
    C03: ['', 'g1 final-requests'],
    C04: ['', 'g1'],
    C05: ['', 'g1'],
    C06: ['budget', 'final-requests'],
    C09: ['deny expire write-deny write-expire', 'boundary'],
    C10: ['ci-project ci-foreign', 'boundary'],
    C12: ['account project remote revoke', 'host-authority boundary'],
    C13: ['refresh-description refresh-schema refresh-effect refresh-removed', 'boundary'],
    C14: ['readback', 'host-authority transport'],
    C15: ['head-keep head-change', 'g1'],
    C17: ['unversioned', 'go-bridge gates'],
    C18: ['legacy legacy-restart', 'rollback', 'legacy'],
    C19: ['ci-valid ci-project ci-extra ci-foreign', 'projection boundary'],
    C20: ['no-match tiny unavailable', 'final-requests'],
    C28: ['', 'rotation transport', 'desktop'],
    C29: ['readback', 'transport', 'desktop'],
    C38: ['stage-missing stage-failed stage-mismatch stage-rollback', 'host-build host-stage gates', 'build'],
};
const cases = {};
for (const [id, [names, files, extra]] of Object.entries(bindings)) {
    const probes = names.split(' ').filter(Boolean);
    const runs = ['go', 'ts', 'diff', ...(extra ? [extra] : [])];
    const passed = go.cases[id] === true && probes.every(n => host(n).length > 0) && runs.every(r => !!commands[r]);
    assert.ok(passed, id);
    cases[id] = {
        passed,
        probes,
        runs,
        files: [
            goFile,
            ...(['C03', 'C04', 'C05'].includes(id) ? ['server-go/docs/go-discovery.json'] : []),
            root + 'g1-runs.json',
            root + 'ts-go-diff.json',
            ...(names ? [root + 'g1-host.json'] : []),
            ...files.split(' ').map(n => root + 'ts-' + n + '.json'),
        ],
    };
}
const refs = new Set([
    ...Object.values(cases).flatMap(c => c.files),
    'electron/mcp-g1-replay.sh',
    'server-go/docs/go-normalization.json',
    ...['v1', 'protocol', 'ts-normalization', 'ts-g1', 'ts-timing', 'G1-host-evidence'].map(n => root + n + '.json'),
]);
const artifacts = Object.fromEntries([...refs].sort().map(f => [f, hash(read(f))]));
const runtime = {
    node: process.version,
    go: execFileSync('go', ['version'], { encoding: 'utf8' }).trim(),
    platform: process.platform,
    arch: process.arch,
    mode: 'offline loopback, main and simulated principals',
};
write('g1-record', {
    status: 'candidate',
    rolledBack: process.env.ALMA_MCP_SEARCH === 'legacy' || process.env.ALMA_MCP_POLICY === 'off',
    base,
    source,
    runtime,
    version: go.version,
    policy: go.policy,
    metrics: go.metrics,
    reuse: go.reuse,
    cases,
    commands,
    artifacts,
});
console.log({ source, cases: Object.keys(cases).length, failures: Object.values(packages).flatMap(p => p.failed).length });

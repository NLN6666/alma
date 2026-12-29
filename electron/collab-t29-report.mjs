import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
const dir = 'shared/mcp-g2/r8/';
const hash = {};
function read(name) {
    const raw = readFileSync(dir + name + '.jsonl', 'utf8').replaceAll('\r\n', '\n');
    hash[name] = createHash('sha256').update(raw).digest('hex');
    return raw
        .trim()
        .split('\n')
        .map(s => JSON.parse(s));
}
const normal = read('normal'),
    coverage = read('coverage');
const groups = ['B0', 'B1', 'B2', 'B3'];
const scenarios = ['context', 'dependencies', 'projects', 'comments', 'same', 'independent', 'submit', 'lost', 'revoked'];
assert.equal(normal.length, 80);
assert.equal(coverage.length, 36);
for (const a of [...normal, ...coverage]) {
    assert.ok(groups.includes(a.group) && a.ms >= a.modelMs && a.rounds > 0 && a.prompt > 0 && a.completion >= 0);
    for (const key of ['requests', 'details', 'checks', 'snapshots', 'connections', 'writes', 'wrong']) assert.ok(a.end[key] >= a.summary[key]);
    assert.ok(a.end.writes <= 1 && a.end.wrong === 0);
    if (a.group === 'B2' || a.group === 'B3') assert.equal(a.shell + a.cli + a.http, 0);
    assert.equal(a.calls.length, a.inputs.length);
    assert.ok(a.summaryBytes > 0);
    assert.ok(!a.initial.some(n => ['CollabSubmit', 'CollabComment', 'CollabStartTask', 'CollabOpen'].includes(n)));
}
function summarize(rows) {
    const success = rows.filter(r => r.ok);
    const sum = fn => rows.reduce((n, r) => n + fn(r), 0);
    const round = n => Math.round(n * 100) / 100;
    function quantile(list, q, get = r => r.ms) {
        const values = list.map(get).sort((a, b) => a - b);
        return values.length ? round(values[Math.ceil(values.length * q) - 1]) : null;
    }
    const errors = {},
        paths = {};
    for (const r of rows) {
        if (r.error) errors[r.error] = (errors[r.error] ?? 0) + 1;
        const path = r.calls.join(' > ') || 'no tool';
        paths[path] = (paths[path] ?? 0) + 1;
    }
    const denied = rows.filter(r => !r.ok && (r.blocked || r.status.some(n => [403, 409].includes(n)) || ['SCOPE_DENIED', 'CONFLICT'].includes(r.error)));
    const timeout = rows.filter(r => !r.ok && !denied.includes(r) && r.error === 'TIMEOUT');
    return {
        n: rows.length,
        success: success.length,
        answerCorrect: sum(r => Number(r.answerCorrect)),
        completionPct: round((success.length * 100) / rows.length),
        denied: denied.length,
        timeout: timeout.length,
        failed: rows.length - success.length - denied.length - timeout.length,
        p50: quantile(success, 0.5),
        p95: quantile(success, 0.95),
        allP95: quantile(rows, 0.95),
        answerP95: quantile(
            rows.filter(r => r.answerCorrect),
            0.95
        ),
        setupP95: quantile(rows, 0.95, r => r.setupMs),
        summaryP95: quantile(rows, 0.95, r => r.summary.elapsedUs / 1000),
        modelP95: quantile(rows, 0.95, r => r.modelMs),
        hostP95: quantile(rows, 0.95, r => r.hostUs / 1000),
        ...Object.fromEntries(['rounds', 'prompt', 'completion', 'bytes', 'shell', 'cli', 'http', 'blocked', 'approvals'].map(k => [k, sum(r => r[k])])),
        desktop: rows.length,
        toolCalls: sum(r => r.calls.length),
        errors,
        paths,
        summary: totals(false),
        onDemand: totals(true),
        reused: sum(r => r.end.requests - r.end.connections),
    };
    function totals(delta) {
        return Object.fromEntries(
            ['checks', 'details', 'snapshots', 'projects', 'pages', 'writes', 'wrong', 'requests', 'connections'].map(k => [
                k,
                sum(r => (delta ? r.end[k] - r.summary[k] : r.summary[k])),
            ])
        );
    }
}
const report = { hash, normal: {}, coverage: {}, additional: {}, faults: {} };
for (const group of groups) {
    const main = normal.filter(r => r.group === group);
    assert.deepEqual(
        main.map(r => r.index),
        Array.from({ length: 20 }, (_, i) => i)
    );
    assert.ok(main.every(r => r.scenario === 'attachments'));
    report.normal[group] = summarize(main);
    const rest = coverage.filter(r => r.group === group);
    assert.deepEqual(
        rest.map(r => r.scenario),
        scenarios
    );
    report.coverage[group] = Object.fromEntries(
        rest.map(r => [r.scenario, { ok: r.ok, error: r.error, answerCorrect: r.answerCorrect, dispatchCorrect: r.dispatchCorrect }])
    );
    report.additional[group] = summarize(rest.slice(0, 7));
    report.faults[group] = summarize(rest.slice(7));
}
writeFileSync(dir + 'summary.json', JSON.stringify(report, null, 2) + '\n', { flag: 'wx' });
console.table(
    Object.entries(report.normal).map(([group, { n, success, p50, p95, allP95, answerCorrect, rounds, prompt, completion }]) => ({
        group,
        n,
        success,
        p50,
        p95,
        allP95,
        answerCorrect,
        rounds,
        prompt,
        completion,
    }))
);

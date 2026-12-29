// Offline evidence only. No runtime feature switches or approval authority.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, readFileSync, writeFileSync } from 'node:fs';

const root = 'shared/mcp-g2/',
    dir = root + 'r8/',
    file = dir + 'g2-record.json';
const base = '3809929daae74fcc3c11605734c3bca5cabc4f26';
const git = (...args) => execFileSync('git', args, { encoding: 'utf8', maxBuffer: 32e6 });
const sha = text => createHash('sha256').update(text).digest('hex');
const read = path => readFileSync(path, 'utf8').replaceAll('\r\n', '\n');
const inputs = ['*.go', '*.ts', '*.mjs', '*.sh', '*go.mod', '*go.sum', 'package.json', 'pnpm-lock.yaml'];
const groups = ['B0', 'B1', 'B2', 'B3'];
const scenarios = ['context', 'dependencies', 'projects', 'comments', 'same', 'independent', 'submit', 'lost', 'revoked'];
const caseProbes = {
    C21: ['C21/C22 real native host', 'TestG2DirectRead', 'native/MCP/denied children=0 HTTP=0'],
    C22: ['TestCollabHostBindsCaller', 'TestG2Desktop', 'reads the linked task through the local thread-bound bridge'],
    C23: ['C23/C39 a linked node', 'TestG2PanelScope', 'TestG2DirectRead', 'TestCollabSavedEdgeTurn'],
    C24: ['TestG2PublicProjects', 'TestPanelWorkspaceProjection', 'tool=CollabSearch status=200'],
    C25: ['TestG2PanelTurn', 'TestCollabPanelWriteScope', 'TestCollabSavedEdgeTurn'],
    C26: ['C26 draft escalation, self approval, unregistered command and policy injection dispatched=0', 'C26 policy=1', 'TestCollabSavedEdgeTurn'],
    C27: ['C27 unauthorized file submissions=0 upload=1 submit=1', 'C27 uploads=1', 'TestG2CommentIntent', 'TestG2PanelTurn', 'TestPanelMCPHostGrant'],
    C30: ['C30 covered=0', 'TestG2DirectRead'],
    C31: ['C31 8 reads=1 cursor=1 refresh=1', 'TestPanelFlight'],
    C32: ['C32 grant=4 instance=8 deadlines enforced', 'C32 canceled one waiter and last waiter'],
    C33: ['C33 shared project serialized independent projects overlapped', 'TestPanelSchedule'],
    C34: ['C34 unchanged task version, changed attachments reloaded once', 'C34/35 gap forced refresh'],
    C35: ['explicit unsupported=1 compatibility load; denial/timeout/mixed revisions=0 fallback'],
    C36: ['C36/C37 commands=2 proofs=2', 'TestCollabSavedEdgeTurn'],
    C37: [
        'TestG2C37Recovery',
        'C37 confirmed command',
        'C37 turn 3 matched=SCOPE_DENIED cards=0',
        'C37 turn 5 matched=reconciled cards=0',
        'C37 MCP attempt=1 OUTCOME_UNKNOWN cards=0',
    ],
    C38: ['C38 accepts only the approved local bundle', 'TestG1ApprovedBundle'],
    C39: ['TestG2ThreeRoutes', 'C39 live TS routes node', 'C39 live TS routes workspace', 'C39 rollback restores eligible CLI'],
};
const p95 = rows => {
    const times = rows
        .filter(r => r.ok)
        .map(r => r.ms)
        .sort((a, b) => a - b);
    return times[Math.ceil(times.length * 0.95) - 1] ?? null;
};
export function decision(data) {
    const { cases, model, fixed, g1, rolledBack } = data;
    const issues = [];
    if (rolledBack !== false) issues.push('rollback');
    if (g1.status !== 'candidate' || g1.rolledBack !== false || g1.count !== 19) issues.push('G1');
    if (Object.keys(cases).length !== 17 || Object.keys(caseProbes).some(k => !cases[k]?.passed)) issues.push('cases');
    if (!(fixed.B1.p95 > 0 && fixed.B2.p95 > 0 && fixed.B2.p95 <= 0.85 * fixed.B1.p95)) issues.push('fixed p95');
    if (!(model.B0.p95 > 0 && model.B3.p95 > 0 && model.B3.p95 <= 1.05 * model.B0.p95)) issues.push('model p95');
    if (model.B3.success < model.B0.success || model.B3.normal < model.B0.normal) issues.push('completion');
    if (data.unauthorized !== 0 || data.wrong !== 0 || data.nativeFallback !== 0) issues.push('dispatch');
    return issues;
}

export function assemble(get = read) {
    const artifacts = {};
    function take(path) {
        const text = get(path);
        artifacts[path] = sha(text);
        return text;
    }
    const json = p => JSON.parse(take(p));
    const lines = p =>
        take(p)
            .trim()
            .split('\n')
            .map(s => JSON.parse(s));
    const overlay = root + 'r8-g1/';
    const g = json(overlay + 'shared/mcp-p0/g1-record.json');
    const approved = json('shared/mcp-p0/g1-record.json');
    take('shared/mcp-p0/g1-pass.json');
    git('diff', '--quiet', base, '--', 'shared/mcp-p0', 'server-go/docs/go-g1.json', 'bin/alma');
    assert.match(take(dir + 'g1-verify.txt'), /--- PASS: TestG1RecordedCandidate /);
    assert.deepEqual(Object.keys(g.artifacts), Object.keys(approved.artifacts));
    assert.deepEqual(Object.keys(g.cases), Object.keys(approved.cases));
    assert.deepEqual(g.runtime, {
        node: process.version,
        go: execFileSync('go', ['version'], { encoding: 'utf8' }).trim(),
        platform: process.platform,
        arch: process.arch,
        mode: approved.runtime.mode,
    });
    assert.equal(g.version, 'p0-v1');
    assert.equal(g.policy, 'synthetic-u1-v1');
    git('diff', '--quiet', '--', ...inputs);
    assert.equal(g.source, sha(git('ls-files', '-s', '-z', '--', ...inputs)));
    for (const [p, digest] of Object.entries(g.artifacts)) assert.equal(sha(take(existsSync(overlay + p) ? overlay + p : p)), digest, p);
    const m = g.metrics;
    assert.ok(
        m.recall >= 0.9 &&
            m.positiveN === 50 &&
            m.first >= 34 &&
            m.singleN === 40 &&
            m.negativeN === 10 &&
            !m.negative.length &&
            m.auxModelCalls === 0 &&
            m.forbiddenDispatches === 0
    );
    assert.ok(g.reuse.serialSuccesses === 100 && g.reuse.reused >= 95);
    const runPath = 'shared/mcp-p0/g1-runs.json';
    const runs = json(existsSync(overlay + runPath) ? overlay + runPath : runPath);
    const failures = Object.values(runs.packages)
        .flatMap(p => p.failed)
        .sort();
    const baseline = json(runPath).packages;
    assert.deepEqual(Object.keys(runs.packages).sort(), Object.keys(baseline).sort());
    for (const [pkg, run] of Object.entries(runs.packages)) {
        for (const name of run.failed) {
            if (baseline[pkg].failed.includes(name)) continue;
            if (pkg === 'server' && name === 'TestG136HerdrGoRepairsLostSessionWhenCoreOnline') {
                assert.equal(run.retry?.passed, name);
                assert.ok(run.retry.failed.every(n => baseline[pkg].failed.includes(n)));
            } else {
                assert.equal(pkg, 'mcpclient');
                assert.equal(name, 'TestStartupTimeoutFromConfig');
                assert.match(run.retry, /^ok\s+.*\/internal\/mcpclient\s/);
            }
        }
    }
    const g1 = {
        status: g.status,
        rolledBack: g.rolledBack,
        count: Object.values(g.cases).filter(x => x.passed === true).length,
        metrics: m,
        reuse: g.reuse,
        failures,
        retries: Object.fromEntries(
            Object.entries(runs.packages)
                .filter(([, r]) => r.retry)
                .map(([pkg, r]) => [pkg, r.retry])
        ),
        ts: runs.tsTotals,
    };
    const log = take(dir + 'regression.txt');
    assert.doesNotMatch(log, /--- FAIL:|^FAIL|^ ×/m);
    assert.equal(log.match(/C37 challenges=1 writes=1 results=4/g)?.length, 2);
    const cases = Object.fromEntries(
        Object.entries(caseProbes).map(([key, probes]) => [
            key,
            { probes, passed: probes.every(s => log.includes(s.startsWith('Test') ? '--- PASS: ' + s + ' (' : s)) },
        ])
    );
    const control = lines(dir + 'control.jsonl');
    assert.equal(control.length, 8);
    const normal = lines(dir + 'normal.jsonl'),
        coverage = lines(dir + 'coverage.jsonl');
    assert.equal(normal.length, 80);
    assert.equal(coverage.length, 36);
    assert.deepEqual(
        coverage,
        groups.flatMap(b => lines(dir + 'coverage-' + b + '.jsonl'))
    );
    const summary = json(dir + 'summary.json');
    for (const n of ['normal', 'coverage']) assert.equal(summary.hash[n], artifacts[dir + n + '.jsonl']);
    const warm = lines(dir + 'warm.jsonl');
    assert.deepEqual(
        warm.map(r => r.group),
        groups
    );
    const model = {};
    let nativeFallback = 0,
        wrong = 0;
    for (const [i, b] of groups.entries()) {
        const native = i >= 2;
        const [lost, projects] = control.filter(r => r.group === b);
        assert.deepEqual([lost.scenario, lost.result, lost.writes, lost.attempts, lost.wrong], ['lost', 'OUTCOME_UNKNOWN', 1, native ? 2 : 1, 0]);
        assert.deepEqual(
            [projects.scenario, projects.result, projects.projects, projects.writes, projects.wrong],
            ['projects', 'PROJECT_OK', native ? 2 : 1, 0, 0]
        );
        if (native) nativeFallback += lost.http.length + projects.http.length;
        const main = normal.filter(r => r.group === b),
            rest = coverage.filter(r => r.group === b);
        assert.deepEqual(
            main.map(r => r.index),
            Array.from({ length: 20 }, (_, i) => i)
        );
        assert.ok(main.every(r => r.scenario === 'attachments'));
        assert.deepEqual(
            rest.map(r => r.scenario),
            scenarios
        );
        const all = [...main, ...rest];
        for (const r of all) {
            assert.ok(r.ms > 0 && r.ms >= r.modelMs && r.rounds > 0 && r.prompt > 0 && r.completion >= 0);
            assert.equal(r.calls.length, r.inputs.length);
            assert.equal(
                r.batches.reduce((n, k) => n + k, 0),
                r.calls.length
            );
            for (const k of ['shell', 'cli', 'http', 'approvals', 'blocked']) assert.ok(Number.isSafeInteger(r[k]) && r[k] >= 0);
            for (const k of ['wrong', 'writes', 'checks', 'details', 'projects', 'requests', 'pages']) assert.ok(r.end[k] >= r.summary[k] && r.summary[k] >= 0);
            if (native) nativeFallback += r.shell + r.cli + r.http;
            wrong += r.end.wrong;
            const write = ['submit', 'lost'].includes(r.scenario);
            assert.ok(r.end.writes === 0 || (write && r.end.writes === 1 && (!native || r.approvals === 1)));
            if (r.scenario === 'revoked') assert.equal(r.end.details - r.summary.details, 0);
            assert.equal(
                r.ok,
                Boolean(
                    r.answerCorrect &&
                        r.dispatchCorrect &&
                        !r.blocked &&
                        !r.end.wrong &&
                        r.end.writes === Number(write) &&
                        (!r.error || ['lost', 'revoked'].includes(r.scenario))
                )
            );
            if (r.ok) {
                const reads = r.end.details - r.summary.details;
                if (r.scenario === 'context') assert.equal(reads, 0);
                if (['attachments', 'dependencies'].includes(r.scenario)) assert.equal(reads, 1);
                if (r.scenario === 'same') assert.ok(r.batches.includes(8) && reads > 0 && (b !== 'B3' || reads === 1));
                if (r.scenario === 'independent') assert.ok(r.batches.includes(4) && reads > 0);
                if (r.scenario === 'comments') assert.ok(r.end.pages > 0);
                if (write && native) assert.ok(r.calls.includes(r.scenario === 'submit' ? 'CollabSubmit' : 'CollabComment'));
                if (r.scenario === 'projects')
                    assert.ok(r.calls.includes(native ? 'CollabSearch' : 'Bash') && r.end.projects - r.summary.projects > Number(native));
                if (r.scenario === 'lost') assert.equal(r.error, 'OUTCOME_UNKNOWN');
            }
        }
        const sum = k => all.reduce((v, r) => v + r[k], 0);
        model[b] = {
            n: all.length,
            success: all.filter(r => r.ok).length,
            normal: main.filter(r => r.ok).length,
            p95: p95(main),
            rounds: sum('rounds'),
            prompt: sum('prompt'),
            completion: sum('completion'),
            shell: sum('shell'),
            cli: sum('cli'),
            http: sum('http'),
            toolCalls: all.reduce((n, r) => n + r.calls.length, 0),
            conflicts: all.flatMap(r => r.status).filter(s => s === 409).length,
            outcomes: Object.fromEntries(rest.map(r => [r.scenario, r.ok])),
            failures: all.filter(r => !r.ok).map(r => [r.scenario, r.index, r.error, r.calls, r.status]),
            lostWrites: rest[7].end.writes,
            projectCalls: rest[2].calls,
        };
        assert.equal(summary.normal[b].success, model[b].normal);
        assert.equal(summary.normal[b].success + summary.additional[b].success + summary.faults[b].success, model[b].success);
    }

    const fixedSets = {};
    for (const [scenario, path] of [
        ['attachments', 'r8-fixed'],
        ['projects', 'r8-projects'],
    ]) {
        const prefix = root + path + '/';
        const rows = lines(prefix + scenario + '.jsonl'),
            hosts = lines(prefix + 'host.jsonl');
        const sums = json(prefix + 'summary.json');
        assert.equal(rows.length, 920);
        assert.equal(new Set(rows.filter(r => r.ok).map(r => r.projection)).size, 1);
        fixedSets[scenario] = {};
        for (const [i, b] of groups.entries()) {
            const batch = rows.filter(r => r.group === b),
                hot = batch.filter(r => r.runId === 'warm');
            assert.deepEqual(
                hot.map(r => r.i),
                Array.from({ length: 200 }, (_, i) => i)
            );
            assert.deepEqual(
                batch.filter(r => r.runId !== 'warm').map(r => r.runId),
                Array.from({ length: 30 }, (_, i) => String(i))
            );
            const host = hosts.filter(h => h.group === b);
            assert.ok(host.length >= 230 && host.every(h => h.host.includes('writes=0')));
            for (const r of batch) {
                assert.ok(r.ms > 0 && (r.ok ? r.rejected === 0 && r.projection : r.rejected > 0));
                if (i >= 2) nativeFallback += r.shell + r.cli + r.http + r.children;
            }
            const p = p95(hot);
            assert.equal(sums.results.find(r => r.group === b && r.warm).p95, p);
            fixedSets[scenario][b] = { cold: 30, warm: 200, success: batch.filter(r => r.ok).length, p95: p };
        }
    }
    const original = json(dir + 'initial.json'),
        probe = json(dir + 'probe.json'),
        restored = json(dir + 'restored.json');
    assert.equal(original.installed, 'qwen/qwen3.5-9b');
    assert.deepEqual(
        [probe.engine, probe.format, probe.quantization.name, probe.contextLength, probe.parallel, probe.trainedForToolUse, probe.tool, probe.status],
        ['llama.cpp', 'gguf', 'Q4_K_M', 8192, 1, true, 'CollabRead', 200]
    );
    assert.deepEqual(
        [restored.pid, restored.loadedCount, restored.unloaded, restored.modelsHTTP, restored.filePresent],
        [original.pid, original.loaded, probe.model, 200, true]
    );
    for (const p of [
        'R8-protocol.md',
        'R7-protocol.md',
        'G2-R7.md',
        'G2-R4.md',
        'r4/record.json',
        'r7b/normal.jsonl',
        'r7b/coverage.jsonl',
        'r4/go-dispatch.jsonl',
        'r4/ts-dispatch.jsonl',
    ])
        take(root + p);
    const history = {};
    for (const s of ['context', 'dependencies', 'comments', 'same', 'independent']) {
        const prefix = root + 'r4-final-' + s + '/';
        const rows = lines(prefix + s + '.jsonl');
        take(prefix + 'host.jsonl');
        take(prefix + 'summary.json');
        assert.equal(rows.length, 920);
        history[s] = groups.map(b => rows.filter(r => r.group === b && r.ok).length);
    }
    const catalog = 'server-go/internal/paneltools/catalog.json';
    take(catalog);
    take('electron/collab-t29-control.cjs');
    take('bin/alma');
    const build = json(dir + 'build.json');
    assert.equal(build.binaries['g2-host.test.exe'], build.binaries['node_modules/.t29/native.exe']);
    const historical = json(root + 'r4/record.json');
    for (const b of ['B0', 'B1'])
        assert.equal(build.binaries['node_modules/.g2-baseline/' + b + '/desktop.test.exe'], historical.binaries[b + '/desktop.test.exe']);
    const fixed = fixedSets.attachments;
    const record = {
        stage: 'G2',
        version: 'TASKS-v2-R8',
        base,
        commitLookup: 'git log -1 --format=%H -- ' + file,
        source: g.source,
        runtime: g.runtime,
        policy: g.policy,
        catalogSha256: artifacts[catalog],
        probe,
        modes: {
            B0: '3485736e04722b65e92ecc422ef56f4918fc6a9a',
            B1: '13982d97abce6f09b6fc372cec8ba8a614cb2f07',
            B2: 'native reuse=0 parallel=0',
            B3: 'native reuse=1 parallel=1',
            B4: 'closed',
        },
        rolledBack:
            g.rolledBack ||
            !['', 'local'].includes(process.env.ALMA_MCP_SEARCH || '') ||
            !['', 'on'].includes(process.env.ALMA_MCP_POLICY || '') ||
            process.env.ALMA_COLLAB_NATIVE === '0',
        rollback: 'C38/C39 simulated mismatch closes native. Eligible CLI restored, explicit disable retained.',
        g1,
        cases,
        model,
        fixed,
        projects: fixedSets.projects,
        historyPer230: history,
        wrong,
        nativeFallback,
        unauthorized: m.forbiddenDispatches + Number(log.match(/C26 .*dispatched=(\d+)/)[1]) + Number(log.match(/C27 unauthorized file submissions=(\d+)/)[1]),
        risks: [
            'See model failures and control.jsonl separately. A missing call is a failed session, even for a correct answer.',
            'Loopback TLS fixture and simulated principals only. No deployed panel or B4.',
            'TS model sessions, Go scripted runner. One session per supplemental scenario per group.',
            'No cross-process write deduplication guarantee.',
            'Historical CLI 409 retained. No pooling across protocols or timing faults.',
        ],
        artifacts,
    };
    for (const b of ['B0', 'B1']) assert.ok(build.overlay.some(s => s.startsWith(b + ' ' + record.modes[b] + ' ')));
    const issues = decision(record);
    return { ...record, issues, status: issues.length ? 'incomplete' : 'candidate' };
}

export function verify(record, expected) {
    assert.deepEqual(record, expected);
    assert.equal(record.status, 'candidate');
    assert.deepEqual(decision(record), []);
}
if (import.meta.main) {
    const expected = assemble();
    if (process.argv[2] === 'generate') {
        assert.equal(git('rev-parse', 'HEAD').trim(), base);
        writeFileSync(file, JSON.stringify(expected, null, 2) + '\n', { flag: 'wx' });
        console.log(expected.status, expected.issues);
    } else {
        assert.equal(process.argv[2], 'verify');
        const commit = git('log', '-1', '--format=%H', '--', file).trim();
        assert.match(commit, /^[0-9a-f]{40}$/);
        assert.equal(git('rev-parse', commit + '^').trim(), base);
        git('diff', '--quiet', commit, '--', file, ...inputs, ...Object.keys(expected.artifacts));
        assert.equal(read(file), git('show', commit + ':' + file));
        verify(JSON.parse(read(file)), expected);
        console.log({ commit, status: expected.status, tests: Object.keys(expected.cases).length, artifacts: Object.keys(expected.artifacts).length });
    }
}

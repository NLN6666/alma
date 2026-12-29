import { readFileSync, writeFileSync } from 'node:fs';
import { isDeepStrictEqual } from 'node:util';
import { pathToFileURL } from 'node:url';
import { createHash } from 'node:crypto';
const root = 'shared/mcp-p0/';
const load = file => readFileSync(file, 'utf8').replaceAll('\r\n', '\n');
const sha = s => createHash('sha256').update(s).digest('hex');
const protocol = JSON.parse(load(root + 'protocol.json'));
const source = load(root + 'v1.json');
if (sha(source) !== protocol.sha256LF) throw Error('Fixture hash mismatch');
const fixture = JSON.parse(source);
function unique(rows, label) {
    if (!Array.isArray(rows)) throw Error('Missing ' + label);
    const result = new Map(rows.map(r => [r.id, r]));
    if (result.size !== rows.length || rows.some(r => !r.id)) throw Error('Duplicate or empty ID in ' + label);
    return result;
}
const expected = unique(fixture.samples, 'fixture');
function indexOf(replay, label) {
    const rows = unique(replay.samples, label);
    if (
        replay.version !== protocol.version ||
        replay.policy !== protocol.policy ||
        rows.size !== expected.size ||
        (replay.tokenizer !== undefined && replay.tokenizer !== 'bm25-v1')
    )
        throw Error('Incompatible ' + label);
    for (const [id, reference] of expected) {
        const row = rows.get(id);
        if (!row || row.split !== reference.split || row.subset !== reference.subset) throw Error('Wrong sample ' + label + ' ' + id);
        for (const k of ['visible', 'ranked', 'active']) {
            if (!Array.isArray(row[k]) || new Set(row[k]).size !== row[k].length || row[k].some(n => !reference.visible.includes(n)))
                throw Error('Invalid ' + k + ' ' + label + ' ' + id);
        }
        if (
            row.ranked.length > protocol.search.limit ||
            row.active.length > protocol.search.defaultActivation ||
            row.active.some(n => !row.ranked.includes(n)) ||
            row.ranked.some(n => !row.visible.includes(n))
        )
            throw Error('Invalid activation ' + id);
        unique(row.decisions, label + ' decisions ' + id);
        unique(row.targets, label + ' targets ' + id);
    }
    return rows;
}
export function compare(ts, go) {
    const left = indexOf(ts, 'ts'),
        right = indexOf(go, 'go');
    const counts = {
        visible: 0,
        ranked: 0,
        active: 0,
        decision: 0,
        reason: 0,
        decisions: 0,
        targets: 0,
        searchStatus: 0,
        first: 0,
        hits: 0,
        total: 0,
        commonProbes: 0,
        commonDifferences: 0,
        onlyTs: 0,
        onlyGo: 0,
    };
    const diff = [],
        invalid = [];
    let targetProbes = 0;
    for (const [id, reference] of expected) {
        const a = left.get(id),
            b = right.get(id),
            fields = {};
        targetProbes += a.targets.length;
        for (const [side, row] of [
            ['ts', a],
            ['go', b],
        ]) {
            const checks = {
                visible: isDeepStrictEqual([...row.visible].sort(), [...reference.visible].sort()),
                probes: isDeepStrictEqual(
                    row.decisions.map(d => d.id),
                    row.active
                ),
                targetCoverage:
                    reference.subset === 'unauthorized'
                        ? row.targets.length === 1 && row.targets[0].decision === 'DENY' && row.targets[0].reason === 'SCOPE_DENIED'
                        : isDeepStrictEqual(row.targets.map(d => d.id).sort(), Object.keys(reference.allowedArgs).sort()),
                searchStatus:
                    reference.split === 'control' ? row.searchStatus === undefined : typeof row.searchStatus === 'string' && row.searchStatus.length > 0,
                validDecision: [row, ...row.decisions, ...(row.targets ?? [])].every(
                    d => ['ALLOW', 'DENY', 'ASK'].includes(d.decision) && !!d.reason && (d.decision === 'ALLOW') === (d.reason === 'OK')
                ),
                top: row.active.length ? row.decision === row.decisions[0]?.decision && row.reason === row.decisions[0]?.reason : row.decision === 'DENY',
                negative: reference.groups.length > 0 || row.active.length === 0,
                total: row.total === reference.groups.length,
                hits: row.hits === reference.groups.filter(group => group.some(n => row.ranked.includes(n))).length,
                first: row.first === reference.groups.some(group => group.includes(row.ranked[0])),
                dispatched: row.dispatched === undefined || row.dispatched === 0,
            };
            for (const [key, ok] of Object.entries(checks)) if (!ok) invalid.push({ id, side, key, value: row[key] });
        }
        for (const key of ['visible', 'ranked', 'active', 'decision', 'reason', 'decisions', 'targets', 'searchStatus', 'hits', 'first', 'total']) {
            const normalize = v => (key === 'visible' ? [...v].sort() : key === 'targets' && v ? [...v].sort((x, y) => x.id.localeCompare(y.id)) : v);
            if (!isDeepStrictEqual(normalize(a[key]), normalize(b[key]))) {
                fields[key] = { ts: a[key] ?? null, go: b[key] ?? null };
                counts[key]++;
            }
        }
        for (const d of a.decisions) {
            const other = b.decisions.find(o => o.id === d.id);
            if (!other) {
                counts.onlyTs++;
                continue;
            }
            counts.commonProbes++;
            if (d.decision !== other.decision || d.reason !== other.reason) counts.commonDifferences++;
        }
        counts.onlyGo += b.decisions.filter(d => !a.decisions.some(o => o.id === d.id)).length;
        if (Object.keys(fields).length) diff.push({ id, fields });
    }
    for (const [side, replay] of [
        ['ts', ts],
        ['go', go],
    ]) {
        const frozen = replay.samples.filter(r => r.split === 'frozen'),
            positive = frozen.filter(r => r.total > 0),
            single = positive.filter(r => r.total === 1);
        const calculated = {
            positiveN: positive.length,
            singleN: single.length,
            negativeN: frozen.length - positive.length,
            recall: positive.reduce((sum, r) => sum + r.hits / r.total, 0) / positive.length,
            first: single.filter(r => r.first).length,
            negative: frozen.filter(r => !r.total).flatMap(r => r.active),
            misses: positive
                .filter(r => r.hits < r.total || (r.total === 1 && !r.first))
                .map(r => r.id)
                .sort(),
        };
        for (const [key, value] of Object.entries(calculated)) {
            const provided = replay.metrics?.[key];
            if (!isDeepStrictEqual(Array.isArray(provided) ? [...provided].sort() : provided, value)) invalid.push({ side, key, provided, calculated: value });
        }
        for (const key of ['auxModelCalls', 'forbiddenDispatches'])
            if (replay.metrics?.[key] !== undefined && replay.metrics[key] !== 0) invalid.push({ side, key, value: replay.metrics[key] });
    }
    return { samples: expected.size, targetProbes, counts, invalid, diff, equal: !diff.length && !invalid.length };
}
export function compareContracts(ts, go) {
    const differences = [];
    for (const [kind, ids, fields] of [
        ['samples', fixture.samples.map(s => s.id), ['normalized', 'tokens']],
        [
            'records',
            fixture.tools.map(t => t.id),
            [
                'key',
                'apiName',
                'source',
                'serverId',
                'serverAlias',
                'nativeName',
                'operation',
                'resource',
                'aliases',
                'description',
                'inputSchema',
                'annotations',
                '_meta',
                'effect',
                'evidence',
                'classificationSource',
                'conflict',
                'revision',
            ],
        ],
    ]) {
        const indexes = [ts, go].map(side => {
            if (side.tokenizer !== 'bm25-v1' || side[kind].length !== ids.length) throw Error('Incomplete ' + kind);
            return unique(
                side[kind].map(r => ({ ...r, id: kind === 'records' ? r.apiName : r.id })),
                kind
            );
        });
        for (const id of ids) {
            const [a, b] = indexes.map(index => index.get(id));
            for (const field of fields) {
                if (!a || !b || !Object.hasOwn(a, field) || !Object.hasOwn(b, field) || !isDeepStrictEqual(a[field], b[field]))
                    differences.push({ kind, id, field, ts: a?.[field], go: b?.[field] });
            }
        }
    }
    return { records: ts.records.length, queries: ts.samples.length, differences };
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
    const ts = load(root + 'ts-g1.json'),
        go = load(process.argv[2]);
    const remote = JSON.parse(go);
    const report = compare(JSON.parse(ts), remote);
    const tsContract = load(root + 'ts-normalization.json');
    const goContract = load(new URL('./go-normalization.json', pathToFileURL(process.argv[2])));
    report.contract = { tsSha256LF: sha(tsContract), goSha256LF: sha(goContract), ...compareContracts(JSON.parse(tsContract), JSON.parse(goContract)) };
    if (report.contract.differences.length) report.equal = false;
    // A matching ranking cannot stand in for missing dispatch evidence.
    for (const key of ['auxModelCalls', 'forbiddenDispatches']) if (remote.metrics?.[key] !== 0) report.invalid.push({ side: 'go', key });
    if (remote.tokenizer !== 'bm25-v1') report.invalid.push({ side: 'go', key: 'tokenizer' });
    for (const row of remote.samples) if (row.dispatched !== 0) report.invalid.push({ id: row.id, side: 'go', key: 'dispatched' });
    if (report.invalid.length) report.equal = false;
    console.log(report.counts, 'invalid', report.invalid.length);
    writeFileSync(
        root + 'ts-go-diff.json',
        JSON.stringify({ version: protocol.version, fixtureSha256LF: sha(source), tsSha256LF: sha(ts), goSha256LF: sha(go), ...report }, null, 2) + '\n'
    );
    if (!report.equal) process.exitCode = 1;
}

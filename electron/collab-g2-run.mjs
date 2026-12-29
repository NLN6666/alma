import { build } from 'esbuild';
import { spawnSync } from 'node:child_process';
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { cpus } from 'node:os';

const entry = 'node_modules/.g2-bench.cjs';
await build({ entryPoints: ['electron/collab-g2-bench.ts'], platform: 'node', bundle: true, packages: 'external', outfile: entry, format: 'cjs' });
if (process.argv[2] && !/^[a-z0-9-]+$/.test(process.argv[2])) throw Error('Invalid run name');
const scenario = process.argv[3] ?? 'attachments';
if (!['attachments', 'context', 'dependencies', 'comments', 'projects', 'same', 'independent'].includes(scenario)) throw Error('Invalid scenario');
const dir = 'shared/mcp-g2/' + (process.argv[2] ? process.argv[2] + '/' : '');
mkdirSync(dir, { recursive: true });
const file = dir + scenario + '.jsonl';
writeFileSync(file, '', { flag: 'wx' });
writeFileSync(dir + 'host.jsonl', '', { flag: 'wx' });
const groups = ['B0', 'B1', 'B2', 'B3'];
for (const run of [...Array(30).keys(), 'warm']) {
    for (const group of groups) {
        const r = spawnSync(process.execPath, [entry, group, String(run), scenario], { encoding: 'utf8', timeout: 485000, maxBuffer: 4 << 20 });
        const rows = r.stdout.split(/\r?\n/).filter(l => l.startsWith('{"group"'));
        const host = r.stdout.split(/\r?\n/).filter(l => l.startsWith('{"host"'));
        if (host.length) appendFileSync(dir + 'host.jsonl', host.join('\n') + '\n');
        if (rows.length) appendFileSync(file, rows.join('\n') + '\n');
        if (r.status !== 0 || rows.length !== (run === 'warm' ? 200 : 1)) throw Error(group + ' ' + run + ' ' + r.stderr.slice(-800));
        console.log(group, run, rows.length);
    }
}
const all = readFileSync(file, 'utf8')
    .trim()
    .split('\n')
    .map(l => JSON.parse(l));
const results = [];
for (const group of groups)
    for (const warm of [false, true]) {
        const rows = all.filter(r => r.group === group && (r.runId === 'warm') === warm);
        const ok = rows.filter(r => r.ok);
        const width = scenario === 'same' ? 8 : scenario === 'independent' ? 4 : 1;
        const expected = group === 'B0' || group === 'B1' ? width : 0;
        if (rows.some(r => r.shell !== 0 || r.cli !== expected || r.children !== expected || r.http !== expected))
            throw Error('unexpected process or local HTTP dispatch in ' + group);
        const q = (f, p) => ok.map(f).sort((a, b) => a - b)[Math.ceil(ok.length * p) - 1];
        const sum = k => rows.reduce((s, r) => s + r[k], 0);
        results.push({
            group,
            warm,
            n: rows.length,
            success: ok.length,
            p50: q(r => r.ms, 0.5),
            p95: q(r => r.ms, 0.95),
            setupP95: q(r => r.setupMs, 0.95),
            http: sum('http'),
            cli: sum('cli'),
            shell: sum('shell'),
            children: sum('children'),
            bytes: sum('bytes'),
        });
    }
console.table(results);
writeFileSync(dir + 'summary.json', JSON.stringify({ node: process.version, cpu: cpus()[0].model, results }, null, 2) + '\n');

// Run from the repository root. esbuild never writes the transient worker to disk.
import { buildSync } from 'esbuild';
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { cpus, platform, arch } from 'node:os';

const base = 'shared/mcp-p0/';
const protocol = JSON.parse(readFileSync(base + 'protocol.json', 'utf8'));
const { catalogueSizes, coldProcesses, warmQueries } = protocol.timing;
const source = buildSync({
    bundle: true,
    write: false,
    platform: 'node',
    format: 'cjs',
    stdin: {
        resolveDir: process.cwd(),
        contents: `
import {describe} from './electron/mcp-policy';
import {LocalIndex} from './electron/tools/localSearch';
const [size,n]=process.argv.slice(2).map(Number);
const input=JSON.parse(require('node:fs').readFileSync('shared/mcp-p0/v1.json','utf8')).tools;
const begin=performance.now();
const rows=Array.from({length:size},(_,i)=>{
    const t=input[i%input.length];
    const server=t.server+'_'+Math.floor(i/input.length);
    return describe(server,server+'__'+t.name,{name:t.name,inputSchema:t.inputSchema,annotations:t.annotations,description:t.description});
});
const names=new Set(rows.map(t=>t.apiName));
const index=new LocalIndex(rows,{principal:'U1',workspace:'A',role:'main',policyRevision:'synthetic-u1-v1',current:()=>true});
const run=()=>index.search({query:'这个 PR 的检查过了吗',type:'mcp'},name=>names.has(name));
const measure=()=>{
    const output=run();
    if(![...output.tools,...output.candidates].some(t=>t.name==='get_checks')) throw Error('no checks');
};
measure();
const cold=performance.now()-begin;
const hot=Array.from({length:n},()=>{const t=performance.now();measure();return performance.now()-t;});
console.log(JSON.stringify({cold,hot}));
`,
    },
}).outputFiles[0].text;
const stats = values => {
    const rank = [...values].sort((a, b) => a - b);
    return { n: rank.length, p50: rank[Math.ceil(rank.length * 0.5) - 1], p95: rank[Math.ceil(rank.length * 0.95) - 1], raw: values };
};
const results = catalogueSizes.map(size => {
    const cold = [],
        wall = [],
        hot = [];
    for (let i = 0; i < coldProcesses; i++) {
        const start = performance.now();
        const run = JSON.parse(execFileSync(process.execPath, ['-', String(size), '0'], { input: source, encoding: 'utf8' }));
        wall.push(performance.now() - start);
        cold.push(run.cold);
    }
    hot.push(...JSON.parse(execFileSync(process.execPath, ['-', String(size), String(warmQueries)], { input: source, encoding: 'utf8' })).hot);
    const result = { size, cold: stats(cold), processWall: stats(wall), hot: stats(hot) };
    console.log(size, result.cold.p50, result.cold.p95, result.hot.p50, result.hot.p95);
    return result;
});
writeFileSync(
    base + 'ts-timing.json',
    JSON.stringify(
        {
            version: protocol.version,
            platform: platform(),
            arch: arch(),
            cpu: cpus()[0].model,
            node: process.version,
            units: 'ms',
            cold: 'build records and BM25 index plus first lookup in each fresh process',
            hot: 'same query after one warmup',
            results,
        },
        null,
        2
    ) + '\n'
);

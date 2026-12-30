// Verify the dev import and its reviewed delta, not a new R8 benchmark.
import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { decision } from './collab-g2-record.mjs';

const run = (cmd, ...args) => execFileSync(cmd, args, { encoding: 'utf8', maxBuffer: 32e6 }).trim();
const git = (...args) => run('git', ...args);
const read = path => readFileSync(path, 'utf8').replaceAll('\r\n', '\n');
const sha = path => createHash('sha256').update(read(path)).digest('hex');
const root = 'shared/mcp-g2/';
const approval = root + 'r8-pass.json';
const g1 = root + 'r8-g1/shared/mcp-p0/g1-record.json';
const g2 = root + 'r8/g2-record.json';
const migration = 'shared/mcp-g3/dev-migration.json';
assert.equal(sha(migration), '5b59aa2c05ef80c494ce8aab9cae33d02d82e618de7b18634b5c960b430fad38');
const delta = JSON.parse(read(migration));
git('merge-base', '--is-ancestor', delta.import, delta.base);
git('merge-base', '--is-ancestor', delta.base, 'HEAD');
for (const [path, digest] of Object.entries(delta.historical)) assert.equal(sha(path), digest, path);
git('diff', '--quiet', delta.import, '--', ...Object.keys(delta.historical));
git('diff', '--quiet', delta.base, '--', ...Object.keys(delta.artifacts));
assert.equal(sha(approval), '3323c57f6ca83f52f9047a3b9f8e17476fe86fbc23e7b41c16407bce9d11202f');
const pass = JSON.parse(read(approval));
const { commit, policy } = pass;
for (const [file, stage] of [
    [g1, 'G1'],
    [g2, 'G2'],
]) {
    assert.equal(git('log', '-1', '--format=%H', '--', file), delta.import);
    assert.equal(sha(file), pass[stage].sha256);
    const r = JSON.parse(read(file));
    assert.equal(r.policy, policy);
    assert.equal(r.version, pass[stage].version);
    assert.equal(r.status, 'candidate');
    assert.equal(r.rolledBack, false);
    assert.equal(Object.keys(r.cases).length, pass[stage].total);
    assert.equal(r.runtime.go, run('go', 'version'));
    assert.equal(r.runtime.node, process.version);
}
const record = JSON.parse(read(g2));
assert.equal(record.base, '3809929daae74fcc3c11605734c3bca5cabc4f26');
assert.deepEqual(decision(record), []);
assert.equal(Object.keys(record.artifacts).length, 77);
const original = JSON.parse(read('shared/mcp-p0/g1-pass.json'));
for (const bundle of [original, record]) {
    for (const [path, digest] of Object.entries(bundle.artifacts)) assert.equal(sha(path), delta.artifacts[path] ?? digest, path);
}
git('diff', '--quiet', delta.base, '--', g2, ...Object.keys(original.artifacts), ...Object.keys(record.artifacts));
console.log({ base: delta.base, historicalR8: commit, policy, scope: delta.scope, B4: delta.B4, modelPerformanceRetested: delta.modelPerformanceRetested });

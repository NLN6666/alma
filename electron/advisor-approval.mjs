// Verify the approved ancestor without treating this descendant as the
// measured R8 source. Runtime admission separately pins the same bytes.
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
assert.equal(sha(approval), '3323c57f6ca83f52f9047a3b9f8e17476fe86fbc23e7b41c16407bce9d11202f');
const pass = JSON.parse(read(approval));
const { commit, policy } = pass;
git('merge-base', '--is-ancestor', commit, 'HEAD');
for (const [file, stage] of [
    [g1, 'G1'],
    [g2, 'G2'],
]) {
    assert.equal(git('log', '-1', '--format=%H', '--', file), commit);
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
assert.equal(record.base, git('rev-parse', commit + '^'));
assert.deepEqual(decision(record), []);
assert.equal(Object.keys(record.artifacts).length, 77);
for (const [path, digest] of Object.entries(record.artifacts)) assert.equal(sha(path), digest, path);
git('diff', '--quiet', commit, '--', g2, ...Object.keys(record.artifacts));
console.log({ commit, policy, G1: pass.G1.total, G2: pass.G2.total, artifacts: 77, scope: pass.scope, B4: pass.B4 });

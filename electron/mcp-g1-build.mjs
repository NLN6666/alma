import fs from 'node:fs/promises';
import path from 'node:path';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import * as esbuild from 'esbuild';

// Exercise only the server entry, without overwriting a developer's bin/.
const root = process.cwd();
const { version } = JSON.parse(await fs.readFile('package.json', 'utf8'));
const script = await fs.readFile('scripts/build-server.ts', 'utf8');
const options = script.slice(script.indexOf('const result = await esbuild.build('), script.indexOf('if (result.errors'));
assert.ok(options.startsWith('const result'));
const build = new Function('root', 'fs', 'path', 'esbuild', 'version', 'return (async()=>{' + options + 'return result})()');
const result = await build(root, fs, path, { build: opts => esbuild.build({ ...opts, write: false, metafile: true }) }, version);
const modules = ['electron/mcp-stage.ts', 'electron/mcp-host.ts', 'electron/tools/builtInTools.ts'];
for (const mod of modules) assert.ok(result.metafile.inputs[mod]);
const bundle = result.outputFiles[0].contents;
const dir = await fs.mkdtemp(path.join(root, 'node_modules/.g1-probe-'));
const entry = path.join(dir, 'server.mjs');
const flags = ['ALMA_COLLAB_NATIVE', 'ALMA_ADVISOR', 'ALMA_ADVISOR_LIVE', 'ALMA_ADVISOR_DELEGATE'];
const results = [];
try {
    await fs.writeFile(entry, bundle);
    for (const key of ['ALMA_G1', 'ALMA_G2'])
        for (const state of ['absent', 'failed', 'wrong-version', 'rollback']) {
            const env = { ...process.env, ...Object.fromEntries(flags.map(f => [f, '1'])) };
            delete env.ALMA_G1;
            delete env.ALMA_G2;
            if (state !== 'absent') env[key] = state;
            const child = spawnSync(process.execPath, [entry, '--version'], { env, encoding: 'utf8', timeout: 15000 });
            assert.equal(child.status, 0, child.stderr.slice(-500));
            assert.equal(child.stdout.trim(), version);
            for (const term of ['GATE_CLOSED', ...flags]) assert.ok(child.stderr.includes(term));
            results.push({ key, state, version: child.stdout.trim(), stderr: child.stderr.trim() });
        }
} finally {
    await fs.unlink(entry);
    await fs.rmdir(dir);
}
await fs.writeFile(
    'shared/mcp-p0/ts-host-build.json',
    JSON.stringify(
        { version, sha256: createHash('sha256').update(bundle).digest('hex'), bytes: bundle.length, warnings: result.warnings.length, modules, results },
        null,
        2
    ) + '\n'
);

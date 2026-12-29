import { readFileSync, writeFileSync, mkdirSync, existsSync } from 'node:fs';
import { spawnSync, execFileSync } from 'node:child_process';
import { dirname } from 'node:path';

// Keep the approved P3 bundle immutable. The P3 recorder writes its fixed
// paths, so retain the fresh evidence separately before restoring those bytes.
const name = process.argv[2] || 'replay';
if (!/^[a-z0-9-]+$/.test(name)) throw Error('Invalid replay name');
const dest = 'shared/mcp-g2/' + name + '/';
if (existsSync(dest)) throw Error('Use a fresh replay output path');
const paths = execFileSync('git', ['ls-files', 'shared/mcp-p0/*.json', 'server-go/docs/go-*.json', 'server-go/docs/ts-go-diff.json'], { encoding: 'utf8' })
    .trim()
    .split('\n');
execFileSync('git', ['diff', '--quiet', '--', ...paths]);
const originals = new Map(paths.map(p => [p, readFileSync(p)]));
const replay = spawnSync('bash', ['electron/mcp-g1-replay.sh'], { stdio: 'inherit' });
for (const [path, data] of originals) {
    const current = readFileSync(path);
    if (!data.equals(current)) {
        mkdirSync(dirname(dest + path), { recursive: true });
        writeFileSync(dest + path, current, { flag: 'wx' });
        writeFileSync(path, data);
    }
}
process.exitCode = replay.status ?? 1;

import { execFileSync } from 'node:child_process';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { resolve, basename } from 'node:path';
import assert from 'node:assert/strict';

// Compile the unmodified historical desktop business code and the same local
// read sandbox. Do not change HEAD or use another checkout.
const git = (...args) => execFileSync('git', args, { encoding: 'utf8', maxBuffer: 32e6 });
const fixture = 'desktop-native/internal/app/collab_control_test.go';
const original = readFileSync(fixture, 'utf8').replaceAll('\r\n', '\n');
const end = original.indexOf('saved, _ := json.Marshal(data)');
assert.ok(end > 0);
const readOnly =
    original
        .slice(0, end)
        .replace('panelTestServer(t, http.HandlerFunc(', 'httptest.NewTLSServer(http.HandlerFunc(')
        .replace('defer panel.Close()', 'defer panel.Close()\n\tpanelTestCA(t,panel,"roots")')
        // The C37 native confirmation harness depends on post-G1 desktop APIs.
        .replace(/if c37 && msg\.Tool == "catalog"[^]*?(?=if code == 403)/, 'code, out := a.brIabHandle(r)\n')
        .replace(/if a\.collab\.grant\.turn\.Load\(\) == nil \{[^}]+\}/, '') + '}\n';
assert.ok(!readOnly.includes('.turn.Load()'));
// Reuse the same test CA loader even before the shared transport existed.
const helper = readFileSync('desktop-native/internal/app/collab_mcp_client_test.go', 'utf8').replaceAll('\r\n', '\n');
const ca = helper.slice(helper.indexOf('func panelTestCA('), helper.indexOf('func panelTestRequest('));
assert.ok(ca.startsWith('func panelTestCA(') && ca.includes('x3CA.setting = file'));
const fixtureSource = readOnly.replace('"encoding/base64"', '"encoding/base64"\n\t"encoding/pem"') + ca;
for (const [group, revision] of [
    ['B0', '3485736e04722b65e92ecc422ef56f4918fc6a9a'],
    ['B1', '13982d97abce6f09b6fc372cec8ba8a614cb2f07'],
]) {
    const base = resolve('node_modules', process.argv[2] === 't29' ? '.t29' : '.g2-baseline', group);
    mkdirSync(base, { recursive: true });
    assert.equal(git('diff', revision, '--', 'bin/alma'), '');
    const Replace = {};
    const diff = git('diff', '--no-renames', '--name-status', revision, '--', 'desktop-native').trim().split('\n');
    for (const line of diff) {
        const [kind, file] = line.split('\t');
        assert.ok(file.endsWith('.go') && ['A', 'M'].includes(kind));
        if (file === fixture) continue;
        if (kind === 'A') {
            Replace[resolve(file)] = '';
            continue;
        }
        const path = resolve(base, file.replaceAll('/', '_'));
        writeFileSync(path, git('show', revision + ':' + file));
        Replace[resolve(file)] = path;
    }
    Replace[resolve(fixture)] = resolve(base, basename(fixture));
    writeFileSync(Replace[resolve(fixture)], group === 'B0' ? fixtureSource : readOnly);
    const overlay = resolve(base, 'overlay.json');
    writeFileSync(overlay, JSON.stringify({ Replace }, null, 2));
    execFileSync(
        'go',
        ['test', '-C', 'desktop-native', '-mod=readonly', '-overlay', overlay, './internal/app', '-c', '-o', resolve(base, 'desktop.test.exe')],
        { stdio: 'inherit' }
    );
    console.log(group, revision, diff.length);
}

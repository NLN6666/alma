import { describe, expect, it } from 'vitest';
import type { CliRunner } from './board/issues';
import { readGitea } from './gitea-reader';

const host = 'https://code.test/team', repo = 'one/repo', account = '9007199254740993';
const target = { host, repo, repository: '2', account, user: 'lee', kind: 'pull', number: '4' };
const head = 'a'.repeat(40), base = 'b'.repeat(40);
const pr = { title: 'Fix', state: 'open', number: 4, head: { sha: head }, base: { sha: base }, html_url: `${host}/${repo}/pulls/4` };
const active = [{ host, user: 'lee', credential_available: true }];
const metadata = { full_name: repo, html_url: `${host}/${repo}`, id: 2, empty: false };
function reader(reply: (key: string, index: number) => unknown) {
    const calls: string[] = [];
    const run: CliRunner = async (cmd, args) => {
        expect(cmd).toBe('gt');
        if (args[0] === 'api') expect(args.slice(1, -1)).toEqual(['--host', host, '--user', 'lee', '--no-input', '-X', 'GET']);
        const key = args[0] === 'api' ? args.at(-1)!.replace('repos/one/repo', '') : 'active';
        const index = calls.filter(k => k === key).length;
        calls.push(key);
        const data = reply(key, index) ?? ({ active, '': metadata, '/pulls/4': pr } as Record<string, unknown>)[key];
        return { code: 0, stderr: '', stdout: key === 'user' ? `{"login":"lee","id":${account}}` : JSON.stringify(data) };
    };
    return { calls, read: (q = {}, signal = new AbortController().signal) => readGitea({ ...target, ...q }, signal, run) };
}

describe('Gitea code via a pinned, read-only CLI', () => {
    it.each(['success', 'failure', 'pending', 'none'])('attributes %s to the exact PR commit', async ci => {
        const r = reader(key => key === `/commits/${head}/status` ? { state: ci === 'none' ? 'pending' : ci, total_count: ci === 'none' ? 0 : 1, sha: head } : undefined);
        expect(await r.read()).toMatchObject({ ci, head, account });
    });
    it('discards the diff when the PR advances while gt is reading', async () => {
        const r = reader((key, index) => key === '/pulls/4.diff' ? 'diff --git a/a b/a' :
            key === '/pulls/4' && index ? { ...pr, head: { sha: base } } : undefined);
        expect(await r.read({ kind: 'diff', head, base })).toEqual({ error: 'changed' });
    });
    it('never shows a green status from another commit', async () => {
        const r = reader(k => k.endsWith('/status') ? { sha: base, state: 'success', total_count: 1 } : undefined);
        expect(await r.read()).toEqual({ error: 'changed' });
    });
    it('rejects a renamed repository, a different subpath and a switched login', async () => {
        for (const [key, response, error] of [['', { ...metadata, id: 3 }, 'repository'], ['active', [{ ...active[0], host: 'https://code.test' }], 'login'], ['active', [{ ...active[0], user: 'kim' }], 'account']] as const) {
            const r = reader(k => k === key ? response : undefined);
            expect(await r.read()).toEqual({ error });
            expect(r.calls).not.toContain('/pulls/4');
        }
        const r = reader((k, i) => k === 'active' && i ? [{ ...active[0], user: 'kim' }] : k.endsWith('/status') ? { sha: head, state: 'success', total_count: 1 } : undefined);
        expect(await r.read()).toEqual({ error: 'account' });
    });
    it('rejects arbitrary proxy paths and command arguments before starting gt', async () => {
        const r = reader(() => undefined);
        for (const q of [{ host: 'https://code.test/../team' }, { repo: 'one/..' }, { kind: 'push' }, { number: '1/comments' }, { ref: '--help' }, { path: '/user' }]) expect(await r.read(q)).toEqual({ error: 'invalid' });
        expect(r.calls).toEqual([]);
    });
    it('does not return private data on cancellation', async () => {
        const c = new AbortController();
        const r = reader(k => { if (k === '/pulls/4') c.abort(); });
        expect(await r.read({}, c.signal)).toEqual({ error: 'cancelled' });
        expect(r.calls.at(-1)).toBe('/pulls/4');
    });
    it.each([[429, 'limit'], [403, 'denied'], [404, 'denied'], [401, 'login'], [500, 'offline']])('classifies HTTP %s without copying stderr', async (status, error) => {
        expect(await readGitea(target, new AbortController().signal, async () => ({ code: 1, stderr: `HTTP ${status} private`, stdout: 'private' }))).toEqual({ error });
    });
    it('does not request reviews or disclose draft reviews without a public repository', async () => {
        const denied = reader(k => k === '' ? { ...metadata, private: true } : undefined);
        expect(await denied.read({ kind: 'reviews', publicOnly: true, head, base })).toEqual({ error: 'denied' });
        expect(denied.calls).not.toContain('/pulls/4');
        const r = reader(k => k === '' ? { ...metadata, private: false } :
            k.startsWith('/pulls/4/reviews?') ? [
                { user: { login: 'reviewer' }, state: 'PENDING', body: 'draft', commit_id: head, stale: false },
                { user: { login: 'reviewer' }, state: 'COMMENT', body: 'published', commit_id: head, stale: false },
            ] : undefined);
        expect(await r.read({ kind: 'reviews', publicOnly: true, head, base }))
            .toMatchObject({ rows: [{ note: `${head}\npublished` }] });
    });
    it('resolves an exact tree entry after the first page without using a forge path from the query', async () => {
        const endpoint = `/git/trees/${head}`;
        const first = Array.from({ length: 50 }, (_, i) => ({ path: `file-${i}`, type: 'blob', mode: '100644', sha: base }));
        const r = reader(k => k === `${endpoint}?per_page=50&page=1` ? { sha: head, total_count: 51, truncated: true, tree: first } :
            k === `${endpoint}?per_page=50&page=2` ? { sha: head, total_count: 51, tree: [{ path: 'wanted', type: 'blob', mode: '100644', sha: base }] } :
                undefined);
        expect(await r.read({ kind: 'center_tree', ref: head, entry: 'wanted' }))
            .toMatchObject({ rows: [{ label: 'wanted', ref: base, kind: 'center_blob' }] });
        expect(r.calls).toContain(`${endpoint}?per_page=50&page=2`);
    });
});

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { CliRunner } from './board/issues';
import { readCollabGitHub } from './collab-github-reader';
import { readGitea } from './gitea-reader';

const host = 'https://github.test', repo = 'team/demo', account = '9007199254740993';
const target = { host, repo, repository: '8', user: 'dev', account, kind: 'pull', number: '4' };
const head = 'a'.repeat(40), base = 'b'.repeat(40);
const metadata = { id: 8, full_name: repo, html_url: `${host}/${repo}` };
const pr = { number: 4, title: 'GitHub only', state: 'open', html_url: `${metadata.html_url}/pull/4`, head: { sha: head }, base: { sha: base, repo: metadata } };
const status = { sha: head, total_count: 1, statuses: [{ context: 'build', state: 'success' }] };
const run = { name: 'verify', head_sha: head, status: 'completed', conclusion: 'success' };
const checks = { total_count: 1, check_runs: [run] };
const who = { login: 'dev', html_url: `${host}/dev`, id: account };
function fixture(override?: (key: string, n: number) => unknown) {
    const calls: string[] = [];
    const cli: CliRunner = async (cmd, args, opts) => {
        expect(cmd).toBe('gh');
        expect(opts.storedLogin).toBe(true);
        expect(args.slice(0, 6)).toEqual(['api', '--hostname', 'github.test', '-X', 'GET', '-H']);
        const key = args.at(-1)!.split('?')[0].replace('repos/team/demo', '');
        const index = calls.filter(k => k === key).length;
        calls.push(key);
        const data = override?.(key, index) ?? ({ user: who, '': metadata, '/pulls': [pr], '/pulls/4': pr,
            [`/commits/${head}/status`]: status, [`/commits/${head}/check-runs`]: checks } as Record<string, unknown>)[key];
        if (typeof data === 'number') return { code: 1, stdout: 'private data', stderr: `HTTP ${data}` };
        return { code: 0, stderr: '', stdout: args[6].endsWith('.diff') ? 'diff --git a/file b/file\n+private' : JSON.stringify(data).replace(`"${account}"`, account) };
    };
    return { calls, read: (extra = {}, signal = new AbortController().signal) => readCollabGitHub({ ...target, ...extra }, signal, cli) };
}

describe('manual GitHub PR reads', () => {
    beforeEach(() => { vi.stubEnv('ALMA_COLLAB_GITHUB_HOSTS', 'github.test'); });
    afterEach(() => { vi.unstubAllEnvs(); });
    it('does not send a repository to GitHub before account confirmation; pins repository on first list', async () => {
        const f = fixture();
        expect(await f.read({ kind: 'identity', user: undefined, account: undefined, repository: '', number: undefined })).toMatchObject({ user: 'dev', account });
        expect(f.calls).toEqual(['user']);
        expect(await f.read({ kind: 'pulls', repository: '', number: undefined })).toMatchObject({ provider: 'github', host, repo, repository: '8', rows: [{ number: '4' }] });
    });
    it('separates same-number Gitea and GitHub pulls and never reuses an authorized page after denial', async () => {
        const gt = await readGitea({ ...target, host: 'https://git.test' }, new AbortController().signal, async (cmd, args) => {
            expect(cmd).toBe('gt');
            const key = args.at(-1)!;
            const data = args[0] === 'auth' ? [{ host: 'https://git.test', user: 'dev', credential_available: true }] : key === 'user' ? who :
                key.endsWith('/status') ? { ...status, state: 'failure' } : key.endsWith('/pulls/4') ? { ...pr, title: 'Gitea only', html_url: 'https://git.test/team/demo/pulls/4' } :
                    { ...metadata, html_url: 'https://git.test/team/demo', empty: false };
            return { code: 0, stdout: JSON.stringify(data), stderr: '' };
        });
        expect(gt).toMatchObject({ ci: 'failure', text: expect.stringContaining('Gitea only') });
        let denied = false;
        const f = fixture(k => k === '' && denied ? 404 : undefined);
        expect(await f.read()).toMatchObject({ ci: 'success', text: expect.stringContaining('GitHub only') });
        denied = true;
        expect(await f.read()).toEqual({ error: 'denied' });
        denied = false;
        expect(await f.read()).toMatchObject({ ci: 'success', head });
    });
    it.each([[403, 'denied'], [{ ...checks, total_count: 30 }, 'partial'], [{ ...checks, check_runs: [{ ...run, conclusion: 'failure' }] }, 'failure'],
        [{ ...checks, check_runs: [{ ...run, status: 'queued', conclusion: null }] }, 'pending']] as const)('never reports false success for %j', async (data, ci) => {
        expect(await fixture(k => k.endsWith('check-runs') ? data : undefined).read({ kind: 'checks', head, base })).toMatchObject({ ci });
    });
    it('discards wrong-SHA checks, changed diffs and switched identities or repositories', async () => {
        expect(await fixture(k => k.endsWith('check-runs') ? { ...checks, check_runs: [{ ...run, head_sha: base }] } : undefined).read()).toEqual({ error: 'changed' });
        for (const [key, value, error] of [['/pulls/4', { ...pr, head: { sha: base } }, 'changed'], ['', { ...metadata, id: 9 }, 'repository'], ['user', { ...who, id: 5 }, 'account']] as const) {
            expect(await fixture((k, n) => k === key && n > 0 ? value : undefined).read({ kind: 'diff', head, base })).toEqual({ error });
        }
    });
    it('rejects unapproved hosts, paths, writes and disabled reads before invoking any CLI', async () => {
        const f = fixture();
        for (const extra of [{ host: 'https://github.test.evil' }, { host: 'https://github.test/team' }, { host: 'https://github.test:8443' }, { repo: 'team/..' }, { number: '4/comments' }, { kind: 'push' }, { path: 'anything' }, { account: undefined }]) {
            expect(await f.read(extra)).toHaveProperty('error');
        }
        vi.stubEnv('ALMA_COLLAB_GITHUB_HOSTS', '');
        expect(await f.read()).toEqual({ error: 'disabled' });
        expect(f.calls).toEqual([]);
    });
    it('cancels a pending read without returning its body', async () => {
        const c = new AbortController();
        const f = fixture(k => { if (k === '/pulls/4') c.abort(); });
        expect(await f.read({}, c.signal)).toEqual({ error: 'cancelled' });
    });
    it('never returns repository content when public verification is absent or changes', async () => {
        for (const visibility of ['private', 'internal', undefined]) {
            const f = fixture(k => k === '' ? { ...metadata, private: visibility === 'private', visibility } : undefined);
            expect(await f.read({ publicOnly: true })).toEqual({ error: 'denied' });
            expect(f.calls).not.toContain('/pulls/4');
        }
        const f = fixture((k, n) => k === '' ? { ...metadata, private: n > 0, visibility: n > 0 ? 'private' : 'public' } : undefined);
        expect(await f.read({ publicOnly: true, kind: 'diff', head, base })).toEqual({ error: 'denied' });
        expect(f.calls).toContain('/pulls/4');
    });
    it('pins an actual repository tree and excludes symlinks and submodule entries', async () => {
        const tree = 'c'.repeat(40), blob = 'd'.repeat(40);
        const objects: Record<string, unknown> = {
            '': { ...metadata, default_branch: 'main', private: false, visibility: 'public' },
            '/commits': [{ sha: head, commit: { message: 'commit body', tree: { sha: tree } } }],
            [`/git/trees/${tree}`]: { sha: tree, tree: [
                { path: 'readme', sha: blob, mode: '100644', type: 'blob' },
                { path: 'alias', sha: base, mode: '120000', type: 'blob' },
                { path: 'submodule', sha: base, mode: '160000', type: 'commit' },
            ] },
            [`/git/blobs/${blob}`]: { sha: blob, size: 3, content: 'YWJj', encoding: 'base64' },
        };
        const f = fixture(k => objects[k]);
        expect(await f.read({ publicOnly: true, kind: 'center_revision', number: undefined }))
            .toMatchObject({ ref: head, rows: [{ ref: tree }] });
        expect(await f.read({ publicOnly: true, kind: 'center_tree', number: undefined, ref: tree }))
            .toMatchObject({ rows: [{ label: 'readme', kind: 'center_blob', ref: blob }] });
        expect(await f.read({ publicOnly: true, kind: 'center_blob', number: undefined, ref: blob }))
            .toMatchObject({ text: 'abc', ref: blob });
    });
});

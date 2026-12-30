import { afterEach, describe, expect, it } from 'vitest';
import type { CliRunner } from './board/issues';
import { inspectGitea, mutateGitea } from './gitea-review';

const scope = {
    host: 'https://git.internal.test',
    repo: 'team/demo',
    repository: '42',
    user: 'reviewer',
    account: '9',
};
const headSha = 'a'.repeat(40);
const baseSha = 'b'.repeat(40);

function makeRunner(opts: {
    user?: string;
    account?: string;
    prAuthor?: string;
    head?: string;
    base?: string;
    mergeable?: boolean;
    admin?: boolean;
    private?: boolean;
    source?: { id: number; private?: boolean; archived?: boolean };
    changePrivacy?: boolean;
    wikiSha?: string;
    jobRunId?: string;
    jobAttempt?: number;
    logText?: string;
}): { run: CliRunner; calls: { args: string[]; stdin?: string }[] } {
    const user = opts.user ?? 'reviewer';
    const account = opts.account ?? '9';
    const prAuthor = opts.prAuthor ?? 'author';
    const head = opts.head ?? headSha;
    const base = opts.base ?? baseSha;
    const calls: { args: string[]; stdin?: string }[] = [];
    const ok = (stdout: unknown) => ({ code: 0, stdout: typeof stdout === 'string' ? stdout : JSON.stringify(stdout), stderr: '' });
    const run: CliRunner = async (_cmd, args, runOpts) => {
        calls.push({ args, stdin: runOpts.stdin });
        if (args[0] === 'auth') return ok([{ host: scope.host, user, credential_available: true }]);
        const methodIdx = args.indexOf('-X');
        const method = args[methodIdx + 1];
        const endpoint = args[methodIdx + 2];
        if (endpoint === 'user') return ok({ id: Number(account), login: user });
        if (endpoint === `repos/${scope.repo}` && method === 'GET') {
            return ok({
                id: 42,
                full_name: scope.repo,
                private: opts.changePrivacy && calls.filter(c => c.args.includes(endpoint)).length > 1 ? true : opts.private,
                html_url: `${scope.host}/${scope.repo}`,
                permissions: { admin: Boolean(opts.admin), push: true, pull: true },
            });
        }
        if (endpoint === `repos/${scope.repo}/pulls/7` && method === 'GET') {
            return ok({
                number: 7,
                title: 'Fix race',
                body: 'details',
                state: 'open',
                html_url: `${scope.host}/${scope.repo}/pulls/7`,
                user: { login: prAuthor },
                head: { sha: head, ref: 'feat/fix', repo: opts.source },
                base: { sha: base, ref: 'main' },
                mergeable: opts.mergeable ?? true,
                conflicted_files: opts.mergeable === false ? ['clash.txt'] : [],
            });
        }
        if (method === 'GET' && endpoint === `repos/${scope.repo}/commits/${head}/status`) return ok({ sha: head, state: 'success', total_count: 1 });
        if (method === 'GET' && endpoint === `repos/${scope.repo}/pulls/7.diff`) return ok('diff --git a/code b/code');
        if (method === 'GET' && /^repos\/team\/demo\/pulls\/7\/(files|reviews)\?/.test(endpoint)) return ok([]);
        if (endpoint === `repos/${scope.repo}/pulls/7/reviews` && method === 'POST') {
            return ok({ id: 501, user: { login: user }, state: 'PENDING' });
        }
        if (endpoint === `repos/${scope.repo}/pulls/7/merge` && method === 'POST') {
            return ok('');
        }
        if (endpoint === `repos/${scope.repo}/actions/jobs/88` && method === 'GET') {
            return ok({ id: 88, run_id: Number(opts.jobRunId ?? '12'), run_attempt: opts.jobAttempt ?? 2, name: 'test' });
        }
        if (endpoint === `repos/${scope.repo}/actions/jobs/88/logs` && method === 'GET') {
            return ok(opts.logText ?? '中文日志line1\nline2');
        }
        if (endpoint === `repos/${scope.repo}/wiki/page/Home` && method === 'GET') {
            return ok({
                title: 'Home',
                sub_url: 'Home',
                content_base64: Buffer.from('# Hello', 'utf8').toString('base64'),
                last_commit: { sha: opts.wikiSha ?? 'c'.repeat(40) },
                commit_count: 1,
            });
        }
        return { code: 1, stdout: '', stderr: `404 not found: ${method} ${endpoint}` };
    };
    return { run, calls };
}

afterEach(() => {
    delete process.env.ALMA_DISABLE_GITEA_REVIEW;
    delete process.env.ALMA_DISABLE_GITEA_ACTIONS;
});

describe('gitea-review sidecar', () => {
    it('distinguishes public, private and unknown PR sources without admin access', async () => {
        const inspect = (opts: Parameters<typeof makeRunner>[0]) =>
            inspectGitea({ ...scope, op: 'pr_bundle', number: '7' }, new AbortController().signal, makeRunner(opts).run);
        expect(await inspect({ private: false, source: { id: 42 } })).toMatchObject({ repositoryPrivate: false });
        expect(await inspect({ private: false, source: { id: 43, private: true } })).toMatchObject({ repositoryPrivate: true });
        expect(await inspect({ private: true, source: { id: 43, private: false } })).toMatchObject({ repositoryPrivate: true });
        for (const result of [
            await inspect({ private: false }),
            await inspect({ source: { id: 42 } }),
            await inspect({ private: false, source: { id: 43, private: false, archived: true } }),
        ]) {
            expect(result.pullBundle?.pr.head).toBe(headSha);
            expect(result.repositoryPrivate).toBeUndefined();
        }
        expect(await inspect({ private: false, source: { id: 42 }, changePrivacy: true })).toEqual({ error: 'changed' });
    });

    it('blocks self-approval and stale head writes', async () => {
        const self = makeRunner({ user: 'author', account: '5', prAuthor: 'author' });
        const selfRes = await mutateGitea(
            { ...scope, user: 'author', account: '5', op: 'review_create', number: '7', expectedHead: headSha, expectedBase: baseSha, event: 'APPROVED' },
            new AbortController().signal,
            self.run,
        );
        expect(selfRes.error).toBe('self_review');

        const stale = makeRunner({ head: 'd'.repeat(40) });
        const staleRes = await mutateGitea(
            { ...scope, op: 'review_create', number: '7', expectedHead: headSha, expectedBase: baseSha, event: 'APPROVED' },
            new AbortController().signal,
            stale.run,
        );
        expect(staleRes.error).toBe('changed');
    });

    it('passes review JSON via stdin, enforces kill switches, and blocks non-admin settings', async () => {
        const { run, calls } = makeRunner({ admin: false });
        const created = await mutateGitea(
            {
                ...scope,
                op: 'review_create',
                number: '7',
                expectedHead: headSha,
                expectedBase: baseSha,
                event: 'PENDING',
                body: 'draft body',
                comments: [{ path: 'a.go', body: 'nit', newLine: 12 }],
            },
            new AbortController().signal,
            run,
        );
        expect(created.ok).toBe(true);
        expect(created.reviewId).toBe('501');
        const post = calls.find(c => c.args.includes('--input'));
        expect(post?.stdin).toContain('"event":"PENDING"');

        const denied = await inspectGitea({ ...scope, op: 'repo_settings' }, new AbortController().signal, run);
        expect(denied.error).toBe('denied');

        process.env.ALMA_DISABLE_GITEA_REVIEW = '1';
        const disabled = await mutateGitea(
            { ...scope, op: 'pull_merge', number: '7', expectedHead: headSha, expectedBase: baseSha, mergeStyle: 'squash' },
            new AbortController().signal,
            run,
        );
        expect(disabled.error).toBe('disabled');
        expect(disabled.featureDisabled).toBe(true);
    });

    it('slices Actions job logs on UTF-8 boundaries and verifies run_id/run_attempt', async () => {
        const { run } = makeRunner({ jobRunId: '12', jobAttempt: 2, logText: '中文日志line1\nline2' });
        const mismatch = await inspectGitea(
            { ...scope, op: 'actions_job_log', runId: '12', runAttempt: 1, jobId: '88', offset: 0, chunkBytes: 1024 },
            new AbortController().signal,
            run,
        );
        expect(mismatch.error).toBe('changed');

        const chunk1 = await inspectGitea(
            { ...scope, op: 'actions_job_log', runId: '12', runAttempt: 2, jobId: '88', offset: 0, chunkBytes: 1024 },
            new AbortController().signal,
            run,
        );
        expect(chunk1.jobLog?.text).toBe('中文日志line1\nline2');
        expect(chunk1.jobLog?.eof).toBe(true);

        process.env.ALMA_DISABLE_GITEA_ACTIONS = '1';
        const disabled = await inspectGitea({ ...scope, op: 'actions_overview' }, new AbortController().signal, run);
        expect(disabled.error).toBe('disabled');
    });

    it('detects wiki edit conflicts when last commit SHA changed', async () => {
        const { run } = makeRunner({ wikiSha: 'e'.repeat(40) });
        const conflict = await mutateGitea(
            {
                ...scope,
                op: 'wiki_save',
                wikiName: 'Home',
                wikiTitle: 'Home',
                wikiContent: '# Updated',
                expectedLastCommitSha: 'f'.repeat(40),
            },
            new AbortController().signal,
            run,
        );
        expect(conflict.error).toBe('conflict');
    });
});

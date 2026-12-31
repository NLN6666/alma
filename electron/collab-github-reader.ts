import { z } from 'zod';
import { runCli, type CliRunner } from './board/issues';
import { parse, readerCli, ReadError } from './collab-code-cli';
import { readCenterRepo } from './collab-center-repo';

import {
    codeGitHubShaSchema as sha,
    codeGitHubUserSchema as login,
    codeNumericIdSchema as id,
    githubCodeQuerySchema as query,
    type GitHubCodeQuery as Query,
} from '../shared/lib/collabCodeContract';
const count = z.string().regex(/^\d+$/);
const repo = z.object({
    id, full_name: z.string(), html_url: z.string(), default_branch: z.string().optional(),
    private: z.boolean().optional(), visibility: z.string().optional(),
});
const user = z.object({ id, login, html_url: z.string() });
const ticket = z.object({ number: id, title: z.string(), state: z.string(), html_url: z.string() });
const issue = ticket.extend({ body: z.string().nullish(), pull_request: z.unknown().optional() });
const reviews = z.object({
    user: z.object({ login: z.string() }).nullable(), state: z.string(), body: z.string().nullish(), commit_id: z.string().nullable(),
}).array();
const pull = ticket.extend({ body: z.string().nullish(), head: z.object({ sha }), base: z.object({ sha, repo }) });
const files = z.object({ filename: z.string(), status: z.string(), additions: count, deletions: count }).array();
const statuses = z.object({ sha, total_count: count, statuses: z.object({ context: z.string(), state: z.string() }).array() });
const checks = z.object({ total_count: count, check_runs: z.object({ name: z.string(), head_sha: sha, status: z.string(), conclusion: z.string().nullable() }).array() });
type Get = (path: string) => Promise<unknown>;
const pageSize = 20;

// Both APIs contribute to CI. Never infer a pass from a partial page or from
// one permitted API when access to the other was denied.
async function readChecks(get: Get, head: string, page: number) {
    const rows: { label: string; note: string }[] = [];
    let more = false, denied = false;
    const prefix = `/commits/${head}/`;
    const paging = `per_page=${pageSize}&page=${page}`;
    try {
        const data = statuses.parse(await get(`${prefix}status?${paging}`));
        if (data.sha !== head) throw new ReadError('changed');
        more = Number(data.total_count) > page * pageSize;
        for (const row of data.statuses) rows.push({ label: `Status · ${row.context}`, note: row.state });
    } catch (e) {
        if (!(e instanceof ReadError) || e.message !== 'denied') throw e;
        denied = true;
    }
    try {
        const data = checks.parse(await get(`${prefix}check-runs?filter=latest&${paging}`));
        more ||= Number(data.total_count) > page * pageSize;
        for (const row of data.check_runs) {
            if (row.head_sha !== head) throw new ReadError('changed');
            rows.push({ label: `Check · ${row.name}`, note: row.status === 'completed' ? row.conclusion ?? 'unknown' : row.status });
        }
    } catch (e) {
        if (!(e instanceof ReadError) || e.message !== 'denied') throw e;
        denied = true;
    }
    const states = rows.map(r => r.note);
    const ci = denied ? 'denied' : more || page > 1 ? 'partial' : !states.length ? 'none'
        : states.some(s => ['failure', 'error', 'timed_out', 'cancelled', 'action_required', 'startup_failure', 'stale'].includes(s)) ? 'failure'
        : states.every(s => s === 'success') ? 'success'
        : states.some(s => ['pending', 'in_progress', 'queued', 'requested', 'waiting'].includes(s)) ? 'pending' : 'warning';
    return { rows, more, ci };
}

async function readPage(q: Query, repository: string, get: Get, diff: (path: string) => Promise<string>, defaultBranch?: string) {
    const web = `${q.host}/${q.repo}/pull/`;
    const paging = `per_page=${pageSize}&page=${q.page}`;
    if (q.kind === 'pulls') {
        const list = ticket.array().parse(await get(`/pulls?state=all&${paging}`));
        const rows = list.map(p => {
            if (p.html_url !== web + p.number) throw new ReadError('repository');
            return { kind: 'pull', number: p.number, label: `#${p.number} ${p.title}`, note: p.state };
        });
        return { rows, more: rows.length === pageSize };
    }
    if (q.kind === 'issues' || q.kind === 'issue') {
        const web = `${q.host}/${q.repo}/issues/`;
        if (q.kind === 'issues') {
            const list = issue.array().parse(await get(`/issues?state=all&${paging}`));
            return {
                rows: list.filter(i => !i.pull_request && i.html_url === web + i.number)
                    .map(i => ({ kind: 'issue', number: i.number, label: `#${i.number} ${i.title}`, note: i.state })),
                more: list.length === pageSize,
            };
        }
        const i = issue.parse(await get(`/issues/${q.number}`));
        if (i.pull_request || i.number !== q.number || i.html_url !== web + q.number) throw new ReadError('changed');
        return { text: `#${i.number} ${i.title} · ${i.state}\n${i.body ?? ''}` };
    }
    if (q.kind.startsWith('center_') || q.kind === 'commits' || q.kind === 'commit') {
        return readCenterRepo('github', q, defaultBranch, get);
    }
    const path = `/pulls/${q.number}`;
    const detail = async () => {
        const p = pull.parse(await get(path));
        if (p.number !== q.number || p.html_url !== web + q.number || p.base.repo.id !== repository ||
            p.base.repo.full_name !== q.repo || p.base.repo.html_url !== `${q.host}/${q.repo}`) throw new ReadError('repository');
        return p;
    };
    const p = await detail();
    const head = p.head.sha, base = p.base.sha;
    if (q.kind !== 'pull' && (q.head !== head || q.base !== base)) throw new ReadError('changed');
    const content = async () => {
        if (q.kind === 'diff') {
            const text = await diff(path);
            if (text.length > 512 * 1024) throw new ReadError('large');
            if (text && !text.startsWith('diff --git ')) throw new ReadError('invalid');
            return { text };
        }
        if (q.kind === 'files') {
            const list = files.parse(await get(`${path}/files?${paging}`));
            return { rows: list.map(f => ({ label: f.filename, note: `${f.status} +${f.additions} −${f.deletions}` })), more: list.length === pageSize };
        }
        if (q.kind === 'reviews') {
            const list = reviews.parse(await get(`${path}/reviews?${paging}`));
            return {
                rows: list.filter(r => r.state !== 'PENDING')
                    .map(r => ({ label: `${r.user?.login ?? ''} · ${r.state}`, note: `${r.commit_id ?? ''}\n${r.body ?? ''}` })),
                more: list.length === pageSize,
            };
        }
        const results = await readChecks(get, head, q.page);
        if (q.kind === 'checks') return results;
        return { text: `#${p.number} ${p.title} · ${p.state}\n${p.body ?? ''}`, ci: results.ci };
    };
    const data = await content();
    const after = await detail();
    if (after.head.sha !== head || after.base.sha !== base) throw new ReadError('changed');
    return { ...data, head, base };
}

export async function readCollabGitHub(input: unknown, signal: AbortSignal, run: CliRunner = runCli) {
    try {
        const q = query.parse(input);
        const host = new URL(q.host).host;
        if (`https://${host}` !== q.host || host.includes('..')) throw new ReadError('invalid');
        if (!process.env.ALMA_COLLAB_GITHUB_HOSTS?.split(',').some(h => h.trim() === host)) throw new ReadError('disabled');
        if (q.kind !== 'identity' && (!q.user || !q.account)) throw new ReadError('account');
        if (q.kind !== 'identity' && (q.kind !== 'pulls' || q.page > 1) && !q.repository) throw new ReadError('repository');
        if (['pull', 'files', 'diff', 'reviews', 'checks', 'issue'].includes(q.kind) && !q.number) throw new ReadError('invalid');
        const invoke = readerCli('gh', signal, run);
        const api = (path: string, accept = 'application/vnd.github+json') => invoke(['api', '--hostname', host, '-X', 'GET', '-H', `Accept: ${accept}`, path]);
        const who = async () => {
            const me = user.parse(parse(await api('user')));
            if (me.html_url !== `${q.host}/${me.login}` || (q.account && q.account !== me.id) || (q.user && q.user !== me.login)) throw new ReadError('account');
            return { account: me.id, user: me.login, provider: 'github', host: q.host, repo: q.repo };
        };
        const identity = await who();
        if (q.kind === 'identity') return identity;
        const root = `repos/${q.repo}`;
        const get = async (path: string) => parse(await api(root + path));
        const verify = async (expected: string) => {
            const r = repo.parse(await get(''));
            if ((expected && r.id !== expected) || r.full_name !== q.repo || r.html_url !== `${q.host}/${q.repo}`) throw new ReadError('repository');
            if (q.publicOnly && (r.private !== false || r.visibility !== 'public')) throw new ReadError('denied');
            return r;
        };
        const r = await verify(q.repository);
        const repository = r.id;
        const page = await readPage(q, repository, get, path => api(root + path, 'application/vnd.github.diff'), r.default_branch);
        await verify(repository);
        await who();
        return { ...identity, ...page, repository, at: new Date().toISOString() };
    } catch (e) {
        if (signal.aborted) return { error: 'cancelled' };
        if (e instanceof ReadError) return { error: e.message };
        if (e instanceof z.ZodError || e instanceof SyntaxError || e instanceof TypeError) return { error: 'invalid' };
        throw e;
    }
}

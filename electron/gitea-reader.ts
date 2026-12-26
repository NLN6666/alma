import { z } from 'zod';
import { CLI_OUTPUT_MAX, runCli, type CliRunner } from './board/issues';

const id = z.string().regex(/^[1-9][0-9]{0,18}$/);
const sha = z.string().regex(/^(?:[0-9a-f]{40}|[0-9a-f]{64})$/);
const name = z.string().regex(/^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$/);
const query = z.strictObject({
    host: z.string().max(512).regex(/^https:\/\/[a-z0-9.-]+(?::\d+)?(?:\/[\w.-]+)*$/),
    repo: z.string().regex(/^[\w][\w.-]{0,99}\/[\w][\w.-]{0,99}$/), repository: id,
    user: name.optional(), account: id.optional(), page: z.number().int().min(1).max(10000).default(1),
    kind: z.enum(['identity', 'branches', 'tree', 'blob', 'commits', 'commit', 'issues', 'issue', 'pulls', 'pull', 'files', 'reviews', 'diff']),
    number: id.optional(), ref: sha.optional(), head: sha.optional(), base: sha.optional(),
});
const pageSize = 20;
const commit = z.object({ sha, commit: z.object({ message: z.string(), tree: z.object({ sha }) }) });
const ticket = z.object({ number: id, title: z.string(), state: z.string(), body: z.string().nullish(), html_url: z.string() });
const pull = ticket.extend({ head: z.object({ sha }), base: z.object({ sha }) });
const login = z.object({ host: z.string(), user: name, credential_available: z.boolean() });
type Query = z.infer<typeof query>;
type Row = { label: string; kind?: Query['kind']; number?: string; ref?: string; note?: string };
type Page = { rows?: Row[]; more?: boolean; text?: string; head?: string; base?: string; ci?: string; empty?: boolean };
class ReadError extends Error {}
function requireValue<T>(value: T | undefined): T {
    if (value === undefined) throw new ReadError('invalid');
    return value;
}

// Node 24 supplies the original numeric lexeme. IDs must never pass through a rounded JS number.
function parse(text: string): unknown {
    return JSON.parse(text, (_key, value, context?: { source: string }) => {
        if (typeof value !== 'number') return value;
        if (!context && !Number.isSafeInteger(value)) throw new ReadError('invalid');
        return context?.source ?? String(value);
    });
}

export async function readGitea(input: unknown, signal: AbortSignal, run: CliRunner = runCli) {
    try {
        const q = query.parse(input);
        if (new URL(q.host).href.replace(/\/$/, '') !== q.host) throw new ReadError('invalid');
        const invoke = async (args: string[]) => {
            signal.throwIfAborted();
            const result = await run('gt', args, { signal, storedLogin: true });
            signal.throwIfAborted();
            if (result.missing) throw new ReadError('missing');
            if (result.code !== 0) {
                const msg = result.stderr;
                if (/\b429\b|rate limit/i.test(msg)) throw new ReadError('limit');
                if (/\b401\b|not logged in/i.test(msg) || result.code === 4) throw new ReadError('login');
                if (/\b40[34]\b|not found|forbidden/i.test(msg)) throw new ReadError('denied');
                if (/unknown (flag|command|JSON field)/i.test(msg)) throw new ReadError('unsupported');
                throw new ReadError('offline');
            }
            if (result.stdout.length >= CLI_OUTPUT_MAX) throw new ReadError('large');
            return result.stdout;
        };
        const active = async () => {
            const list = login.array().parse(parse(await invoke(['auth', 'status', '--active', '--host', q.host, '--no-input', '--json', 'host,user,credential_available'])));
            if (list.length !== 1 || list[0].host !== q.host || !list[0].credential_available) throw new ReadError('login');
            return list[0].user;
        };
        if (q.kind === 'identity' && !/gitea\.com\/gitea\/cli/i.test(await invoke(['--version']))) throw new ReadError('unsupported');
        const user = await active();
        if (q.user && user !== q.user) throw new ReadError('account');
        const get = (endpoint: string) => invoke(['api', '--host', q.host, '--user', user, '--no-input', '-X', 'GET', endpoint]);
        const who = async () => {
            const me = z.object({ id, login: name }).parse(parse(await get('user')));
            if (me.login !== user || (q.account && me.id !== q.account)) throw new ReadError('account');
            return me.id;
        };
        const account = await who();
        if (q.kind === 'identity') return { account, user };
        if (!q.account || !q.user) throw new ReadError('account');
        const root = `repos/${q.repo}`;
        const verify = async () => {
            const repo = z.object({ id, full_name: z.string(), html_url: z.string(), empty: z.boolean() }).parse(parse(await get(root)));
            if (repo.id !== q.repository || repo.full_name !== q.repo || repo.html_url !== `${q.host}/${q.repo}`) throw new ReadError('repository');
            return repo;
        };
        const repo = await verify();
        const page = repo.empty && !['issues', 'issue'].includes(q.kind) ? { empty: true } : await readPage(q, path => get(root + path));
        await verify();
        if (await active() !== user || await who() !== account) throw new ReadError('account');
        return { ...page, account, user, at: new Date().toISOString() };
    } catch (err) {
        if (signal.aborted) return { error: 'cancelled' };
        if (err instanceof ReadError) return { error: err.message };
        if (err instanceof z.ZodError || err instanceof SyntaxError || err instanceof TypeError) return { error: 'invalid' };
        throw err;
    }
}

async function readPage(q: Query, get: (path: string) => Promise<string>): Promise<Page> {
    const json = async (path: string) => parse(await get(path));
    const paging = `limit=${pageSize}&page=${q.page}`;
    const list = (rows: Row[]) => ({ rows, more: rows.length === pageSize });
    switch (q.kind) {
        case 'branches': {
            const rows = z.object({ name: z.string(), commit: z.object({ id: sha }) }).array().parse(await json(`/branches?${paging}`));
            return list(rows.map(b => ({ kind: 'tree', label: b.name, ref: b.commit.id })));
        }
        case 'tree': {
            const tree = z.object({ tree: z.object({ type: z.string(), path: z.string(), sha, size: z.string().optional() }).array(), total_count: z.string() })
                .parse(await json(`/git/trees/${requireValue(q.ref)}?per_page=${pageSize}&page=${q.page}`));
            return { more: q.page * pageSize < Number(tree.total_count), rows: tree.tree.map(t => ({ label: t.path, ref: t.sha,
                kind: t.type === 'tree' ? 'tree' : t.type === 'blob' ? 'blob' : undefined, note: t.type === 'tree' ? '/' : t.size ? `${t.size} B` : t.type })) };
        }
        case 'blob': {
            const b = z.object({ sha, content: z.string(), encoding: z.literal('base64'), size: z.string() }).parse(await json(`/git/blobs/${requireValue(q.ref)}`));
            if (b.sha !== q.ref) throw new ReadError('changed');
            if (Number(b.size) > 256 * 1024) throw new ReadError('large');
            const bytes = Buffer.from(b.content, 'base64');
            if (bytes.length !== Number(b.size)) throw new ReadError('invalid');
            if (bytes.includes(0)) throw new ReadError('binary');
            try { return { text: new TextDecoder('utf-8', { fatal: true }).decode(bytes) }; }
            catch { throw new ReadError('binary'); }
        }
        case 'commits': {
            const rows = commit.array().parse(await json(`/commits?sha=${requireValue(q.ref)}&${paging}`));
            return list(rows.map(c => ({ label: c.commit.message.split('\n')[0], kind: 'commit', ref: c.sha })));
        }
        case 'commit': {
            const c = commit.parse(await json(`/git/commits/${requireValue(q.ref)}`));
            if (c.sha !== q.ref) throw new ReadError('changed');
            return { text: c.commit.message, rows: [{ label: '浏览此提交', kind: 'tree', ref: c.commit.tree.sha }] };
        }
        case 'issues': case 'pulls': {
            const issues = q.kind === 'issues';
            const rows = ticket.array().parse(await json(`/${q.kind}?state=all&${issues ? 'type=issues&' : ''}${paging}`));
            return list(rows.map(t => ({ label: `#${t.number} ${t.title}`, kind: issues ? 'issue' : 'pull', number: t.number, note: t.state })));
        }
        case 'issue': {
            const t = ticket.parse(await json(`/issues/${requireValue(q.number)}`));
            if (t.number !== q.number || t.html_url !== `${q.host}/${q.repo}/issues/${q.number}`) throw new ReadError('changed');
            return { text: `#${t.number} ${t.title} · ${t.state}\n${t.body ?? ''}` };
        }
        case 'identity': throw new ReadError('invalid');
        default: return readPull(q, get);
    }
}

async function readPull(q: Query, get: (path: string) => Promise<string>): Promise<Page> {
    const path = `/pulls/${requireValue(q.number)}`;
    const detail = async () => pull.parse(parse(await get(path)));
    const p = await detail();
    const head = p.head.sha, base = p.base.sha;
    if (p.number !== q.number || p.html_url !== `${q.host}/${q.repo}${path}` ||
        (q.kind !== 'pull' && (head !== q.head || base !== q.base))) throw new ReadError('changed');
    const result: Page = { head, base };
    const paging = `limit=${pageSize}&page=${q.page}`;
    if (q.kind === 'pull') {
        result.text = `#${p.number} ${p.title} · ${p.state}\n${p.body ?? ''}`;
        try {
            const status = z.object({ sha, state: z.string(), total_count: z.string() }).parse(parse(await get(`/commits/${head}/status`)));
            if (status.sha !== head) throw new ReadError('changed');
            result.ci = status.total_count === '0' ? 'none' : status.state;
        } catch (err) {
            if (!(err instanceof ReadError) || err.message !== 'denied') throw err;
            result.ci = 'denied';
        }
    } else if (q.kind === 'diff') {
        const text = await get(path + '.diff');
        if (text.length > 512 * 1024) throw new ReadError('large');
        result.text = text;
    } else if (q.kind === 'files') {
        const files = z.object({ filename: z.string(), status: z.string(), additions: z.string(), deletions: z.string() }).array().parse(parse(await get(`${path}/files?${paging}`)));
        result.rows = files.map(f => ({ label: f.filename, note: `${f.status} +${f.additions} −${f.deletions}` }));
    } else {
        const reviews = z.object({ user: z.object({ login: z.string() }), state: z.string(), body: z.string().nullish(), commit_id: z.string(), stale: z.boolean() }).array().parse(parse(await get(`${path}/reviews?${paging}`)));
        result.rows = reviews.map(r => ({ label: `${r.user.login} · ${r.state} ${r.stale ? '（已过期）' : ''}`, note: `${r.commit_id}\n${r.body ?? ''}` }));
    }
    result.more = result.rows?.length === pageSize;
    const after = await detail();
    if (after.number !== p.number || after.head.sha !== head || after.base.sha !== base) throw new ReadError('changed');
    return result;
}

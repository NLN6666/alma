import { z } from 'zod';
import { ReadError } from './collab-code-cli';
import { codeGiteaShaSchema as sha, type CollabCodePage, type CollabCodeRow } from '../shared/lib/collabCodeContract';

const pageSize = 20;
const size = z.string().regex(/^\d+$/);
const commit = z.object({ sha, commit: z.object({ message: z.string(), tree: z.object({ sha }) }) });
const tree = z.object({
    sha,
    tree: z.object({ path: z.string(), type: z.string(), mode: z.string(), sha }).array(),
    total_count: size.optional(),
    truncated: z.boolean().optional(),
});
const blob = z.object({ sha, content: z.string(), encoding: z.literal('base64'), size });
const commitRow = (item: z.infer<typeof commit>) => ({
    kind: 'commit' as const, label: item.commit.message.split('\n', 1)[0], ref: item.sha,
});

function requireRef(ref: string | undefined): string {
    if (!ref) throw new ReadError('invalid');
    return ref;
}

export async function readCenterRepo(
    provider: 'gitea' | 'github',
    query: { kind: string; ref?: string; revision?: string; entry?: string; page: number },
    defaultBranch: string | undefined,
    get: (path: string) => Promise<unknown>,
): Promise<CollabCodePage> {
    const n = query.page;
    const paging = `${provider === 'gitea' ? 'limit' : 'per_page'}=${pageSize}&page=${n}`;
    switch (query.kind) {
        case 'center_revision': {
            const revision = requireRef(query.revision || defaultBranch);
            const data = commit.array().parse(await get(`/commits?sha=${encodeURIComponent(revision)}&${paging}`));
            if (!data.length) throw new ReadError('denied');
            const head = data[0];
            if (/^(?:[a-f0-9]{40}|[a-f0-9]{64})$/.test(revision) && head.sha !== revision) throw new ReadError('changed');
            return { ref: head.sha, rows: [{ kind: 'center_tree', label: '', ref: head.commit.tree.sha }] };
        }
        case 'center_tree': {
            const ref = requireRef(query.ref);
            // Do not follow Git links or repository-controlled symlinks.
            const row = (e: z.infer<typeof tree>['tree'][number]): CollabCodeRow[] => {
                const kind = e.type === 'tree' && e.mode === '040000' ? 'center_tree'
                    : e.type === 'blob' && (e.mode === '100644' || e.mode === '100755') ? 'center_blob' : undefined;
                return kind ? [{ kind, label: e.path, ref: e.sha }] : [];
            };
            const limit = query.entry ? 50 : pageSize;
            for (let current = query.entry ? 1 : n; current <= (query.entry ? 100 : n); current++) {
                const paging = provider === 'gitea' ? `?per_page=${limit}&page=${current}` : '';
                const data = tree.parse(await get(`/git/trees/${ref}${paging}`));
                if (data.sha !== ref) throw new ReadError('changed');
                if (provider === 'github' ? data.truncated : data.total_count === undefined) throw new ReadError('large');
                if (query.entry) {
                    const found = data.tree.find(e => e.path === query.entry);
                    if (found) return { rows: row(found) };
                    if (provider === 'github' || !data.tree.length || current * data.tree.length >= Number(data.total_count)) return { rows: [] };
                    continue;
                }
                const entries = provider === 'gitea' ? data.tree : data.tree.slice((n - 1) * pageSize, n * pageSize);
                return { more: n * pageSize < Number(data.total_count ?? data.tree.length), rows: entries.flatMap(e => row(e)) };
            }
            throw new ReadError('large');
        }
        case 'center_blob': {
            const ref = requireRef(query.ref);
            const b = blob.parse(await get(`/git/blobs/${ref}`));
            if (b.sha !== ref) throw new ReadError('changed');
            if (Number(b.size) > 256 * 1024) throw new ReadError('large');
            const bytes = Buffer.from(b.content, 'base64');
            if (bytes.length !== Number(b.size)) throw new ReadError('invalid');
            if (bytes.includes(0)) throw new ReadError('binary');
            try { return { text: new TextDecoder('utf-8', { fatal: true }).decode(bytes), ref }; }
            catch { throw new ReadError('binary'); }
        }
        case 'commits': {
            const ref = requireRef(query.ref);
            const data = commit.array().parse(await get(`/commits?sha=${ref}&${paging}`));
            return { rows: data.map(commitRow), more: data.length === pageSize };
        }
        case 'commit': {
            const ref = requireRef(query.ref);
            const data = commit.parse(await get(`/commits/${ref}`));
            if (data.sha !== ref) throw new ReadError('changed');
            return { ref, text: data.commit.message, rows: [{ label: '', kind: 'tree', ref: data.commit.tree.sha }] };
        }
        default: throw new ReadError('invalid');
    }
}

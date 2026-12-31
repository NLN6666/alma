import { z } from 'zod';

/**
 * Shared typed contract for native repository, branch, file, commit, issue, PR,
 * and diff reads executed through the loopback sidecar (`electron/gitea-reader.ts`
 * and `electron/collab-github-reader.ts`).
 *
 * Every query is strictly shaped (`z.strictObject`) so arbitrary URLs, paths,
 * commands, headers, or credentials are rejected before any CLI process runs.
 */

export const collabCodeProviders = ['gitea', 'github'] as const;
export type CollabCodeProvider = (typeof collabCodeProviders)[number];

export const codeNumericIdSchema = z.string().regex(/^[1-9][0-9]{0,18}$/);
export const codeGiteaShaSchema = z.string().regex(/^(?:[0-9a-f]{40}|[0-9a-f]{64})$/);
export const codeGitHubShaSchema = z.string().regex(/^[a-f0-9]{40}$/);
export const codeGiteaUserSchema = z.string().regex(/^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$/);
export const codeGitHubUserSchema = z.string().regex(/^[\w-]{1,100}$/);
export const codeGiteaHostSchema = z
    .string()
    .max(512)
    .regex(/^https:\/\/[a-z0-9.-]+(?::\d+)?(?:\/[\w.-]+)*$/)
    .refine(v => {
        if (v.includes('..')) return false;
        try {
            return new URL(v).href.replace(/\/$/, '') === v;
        } catch {
            return false;
        }
    });
export const codeGitHubHostSchema = z
    .string()
    .max(260)
    .regex(/^https:\/\/[a-z0-9][a-z0-9.-]*[a-z0-9]$/)
    .refine(v => !v.includes('..'));
export const codeGiteaRepoSchema = z.string().regex(/^[\w][\w.-]{0,99}\/[\w][\w.-]{0,99}$/);
export const codeGitHubRepoSchema = z
    .string()
    .regex(/^[\w-]{1,100}\/[\w.-]{1,100}$/)
    .refine(v => !/^\.+$/.test(v.split('/')[1]));

const centerRevision = z.string().max(255).regex(/^[\w][\w./-]*$/)
    .refine(v => !v.includes('..') && v.split('/').every(p => p !== '' && p !== '.'));
const centerTreeEntry = z.string().min(1).max(512)
    .refine(v => !/[\\/:%]/.test(v) && !/[\x00-\x1f\x7f]/.test(v) && !['.', '..', '.git'].includes(v.toLowerCase()));
const centerKinds = ['center_revision', 'center_tree', 'center_blob'] as const;

export const giteaCodeKinds = [
    'identity',
    'branches',
    'tree',
    'blob',
    'commits',
    'commit',
    'issues',
    'issue',
    'pulls',
    'pull',
    'files',
    'reviews',
    'diff',
    ...centerKinds,
] as const;
export type GiteaCodeKind = (typeof giteaCodeKinds)[number];

export const githubCodeKinds = ['identity', 'pulls', 'pull', 'files', 'diff', 'checks', 'reviews',
    'issues', 'issue', 'commits', 'commit', ...centerKinds] as const;
export type GitHubCodeKind = (typeof githubCodeKinds)[number];

export const giteaCodeQuerySchema = z.strictObject({
    host: codeGiteaHostSchema,
    repo: codeGiteaRepoSchema,
    repository: codeNumericIdSchema,
    user: codeGiteaUserSchema.optional(),
    account: codeNumericIdSchema.optional(),
    page: z.number().int().min(1).max(10000).default(1),
    kind: z.enum(giteaCodeKinds),
    number: codeNumericIdSchema.optional(),
    ref: codeGiteaShaSchema.optional(),
    head: codeGiteaShaSchema.optional(),
    base: codeGiteaShaSchema.optional(),
    revision: centerRevision.optional(),
    entry: centerTreeEntry.optional(),
    publicOnly: z.boolean().optional(),
});
export type GiteaCodeQuery = z.infer<typeof giteaCodeQuerySchema>;

export const githubCodeQuerySchema = z.strictObject({
    host: codeGitHubHostSchema,
    repo: codeGitHubRepoSchema,
    repository: z.union([codeNumericIdSchema, z.literal('')]),
    user: codeGitHubUserSchema.optional(),
    account: codeNumericIdSchema.optional(),
    page: z.number().int().min(1).max(10000).default(1),
    kind: z.enum(githubCodeKinds),
    number: codeNumericIdSchema.optional(),
    head: codeGitHubShaSchema.optional(),
    base: codeGitHubShaSchema.optional(),
    ref: codeGitHubShaSchema.optional(),
    revision: centerRevision.optional(),
    entry: centerTreeEntry.optional(),
    publicOnly: z.boolean().optional(),
});
export type GitHubCodeQuery = z.infer<typeof githubCodeQuerySchema>;

export interface CollabCodeRow {
    label: string;
    kind?: GiteaCodeKind | GitHubCodeKind;
    number?: string;
    ref?: string;
    note?: string;
}

export interface CollabCodePage {
    provider?: CollabCodeProvider;
    host?: string;
    repo?: string;
    repository?: string;
    user?: string;
    account?: string;
    at?: string;
    error?: string;
    rows?: CollabCodeRow[];
    more?: boolean;
    empty?: boolean;
    text?: string;
    head?: string;
    base?: string;
    ci?: string;
    ref?: string;
}

export interface CollabCodeScope {
    provider: CollabCodeProvider;
    host: string;
    account: string;
    repository: string;
    kind: GiteaCodeKind | GitHubCodeKind;
    number?: string;
    ref?: string;
    head?: string;
    base?: string;
    page?: number;
}

/**
 * Canonical isolation key separating cached or displayed forge responses by
 * provider, instance, actor account ID, numeric repository ID, object locator,
 * and commit/PR SHAs.
 */
export function collabCodeScopeKey(scope: CollabCodeScope): string {
    return [
        scope.provider,
        scope.host,
        scope.account,
        scope.repository,
        scope.kind,
        scope.number ?? '',
        scope.ref ?? '',
        scope.head ?? '',
        scope.base ?? '',
        String(scope.page ?? 1),
    ].join('\u0000');
}

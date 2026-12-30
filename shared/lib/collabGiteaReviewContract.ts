import { z } from 'zod';
import {
    codeGiteaHostSchema,
    codeGiteaRepoSchema,
    codeGiteaShaSchema,
    codeGiteaUserSchema,
    codeNumericIdSchema,
} from './collabCodeContract';

/**
 * Shared typed contract for native Gitea PR deep review, formal review
 * draft/submission, merge, segmented Actions logs, and P5-02 extensions
 * (conflicts, Wiki, Releases, and advanced settings).
 *
 * All queries are `z.strictObject` so arbitrary URLs, commands, headers, or
 * credentials are rejected before the sidecar invokes `gt api`.
 */

export const giteaInspectOps = [
    'pr_bundle',
    'actions_overview',
    'actions_job_log',
    'wiki_list',
    'wiki_page',
    'releases_list',
    'repo_settings',
] as const;
export type GiteaInspectOp = (typeof giteaInspectOps)[number];

export const giteaMutateOps = [
    'review_create',
    'review_submit',
    'review_delete',
    'comment_reply',
    'comment_resolve',
    'pull_merge',
    'pull_cancel_automerge',
    'pull_update',
    'actions_run_control',
    'wiki_save',
    'wiki_delete',
    'release_save',
    'release_delete',
    'settings_repo_patch',
    'settings_collaborator',
    'settings_branch_protection',
    'settings_tag_protection',
    'settings_hook',
    'settings_deploy_key',
] as const;
export type GiteaMutateOp = (typeof giteaMutateOps)[number];

export const giteaReviewEvents = ['PENDING', 'COMMENT', 'APPROVED', 'REQUEST_CHANGES'] as const;
export type GiteaReviewEvent = (typeof giteaReviewEvents)[number];

export const giteaMergeStyles = [
    'merge',
    'rebase',
    'rebase-merge',
    'squash',
    'fast-forward-only',
    'manually-merged',
] as const;
export type GiteaMergeStyle = (typeof giteaMergeStyles)[number];

export const giteaActionsControls = ['cancel', 'rerun', 'rerun_failed', 'dispatch'] as const;
export type GiteaActionsControl = (typeof giteaActionsControls)[number];

export const giteaCollaboratorPermissions = ['read', 'write', 'admin'] as const;
export type GiteaCollaboratorPermission = (typeof giteaCollaboratorPermissions)[number];

const wikiPageNameSchema = z
    .string()
    .min(1)
    .max(200)
    .refine(v => !v.includes('..') && !v.includes('\0') && !v.startsWith('/') && !v.includes('\\'));

const repoRelativePathSchema = z
    .string()
    .min(1)
    .max(512)
    .refine(v => !v.startsWith('/') && !v.includes('..') && !v.includes('\0') && !v.includes('\\'));

const branchOrTagPatternSchema = z
    .string()
    .min(1)
    .max(255)
    .refine(v => !v.includes('\0') && !v.includes('..'));

const webhookUrlSchema = z
    .string()
    .min(8)
    .max(1024)
    .refine(v => {
        try {
            const u = new URL(v);
            return u.protocol === 'https:' || u.protocol === 'http:';
        } catch {
            return false;
        }
    });

const safeKeyTitleSchema = z.string().trim().min(1).max(200);
const safeKeyBodySchema = z.string().trim().min(16).max(8192);

const baseScope = {
    host: codeGiteaHostSchema,
    repo: codeGiteaRepoSchema,
    repository: codeNumericIdSchema,
    user: codeGiteaUserSchema,
    account: codeNumericIdSchema,
};

export const giteaInspectQuerySchema = z.strictObject({
    ...baseScope,
    op: z.enum(giteaInspectOps),
    page: z.number().int().min(1).max(10000).default(1),
    number: codeNumericIdSchema.optional(),
    head: codeGiteaShaSchema.optional(),
    base: codeGiteaShaSchema.optional(),
    runId: codeNumericIdSchema.optional(),
    runAttempt: z.number().int().min(0).max(10000).optional(),
    jobId: codeNumericIdSchema.optional(),
    offset: z.number().int().min(0).max(256 * 1024 * 1024).default(0),
    chunkBytes: z.number().int().min(1024).max(256 * 1024).default(64 * 1024),
    wikiName: wikiPageNameSchema.optional(),
});
export type GiteaInspectQuery = z.infer<typeof giteaInspectQuerySchema>;

export const giteaDraftCommentInputSchema = z.strictObject({
    path: repoRelativePathSchema,
    body: z.string().trim().min(1).max(16000),
    oldLine: z.number().int().min(0).max(1000000).default(0),
    newLine: z.number().int().min(0).max(1000000).default(0),
});
export type GiteaDraftCommentInput = z.infer<typeof giteaDraftCommentInputSchema>;

export const giteaMutateQuerySchema = z.strictObject({
    ...baseScope,
    op: z.enum(giteaMutateOps),
    number: codeNumericIdSchema.optional(),
    expectedHead: codeGiteaShaSchema.optional(),
    expectedBase: codeGiteaShaSchema.optional(),
    reviewId: codeNumericIdSchema.optional(),
    commentId: codeNumericIdSchema.optional(),
    event: z.enum(giteaReviewEvents).optional(),
    body: z.string().max(64000).optional(),
    comments: z.array(giteaDraftCommentInputSchema).max(100).optional(),
    resolved: z.boolean().optional(),
    mergeStyle: z.enum(giteaMergeStyles).optional(),
    mergeTitle: z.string().max(500).optional(),
    mergeMessage: z.string().max(8000).optional(),
    deleteBranchAfterMerge: z.boolean().optional(),
    mergeWhenChecksSucceed: z.boolean().optional(),
    updateStyle: z.enum(['merge', 'rebase']).optional(),
    actionsControl: z.enum(giteaActionsControls).optional(),
    workflowId: z.string().min(1).max(200).optional(),
    runId: codeNumericIdSchema.optional(),
    ref: z.string().min(1).max(255).optional(),
    wikiName: wikiPageNameSchema.optional(),
    wikiTitle: z.string().trim().min(1).max(200).optional(),
    wikiContent: z.string().max(512 * 1024).optional(),
    wikiMessage: z.string().max(500).optional(),
    expectedLastCommitSha: codeGiteaShaSchema.optional(),
    releaseId: codeNumericIdSchema.optional(),
    tagName: z.string().trim().min(1).max(200).optional(),
    targetCommitish: z.string().trim().max(255).optional(),
    releaseTitle: z.string().max(255).optional(),
    releaseBody: z.string().max(64000).optional(),
    draft: z.boolean().optional(),
    prerelease: z.boolean().optional(),
    repoDescription: z.string().max(2000).optional(),
    repoDefaultBranch: branchOrTagPatternSchema.optional(),
    repoPrivate: z.boolean().optional(),
    hasWiki: z.boolean().optional(),
    hasIssues: z.boolean().optional(),
    hasPullRequests: z.boolean().optional(),
    hasActions: z.boolean().optional(),
    hasReleases: z.boolean().optional(),
    allowMergeCommits: z.boolean().optional(),
    allowRebase: z.boolean().optional(),
    allowRebaseExplicit: z.boolean().optional(),
    allowSquashMerge: z.boolean().optional(),
    defaultDeleteBranchAfterMerge: z.boolean().optional(),
    collaborator: codeGiteaUserSchema.optional(),
    collaboratorPermission: z.enum(giteaCollaboratorPermissions).optional(),
    collaboratorAction: z.enum(['add', 'remove']).optional(),
    ruleAction: z.enum(['save', 'delete']).optional(),
    ruleName: branchOrTagPatternSchema.optional(),
    enablePush: z.boolean().optional(),
    enableApprovalsWhitelist: z.boolean().optional(),
    requiredApprovals: z.number().int().min(0).max(50).optional(),
    dismissStaleApprovals: z.boolean().optional(),
    enableStatusCheck: z.boolean().optional(),
    blockOnOutdatedBranch: z.boolean().optional(),
    hookId: codeNumericIdSchema.optional(),
    hookUrl: webhookUrlSchema.optional(),
    hookEvents: z.array(z.string().min(1).max(64)).max(50).optional(),
    hookActive: z.boolean().optional(),
    keyId: codeNumericIdSchema.optional(),
    keyTitle: safeKeyTitleSchema.optional(),
    keyPublic: safeKeyBodySchema.optional(),
    keyReadOnly: z.boolean().optional(),
});
export type GiteaMutateQuery = z.infer<typeof giteaMutateQuerySchema>;

/** Deterministic identity key used to cancel stale segmented Actions log streams. */
export function actionsLogStreamKey(params: {
    host: string;
    repo: string;
    repository: string;
    account: string;
    runId: string;
    runAttempt: number;
    jobId: string;
}): string {
    return `${params.host}|${params.repo}|${params.repository}|${params.account}|run:${params.runId}|attempt:${params.runAttempt}|job:${params.jobId}`;
}

export interface GiteaRepoPermissions {
    admin: boolean;
    push: boolean;
    pull: boolean;
}

export interface GiteaReviewItem {
    id: string;
    user: string;
    state: string;
    body: string;
    commitId: string;
    stale: boolean;
    official: boolean;
    dismissed: boolean;
    commentsCount: number;
    submittedAt: string;
    own: boolean;
}

export interface GiteaReviewCommentItem {
    id: string;
    reviewId: string;
    user: string;
    resolver: string;
    body: string;
    path: string;
    commitId: string;
    originalCommitId: string;
    diffHunk: string;
    line: number;
    oldLine: number;
    createdAt: string;
    resolved: boolean;
}

export interface GiteaPullDetailSummary {
    number: string;
    title: string;
    body: string;
    state: string;
    draft: boolean;
    author: string;
    head: string;
    base: string;
    headRef: string;
    baseRef: string;
    mergeBase: string;
    mergeable: boolean;
    merged: boolean;
    mergedCommitSha: string;
    conflictedFiles: string[];
    autoMergeMethod: string;
    autoMergeTitle: string;
    autoMergeMessage: string;
    ciState: string;
    additions: number;
    deletions: number;
    changedFiles: number;
    updatedAt: string;
}

export interface GiteaPullFileItem {
    filename: string;
    status: string;
    additions: number;
    deletions: number;
}

export interface GiteaPullBundle {
    pr: GiteaPullDetailSummary;
    diff: string;
    diffTruncated: boolean;
    files: GiteaPullFileItem[];
    reviews: GiteaReviewItem[];
    comments: GiteaReviewCommentItem[];
    permissions: GiteaRepoPermissions;
    canSelfReview: boolean;
}

export interface GiteaActionWorkflowItem {
    id: string;
    name: string;
    path: string;
    state: string;
}

export interface GiteaActionRunItem {
    id: string;
    runNumber: number;
    runAttempt: number;
    displayTitle: string;
    path: string;
    event: string;
    status: string;
    conclusion: string;
    headBranch: string;
    headSha: string;
    actor: string;
    createdAt: string;
    updatedAt: string;
}

export interface GiteaActionStepItem {
    number: number;
    name: string;
    status: string;
    conclusion: string;
}

export interface GiteaActionJobItem {
    id: string;
    runId: string;
    runAttempt: number;
    name: string;
    status: string;
    conclusion: string;
    runnerName: string;
    steps: GiteaActionStepItem[];
}

export interface GiteaActionsOverview {
    workflows: GiteaActionWorkflowItem[];
    runs: GiteaActionRunItem[];
    jobs: GiteaActionJobItem[];
    selectedRunId: string;
    selectedAttempt: number;
    permissions: GiteaRepoPermissions;
}

export interface GiteaActionsJobLogChunk {
    runId: string;
    runAttempt: number;
    jobId: string;
    offset: number;
    nextOffset: number;
    totalBytes: number;
    eof: boolean;
    text: string;
}

export interface GiteaWikiMeta {
    title: string;
    subUrl: string;
    lastCommitSha: string;
    lastCommitMessage: string;
}

export interface GiteaWikiPage {
    title: string;
    subUrl: string;
    content: string;
    lastCommitSha: string;
    commitCount: number;
}

export interface GiteaReleaseAsset {
    id: string;
    name: string;
    size: number;
    downloadCount: number;
}

export interface GiteaReleaseItem {
    id: string;
    tagName: string;
    targetCommitish: string;
    name: string;
    body: string;
    draft: boolean;
    prerelease: boolean;
    publishedAt: string;
    author: string;
    assets: GiteaReleaseAsset[];
}

export interface GiteaRepoSettingsData {
    permissions: GiteaRepoPermissions;
    description: string;
    defaultBranch: string;
    isPrivate: boolean;
    hasWiki: boolean;
    hasIssues: boolean;
    hasPullRequests: boolean;
    hasActions: boolean;
    hasReleases: boolean;
    allowMergeCommits: boolean;
    allowRebase: boolean;
    allowRebaseExplicit: boolean;
    allowSquashMerge: boolean;
    defaultDeleteBranchAfterMerge: boolean;
    collaborators: { login: string; permission: string }[];
    branchProtections: {
        ruleName: string;
        enablePush: boolean;
        requiredApprovals: number;
        dismissStaleApprovals: boolean;
        enableStatusCheck: boolean;
        blockOnOutdatedBranch: boolean;
    }[];
    tagProtections: { id: string; namePattern: string }[];
    hooks: { id: string; type: string; url: string; events: string[]; active: boolean }[];
    deployKeys: { id: string; title: string; fingerprint: string; readOnly: boolean }[];
}

export interface GiteaInspectResponse {
    /** False only if the base and head repositories are both known public. */
    repositoryPrivate?: boolean;
    provider?: 'gitea';
    host?: string;
    repo?: string;
    repository?: string;
    user?: string;
    account?: string;
    at?: string;
    error?: string;
    featureDisabled?: boolean;
    pullBundle?: GiteaPullBundle;
    actionsOverview?: GiteaActionsOverview;
    jobLog?: GiteaActionsJobLogChunk;
    wikiPages?: GiteaWikiMeta[];
    wikiPage?: GiteaWikiPage;
    releases?: GiteaReleaseItem[];
    settings?: GiteaRepoSettingsData;
}

export interface GiteaMutateResponse {
    provider?: 'gitea';
    host?: string;
    repo?: string;
    repository?: string;
    user?: string;
    account?: string;
    at?: string;
    error?: string;
    detail?: string;
    featureDisabled?: boolean;
    ok?: boolean;
    reviewId?: string;
    commentId?: string;
    merged?: boolean;
    autoMergeScheduled?: boolean;
    head?: string;
    base?: string;
    wikiLastCommitSha?: string;
    releaseId?: string;
    runId?: string;
}

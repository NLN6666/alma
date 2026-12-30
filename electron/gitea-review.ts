import { z } from 'zod';
import { CLI_OUTPUT_MAX, runCli, type CliRunner } from './board/issues';
import { parse, ReadError } from './collab-code-cli';
import {
    codeGiteaShaSchema as sha,
    codeGiteaUserSchema as userName,
    codeNumericIdSchema as id,
} from '../shared/lib/collabCodeContract';
import {
    giteaInspectQuerySchema,
    giteaMutateQuerySchema,
    type GiteaActionJobItem,
    type GiteaActionRunItem,
    type GiteaActionWorkflowItem,
    type GiteaInspectQuery,
    type GiteaInspectResponse,
    type GiteaMutateQuery,
    type GiteaMutateResponse,
    type GiteaPullBundle,
    type GiteaReleaseItem,
    type GiteaRepoPermissions,
    type GiteaRepoSettingsData,
    type GiteaReviewCommentItem,
    type GiteaReviewItem,
    type GiteaWikiMeta,
    type GiteaWikiPage,
} from '../shared/lib/collabGiteaReviewContract';

const pageSize = 50;
const maxDiffBytes = 2 * 1024 * 1024;
const loginSchema = z.object({ host: z.string(), user: userName, credential_available: z.boolean() });
const meSchema = z.object({ id, login: userName });
const permissionsSchema = z
    .object({
        admin: z.boolean().optional(),
        push: z.boolean().optional(),
        pull: z.boolean().optional(),
    })
    .optional();
const repoSchema = z.object({
    id,
    full_name: z.string(),
    html_url: z.string(),
    description: z.string().nullish(),
    default_branch: z.string().nullish(),
    private: z.boolean().optional(),
    internal: z.boolean().optional(),
    archived: z.boolean().optional(),
    has_wiki: z.boolean().optional(),
    has_issues: z.boolean().optional(),
    has_pull_requests: z.boolean().optional(),
    has_actions: z.boolean().optional(),
    has_releases: z.boolean().optional(),
    allow_merge_commits: z.boolean().optional(),
    allow_rebase: z.boolean().optional(),
    allow_rebase_explicit: z.boolean().optional(),
    allow_squash_merge: z.boolean().optional(),
    default_delete_branch_after_merge: z.boolean().optional(),
    permissions: permissionsSchema,
});

const pullDetailSchema = z.object({
    number: id,
    title: z.string(),
    body: z.string().nullish(),
    state: z.string(),
    draft: z.boolean().optional(),
    html_url: z.string(),
    user: z.object({ login: z.string() }).nullish(),
    head: z.object({
        sha, ref: z.string().nullish(), label: z.string().nullish(),
        repo_id: z.string().nullish(),
        repo: z.object({ id: z.string().nullish(), private: z.boolean().nullish(), internal: z.boolean().nullish(), archived: z.boolean().nullish() }).nullish(),
    }),
    base: z.object({ sha, ref: z.string().nullish(), label: z.string().nullish() }),
    merge_base: z.string().nullish(),
    mergeable: z.boolean().optional(),
    merged: z.boolean().optional(),
    merge_commit_sha: z.string().nullish(),
    conflicted_files: z.string().array().nullish(),
    auto_merge: z
        .object({
            merge_method: z.string().nullish(),
            commit_title: z.string().nullish(),
            commit_message: z.string().nullish(),
        })
        .nullish(),
    additions: z.string().nullish(),
    deletions: z.string().nullish(),
    changed_files: z.string().nullish(),
    updated_at: z.string().nullish(),
});

const reviewSchema = z.object({
    id,
    user: z.object({ login: z.string() }).nullish(),
    state: z.string(),
    body: z.string().nullish(),
    commit_id: z.string().nullish(),
    stale: z.boolean().optional(),
    official: z.boolean().optional(),
    dismissed: z.boolean().optional(),
    comments_count: z.string().nullish(),
    submitted_at: z.string().nullish(),
});

const reviewCommentSchema = z.object({
    id,
    pull_request_review_id: z.string().nullish(),
    user: z.object({ login: z.string() }).nullish(),
    resolver: z.object({ login: z.string() }).nullish(),
    body: z.string().nullish(),
    path: z.string().nullish(),
    commit_id: z.string().nullish(),
    original_commit_id: z.string().nullish(),
    diff_hunk: z.string().nullish(),
    position: z.string().nullish(),
    original_position: z.string().nullish(),
    created_at: z.string().nullish(),
});

const pullFileSchema = z.object({
    filename: z.string(),
    status: z.string(),
    additions: z.string().nullish(),
    deletions: z.string().nullish(),
});

const workflowSchema = z.object({
    id: z.string(),
    name: z.string(),
    path: z.string(),
    state: z.string().nullish(),
});

const runSchema = z.object({
    id,
    run_number: z.string().nullish(),
    run_attempt: z.string().nullish(),
    display_title: z.string().nullish(),
    path: z.string().nullish(),
    event: z.string().nullish(),
    status: z.string().nullish(),
    conclusion: z.string().nullish(),
    head_branch: z.string().nullish(),
    head_sha: z.string().nullish(),
    actor: z.object({ login: z.string() }).nullish(),
    created_at: z.string().nullish(),
    updated_at: z.string().nullish(),
});

const jobStepSchema = z.object({
    number: z.string().nullish(),
    name: z.string(),
    status: z.string().nullish(),
    conclusion: z.string().nullish(),
});

const jobSchema = z.object({
    id,
    run_id: id,
    run_attempt: z.string().nullish(),
    name: z.string(),
    status: z.string().nullish(),
    conclusion: z.string().nullish(),
    runner_name: z.string().nullish(),
    steps: jobStepSchema.array().nullish(),
});

const wikiMetaSchema = z.object({
    title: z.string(),
    sub_url: z.string(),
    last_commit: z
        .object({
            sha: z.string().nullish(),
            message: z.string().nullish(),
        })
        .nullish(),
});

const wikiPageSchema = wikiMetaSchema.extend({
    content_base64: z.string(),
    commit_count: z.string().nullish(),
});

const releaseSchema = z.object({
    id,
    tag_name: z.string(),
    target_commitish: z.string().nullish(),
    name: z.string().nullish(),
    body: z.string().nullish(),
    draft: z.boolean().optional(),
    prerelease: z.boolean().optional(),
    published_at: z.string().nullish(),
    author: z.object({ login: z.string() }).nullish(),
    assets: z
        .object({
            id,
            name: z.string(),
            size: z.string().nullish(),
            download_count: z.string().nullish(),
        })
        .array()
        .nullish(),
});

function num(v: string | null | undefined): number {
    const n = Number(v ?? '0');
    return Number.isFinite(n) && n >= 0 ? Math.trunc(n) : 0;
}

function permsOf(raw: z.infer<typeof permissionsSchema>): GiteaRepoPermissions {
    return {
        admin: Boolean(raw?.admin),
        push: Boolean(raw?.push),
        pull: raw?.pull !== false,
    };
}

function req<T>(v: T | undefined, code = 'invalid'): T {
    if (v === undefined) throw new ReadError(code);
    return v;
}

function apiCli(signal: AbortSignal, run: CliRunner) {
    return async (args: string[], stdin?: string): Promise<string> => {
        signal.throwIfAborted();
        const res = await run('gt', args, { signal, storedLogin: true, stdin });
        signal.throwIfAborted();
        if (res.missing) throw new ReadError('missing');
        if (res.code !== 0) {
            const msg = `${res.stderr}\n${res.stdout}`;
            if (/\b429\b|rate limit/i.test(msg)) throw new ReadError('limit');
            if (/\b401\b|not logged in|unauthorized/i.test(msg) || res.code === 4) throw new ReadError('login');
            if (/\b409\b|conflict|not mergeable|already exists/i.test(msg)) throw new ReadError('conflict');
            if (/\b422\b|unprocessable/i.test(msg)) throw new ReadError('unprocessable');
            if (/\b405\b|method not allowed/i.test(msg)) throw new ReadError('not_allowed');
            if (/\b40[34]\b|not found|forbidden/i.test(msg)) throw new ReadError('denied');
            if (/unknown (flag|command|JSON field)/i.test(msg)) throw new ReadError('unsupported');
            throw new ReadError('offline');
        }
        if (res.stdout.length >= CLI_OUTPUT_MAX) throw new ReadError('large');
        return res.stdout;
    };
}

function utf8SafeSlice(buf: Buffer, offset: number, maxBytes: number): { text: string; nextOffset: number; eof: boolean } {
    const total = buf.length;
    if (offset >= total) return { text: '', nextOffset: total, eof: true };
    let start = offset;
    // If offset lands on a UTF-8 continuation byte (10xxxxxx), advance to the next lead byte.
    while (start < total && (buf[start] & 0xc0) === 0x80) start++;
    if (start >= total) return { text: '', nextOffset: total, eof: true };
    let end = Math.min(total, start + maxBytes);
    if (end < total) {
        // Back off from trailing continuation bytes so we never split a multi-byte character.
        while (end > start && (buf[end] & 0xc0) === 0x80) end--;
        if (end === start) end = Math.min(total, start + maxBytes);
    }
    const text = buf.subarray(start, end).toString('utf8');
    return { text, nextOffset: end, eof: end >= total };
}

function decodeBase64Utf8(raw: string): string {
    if (!raw) return '';
    const bytes = Buffer.from(raw, 'base64');
    return bytes.toString('utf8');
}

function reviewDisabled() {
    return process.env.ALMA_DISABLE_GITEA_REVIEW === '1';
}

function actionsDisabled() {
    return process.env.ALMA_DISABLE_GITEA_ACTIONS === '1';
}

async function openSession(
    scope: { host: string; repo: string; repository: string; user: string; account: string },
    signal: AbortSignal,
    run: CliRunner,
) {
    const invoke = apiCli(signal, run);
    const active = async () => {
        const list = loginSchema
            .array()
            .parse(parse(await invoke(['auth', 'status', '--active', '--host', scope.host, '--no-input', '--json', 'host,user,credential_available'])));
        if (list.length !== 1 || list[0].host !== scope.host || !list[0].credential_available) throw new ReadError('login');
        return list[0].user;
    };
    const user = await active();
    if (user !== scope.user) throw new ReadError('account');
    const call = (method: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE', endpoint: string, body?: unknown) => {
        const args = ['api', '--host', scope.host, '--user', user, '--no-input', '-X', method, endpoint];
        if (body !== undefined) {
            args.push('-H', 'Content-Type: application/json', '--input', '-');
            return invoke(args, JSON.stringify(body));
        }
        return invoke(args);
    };
    const who = async () => {
        const me = meSchema.parse(parse(await call('GET', 'user')));
        if (me.login !== user || me.id !== scope.account) throw new ReadError('account');
        return me.id;
    };
    const account = await who();
    const root = `repos/${scope.repo}`;
    const verifyRepo = async () => {
        const repo = repoSchema.parse(parse(await call('GET', root)));
        if (repo.id !== scope.repository || repo.full_name !== scope.repo || repo.html_url !== `${scope.host}/${scope.repo}`) {
            throw new ReadError('repository');
        }
        return repo;
    };
    const repo = await verifyRepo();
    const reverify = async () => {
        const current = await verifyRepo();
        if ((await active()) !== user || (await who()) !== account) throw new ReadError('account');
        return current;
    };
    return { call, root, repo, user, account, reverify };
}

export async function inspectGitea(input: unknown, signal: AbortSignal, run: CliRunner = runCli): Promise<GiteaInspectResponse> {
    try {
        const q = giteaInspectQuerySchema.parse(input);
        if ((q.op === 'actions_overview' || q.op === 'actions_job_log') && actionsDisabled()) {
            return { error: 'disabled', featureDisabled: true };
        }
        const session = await openSession(q, signal, run);
        const result = await runInspect(q, session);
        const current = await session.reverify();
        if (result.pullBundle && (current.private !== session.repo.private || current.internal !== session.repo.internal || current.archived !== session.repo.archived)) {
            throw new ReadError('changed');
        }
        return {
            provider: 'gitea',
            host: q.host,
            repo: q.repo,
            repository: q.repository,
            user: session.user,
            account: session.account,
            at: new Date().toISOString(),
            ...result,
        };
    } catch (err) {
        if (signal.aborted) return { error: 'cancelled' };
        if (err instanceof ReadError) return { error: err.message };
        if (err instanceof z.ZodError || err instanceof SyntaxError || err instanceof TypeError) return { error: 'invalid' };
        throw err;
    }
}

// A public target can receive a PR from a private fork. Missing fork
// metadata must not turn a normal readable PR into exportable evidence.
function pullVisibility(repo: z.infer<typeof repoSchema>, head: z.infer<typeof pullDetailSchema>['head']) {
    if (repo.archived || head.repo?.archived) return undefined;
    if (repo.private || repo.internal || head.repo?.private || head.repo?.internal) return true;
    if (repo.private !== false || (head.repo_id && head.repo?.id && head.repo_id !== head.repo.id)) return undefined;
    const source = head.repo_id ?? head.repo?.id;
    if (source === repo.id || (source && head.repo?.private === false)) return false;
    return undefined;
}

async function runInspect(
    q: GiteaInspectQuery,
    s: Awaited<ReturnType<typeof openSession>>,
): Promise<Partial<GiteaInspectResponse>> {
    const getJson = async (path: string) => parse(await s.call('GET', s.root + path));
    const permissions = permsOf(s.repo.permissions);

    switch (q.op) {
        case 'pr_bundle': {
            const number = req(q.number);
            const prPath = `/pulls/${number}`;
            const rawPR = pullDetailSchema.parse(await getJson(prPath));
            if (rawPR.number !== number || rawPR.html_url !== `${q.host}/${q.repo}${prPath}`) throw new ReadError('changed');
            if ((q.head && rawPR.head.sha !== q.head) || (q.base && rawPR.base.sha !== q.base)) throw new ReadError('changed');
            const head = rawPR.head.sha;
            const base = rawPR.base.sha;
            let ciState = 'none';
            try {
                const st = z.object({ sha, state: z.string(), total_count: z.string() }).parse(await getJson(`/commits/${head}/status`));
                if (st.sha !== head) throw new ReadError('changed');
                ciState = st.total_count === '0' ? 'none' : st.state;
            } catch (err) {
                if (err instanceof ReadError && err.message === 'denied') ciState = 'denied';
                else throw err;
            }
            const rawDiff = await s.call('GET', `${s.root}${prPath}.diff`);
            const diffTruncated = Buffer.byteLength(rawDiff, 'utf8') > maxDiffBytes;
            const diff = diffTruncated ? utf8SafeSlice(Buffer.from(rawDiff, 'utf8'), 0, maxDiffBytes).text : rawDiff;

            const filesRaw = pullFileSchema.array().parse(await getJson(`${prPath}/files?limit=${pageSize}&page=1`));
            const reviewsRaw = reviewSchema.array().parse(await getJson(`${prPath}/reviews?limit=${pageSize}&page=1`));
            const comments: GiteaReviewCommentItem[] = [];
            for (const rv of reviewsRaw) {
                if (rv.state === 'PENDING' && rv.user?.login !== s.user) continue;
                try {
                    const cs = reviewCommentSchema.array().parse(await getJson(`${prPath}/reviews/${rv.id}/comments`));
                    for (const c of cs) {
                        comments.push({
                            id: c.id,
                            reviewId: c.pull_request_review_id ?? rv.id,
                            user: c.user?.login ?? '',
                            resolver: c.resolver?.login ?? '',
                            body: c.body ?? '',
                            path: c.path ?? '',
                            commitId: c.commit_id ?? '',
                            originalCommitId: c.original_commit_id ?? '',
                            diffHunk: c.diff_hunk ?? '',
                            line: num(c.position),
                            oldLine: num(c.original_position),
                            createdAt: c.created_at ?? '',
                            resolved: Boolean(c.resolver?.login),
                        });
                    }
                } catch (err) {
                    if (!(err instanceof ReadError) || err.message !== 'denied') throw err;
                }
            }
            const after = pullDetailSchema.parse(await getJson(prPath));
            const repositoryPrivate = pullVisibility(s.repo, rawPR.head);
            if (after.number !== number || after.html_url !== rawPR.html_url || after.head.sha !== head || after.base.sha !== base ||
                (after.head.repo_id ?? after.head.repo?.id) !== (rawPR.head.repo_id ?? rawPR.head.repo?.id) ||
                pullVisibility(s.repo, after.head) !== repositoryPrivate) throw new ReadError('changed');
            const reviews: GiteaReviewItem[] = reviewsRaw
                .filter(rv => rv.state !== 'PENDING' || rv.user?.login === s.user)
                .map(rv => ({
                    id: rv.id,
                    user: rv.user?.login ?? '',
                    state: rv.state,
                    body: rv.body ?? '',
                    commitId: rv.commit_id ?? '',
                    stale: Boolean(rv.stale),
                    official: Boolean(rv.official),
                    dismissed: Boolean(rv.dismissed),
                    commentsCount: num(rv.comments_count),
                    submittedAt: rv.submitted_at ?? '',
                    own: rv.user?.login === s.user,
                }));
            const bundle: GiteaPullBundle = {
                pr: {
                    number: rawPR.number,
                    title: rawPR.title,
                    body: rawPR.body ?? '',
                    state: rawPR.state,
                    draft: Boolean(rawPR.draft),
                    author: rawPR.user?.login ?? '',
                    head,
                    base,
                    headRef: rawPR.head.ref ?? rawPR.head.label ?? '',
                    baseRef: rawPR.base.ref ?? rawPR.base.label ?? '',
                    mergeBase: rawPR.merge_base ?? '',
                    mergeable: rawPR.mergeable !== false,
                    merged: Boolean(rawPR.merged),
                    mergedCommitSha: rawPR.merge_commit_sha ?? '',
                    conflictedFiles: rawPR.conflicted_files ?? [],
                    autoMergeMethod: rawPR.auto_merge?.merge_method ?? '',
                    autoMergeTitle: rawPR.auto_merge?.commit_title ?? '',
                    autoMergeMessage: rawPR.auto_merge?.commit_message ?? '',
                    ciState,
                    additions: num(rawPR.additions),
                    deletions: num(rawPR.deletions),
                    changedFiles: num(rawPR.changed_files),
                    updatedAt: rawPR.updated_at ?? '',
                },
                diff,
                diffTruncated,
                files: filesRaw.map(f => ({
                    filename: f.filename,
                    status: f.status,
                    additions: num(f.additions),
                    deletions: num(f.deletions),
                })),
                reviews,
                comments,
                permissions,
                canSelfReview: rawPR.user?.login === s.user,
            };
            return { pullBundle: bundle, repositoryPrivate };
        }
        case 'actions_overview': {
            const wfResp = z.object({ workflows: workflowSchema.array().nullish() }).parse(await getJson('/actions/workflows'));
            const workflows: GiteaActionWorkflowItem[] = (wfResp.workflows ?? []).map(w => ({
                id: w.id,
                name: w.name,
                path: w.path,
                state: w.state ?? '',
            }));
            const runsResp = z
                .object({ workflow_runs: runSchema.array().nullish() })
                .parse(await getJson(`/actions/runs?limit=${pageSize}&page=${q.page}`));
            const runs: GiteaActionRunItem[] = (runsResp.workflow_runs ?? []).map(r => ({
                id: r.id,
                runNumber: num(r.run_number),
                runAttempt: num(r.run_attempt) || 1,
                displayTitle: r.display_title ?? r.path ?? `#${r.id}`,
                path: r.path ?? '',
                event: r.event ?? '',
                status: r.status ?? '',
                conclusion: r.conclusion ?? '',
                headBranch: r.head_branch ?? '',
                headSha: r.head_sha ?? '',
                actor: r.actor?.login ?? '',
                createdAt: r.created_at ?? '',
                updatedAt: r.updated_at ?? '',
            }));
            const selectedRun = q.runId ? runs.find(r => r.id === q.runId) : runs[0];
            const selectedRunId = q.runId ?? selectedRun?.id ?? '';
            const selectedAttempt = q.runAttempt && q.runAttempt > 0 ? q.runAttempt : selectedRun?.runAttempt ?? 1;
            const jobs: GiteaActionJobItem[] = [];
            if (selectedRunId) {
                const jobsResp = z
                    .object({ jobs: jobSchema.array().nullish() })
                    .parse(await getJson(`/actions/runs/${selectedRunId}/attempts/${selectedAttempt}/jobs`));
                for (const j of jobsResp.jobs ?? []) {
                    if (j.run_id !== selectedRunId) continue;
                    jobs.push({
                        id: j.id,
                        runId: j.run_id,
                        runAttempt: num(j.run_attempt) || selectedAttempt,
                        name: j.name,
                        status: j.status ?? '',
                        conclusion: j.conclusion ?? '',
                        runnerName: j.runner_name ?? '',
                        steps: (j.steps ?? []).map(st => ({
                            number: num(st.number),
                            name: st.name,
                            status: st.status ?? '',
                            conclusion: st.conclusion ?? '',
                        })),
                    });
                }
            }
            return {
                actionsOverview: { workflows, runs, jobs, selectedRunId, selectedAttempt, permissions },
            };
        }
        case 'actions_job_log': {
            const runId = req(q.runId);
            const runAttempt = req(q.runAttempt);
            const jobId = req(q.jobId);
            const job = jobSchema.parse(await getJson(`/actions/jobs/${jobId}`));
            if (job.run_id !== runId || (num(job.run_attempt) || 1) !== runAttempt) {
                throw new ReadError('changed');
            }
            const rawLog = await s.call('GET', `${s.root}/actions/jobs/${jobId}/logs`);
            const buf = Buffer.from(rawLog, 'utf8');
            const slice = utf8SafeSlice(buf, q.offset, q.chunkBytes);
            return {
                jobLog: {
                    runId,
                    runAttempt,
                    jobId,
                    offset: q.offset,
                    nextOffset: slice.nextOffset,
                    totalBytes: buf.length,
                    eof: slice.eof,
                    text: slice.text,
                },
            };
        }
        case 'wiki_list': {
            const rows = wikiMetaSchema.array().parse(await getJson(`/wiki/pages?limit=${pageSize}&page=${q.page}`));
            const wikiPages: GiteaWikiMeta[] = rows.map(w => ({
                title: w.title,
                subUrl: w.sub_url,
                lastCommitSha: w.last_commit?.sha ?? '',
                lastCommitMessage: w.last_commit?.message ?? '',
            }));
            return { wikiPages };
        }
        case 'wiki_page': {
            const wikiName = req(q.wikiName);
            const p = wikiPageSchema.parse(await getJson(`/wiki/page/${encodeURIComponent(wikiName)}`));
            const wikiPage: GiteaWikiPage = {
                title: p.title,
                subUrl: p.sub_url,
                content: decodeBase64Utf8(p.content_base64),
                lastCommitSha: p.last_commit?.sha ?? '',
                commitCount: num(p.commit_count),
            };
            return { wikiPage };
        }
        case 'releases_list': {
            const rows = releaseSchema.array().parse(await getJson(`/releases?limit=${pageSize}&page=${q.page}`));
            const releases: GiteaReleaseItem[] = rows.map(r => ({
                id: r.id,
                tagName: r.tag_name,
                targetCommitish: r.target_commitish ?? '',
                name: r.name ?? r.tag_name,
                body: r.body ?? '',
                draft: Boolean(r.draft),
                prerelease: Boolean(r.prerelease),
                publishedAt: r.published_at ?? '',
                author: r.author?.login ?? '',
                assets: (r.assets ?? []).map(a => ({
                    id: a.id,
                    name: a.name,
                    size: num(a.size),
                    downloadCount: num(a.download_count),
                })),
            }));
            return { releases };
        }
        case 'repo_settings': {
            if (!permissions.admin) throw new ReadError('denied');
            const collabsRaw = z
                .object({ login: z.string(), permission: z.string().nullish(), role_name: z.string().nullish() })
                .array()
                .parse(await getJson('/collaborators'));
            const bpRaw = z
                .object({
                    rule_name: z.string().nullish(),
                    branch_name: z.string().nullish(),
                    enable_push: z.boolean().optional(),
                    required_approvals: z.string().nullish(),
                    dismiss_stale_approvals: z.boolean().optional(),
                    enable_status_check: z.boolean().optional(),
                    block_on_outdated_branch: z.boolean().optional(),
                })
                .array()
                .parse(await getJson('/branch_protections'));
            const tpRaw = z
                .object({ id, name_pattern: z.string() })
                .array()
                .parse(await getJson('/tag_protections'));
            const hooksRaw = z
                .object({
                    id,
                    type: z.string().nullish(),
                    url: z.string().nullish(),
                    config: z.object({ url: z.string().nullish() }).nullish(),
                    events: z.string().array().nullish(),
                    active: z.boolean().optional(),
                })
                .array()
                .parse(await getJson('/hooks'));
            const keysRaw = z
                .object({
                    id,
                    title: z.string(),
                    fingerprint: z.string().nullish(),
                    read_only: z.boolean().optional(),
                })
                .array()
                .parse(await getJson('/keys'));
            const settings: GiteaRepoSettingsData = {
                permissions,
                description: s.repo.description ?? '',
                defaultBranch: s.repo.default_branch ?? '',
                isPrivate: Boolean(s.repo.private),
                hasWiki: Boolean(s.repo.has_wiki),
                hasIssues: Boolean(s.repo.has_issues),
                hasPullRequests: Boolean(s.repo.has_pull_requests),
                hasActions: Boolean(s.repo.has_actions),
                hasReleases: Boolean(s.repo.has_releases),
                allowMergeCommits: Boolean(s.repo.allow_merge_commits),
                allowRebase: Boolean(s.repo.allow_rebase),
                allowRebaseExplicit: Boolean(s.repo.allow_rebase_explicit),
                allowSquashMerge: Boolean(s.repo.allow_squash_merge),
                defaultDeleteBranchAfterMerge: Boolean(s.repo.default_delete_branch_after_merge),
                collaborators: collabsRaw.map(c => ({
                    login: c.login,
                    permission: c.permission ?? c.role_name ?? 'write',
                })),
                branchProtections: bpRaw.map(b => ({
                    ruleName: b.rule_name ?? b.branch_name ?? '',
                    enablePush: Boolean(b.enable_push),
                    requiredApprovals: num(b.required_approvals),
                    dismissStaleApprovals: Boolean(b.dismiss_stale_approvals),
                    enableStatusCheck: Boolean(b.enable_status_check),
                    blockOnOutdatedBranch: Boolean(b.block_on_outdated_branch),
                })),
                tagProtections: tpRaw.map(t => ({ id: t.id, namePattern: t.name_pattern })),
                hooks: hooksRaw.map(h => ({
                    id: h.id,
                    type: h.type ?? 'gitea',
                    url: h.url ?? h.config?.url ?? '',
                    events: h.events ?? [],
                    active: h.active !== false,
                })),
                deployKeys: keysRaw.map(k => ({
                    id: k.id,
                    title: k.title,
                    fingerprint: k.fingerprint ?? '',
                    readOnly: k.read_only !== false,
                })),
            };
            return { settings };
        }
    }
}

function isReviewMutateOp(op: GiteaMutateQuery['op']): boolean {
    return (
        op === 'review_create' ||
        op === 'review_submit' ||
        op === 'review_delete' ||
        op === 'comment_reply' ||
        op === 'comment_resolve' ||
        op === 'pull_merge' ||
        op === 'pull_cancel_automerge' ||
        op === 'pull_update'
    );
}

export async function mutateGitea(input: unknown, signal: AbortSignal, run: CliRunner = runCli): Promise<GiteaMutateResponse> {
    try {
        const q = giteaMutateQuerySchema.parse(input);
        if (isReviewMutateOp(q.op) && reviewDisabled()) {
            return { error: 'disabled', featureDisabled: true };
        }
        if (q.op === 'actions_run_control' && actionsDisabled()) {
            return { error: 'disabled', featureDisabled: true };
        }
        const session = await openSession(q, signal, run);
        const result = await runMutate(q, session);
        await session.reverify();
        return {
            provider: 'gitea',
            host: q.host,
            repo: q.repo,
            repository: q.repository,
            user: session.user,
            account: session.account,
            at: new Date().toISOString(),
            ok: true,
            ...result,
        };
    } catch (err) {
        if (signal.aborted) return { error: 'cancelled' };
        if (err instanceof ReadError) return { error: err.message };
        if (err instanceof z.ZodError || err instanceof SyntaxError || err instanceof TypeError) return { error: 'invalid' };
        throw err;
    }
}

async function verifyExpectedPR(
    q: GiteaMutateQuery,
    s: Awaited<ReturnType<typeof openSession>>,
) {
    const number = req(q.number);
    const expectedHead = req(q.expectedHead);
    const expectedBase = req(q.expectedBase);
    const pr = pullDetailSchema.parse(parse(await s.call('GET', `${s.root}/pulls/${number}`)));
    if (pr.number !== number || pr.head.sha !== expectedHead || pr.base.sha !== expectedBase) {
        throw new ReadError('changed');
    }
    return pr;
}

async function runMutate(
    q: GiteaMutateQuery,
    s: Awaited<ReturnType<typeof openSession>>,
): Promise<Partial<GiteaMutateResponse>> {
    const permissions = permsOf(s.repo.permissions);
    const isAdmin = permissions.admin;

    switch (q.op) {
        case 'review_create': {
            const pr = await verifyExpectedPR(q, s);
            const event = req(q.event);
            if ((event === 'APPROVED' || event === 'REQUEST_CHANGES') && pr.user?.login === s.user) {
                throw new ReadError('self_review');
            }
            if (event === 'REQUEST_CHANGES' && !(q.body ?? '').trim()) {
                throw new ReadError('invalid');
            }
            const payload = {
                event,
                body: q.body ?? '',
                commit_id: pr.head.sha,
                comments: (q.comments ?? []).map(c => ({
                    path: c.path,
                    body: c.body,
                    old_position: c.oldLine,
                    new_position: c.newLine,
                })),
            };
            const created = reviewSchema.parse(parse(await s.call('POST', `${s.root}/pulls/${pr.number}/reviews`, payload)));
            return { reviewId: created.id, head: pr.head.sha, base: pr.base.sha };
        }
        case 'review_submit': {
            const pr = await verifyExpectedPR(q, s);
            const reviewId = req(q.reviewId);
            const event = req(q.event);
            if (event === 'PENDING') throw new ReadError('invalid');
            if ((event === 'APPROVED' || event === 'REQUEST_CHANGES') && pr.user?.login === s.user) {
                throw new ReadError('self_review');
            }
            if (event === 'REQUEST_CHANGES' && !(q.body ?? '').trim()) {
                throw new ReadError('invalid');
            }
            const submitted = reviewSchema.parse(
                parse(await s.call('POST', `${s.root}/pulls/${pr.number}/reviews/${reviewId}`, { event, body: q.body ?? '' })),
            );
            return { reviewId: submitted.id, head: pr.head.sha, base: pr.base.sha };
        }
        case 'review_delete': {
            const pr = await verifyExpectedPR(q, s);
            const reviewId = req(q.reviewId);
            await s.call('DELETE', `${s.root}/pulls/${pr.number}/reviews/${reviewId}`);
            return { reviewId, head: pr.head.sha, base: pr.base.sha };
        }
        case 'comment_reply': {
            const pr = await verifyExpectedPR(q, s);
            const commentId = req(q.commentId);
            const body = req(q.body).trim();
            if (!body) throw new ReadError('invalid');
            const reply = reviewCommentSchema.parse(
                parse(await s.call('POST', `${s.root}/pulls/${pr.number}/comments/${commentId}/replies`, { body })),
            );
            return { commentId: reply.id, head: pr.head.sha, base: pr.base.sha };
        }
        case 'comment_resolve': {
            const pr = await verifyExpectedPR(q, s);
            const commentId = req(q.commentId);
            const action = q.resolved !== false ? 'resolve' : 'unresolve';
            await s.call('POST', `${s.root}/pulls/${pr.number}/comments/${commentId}/${action}`);
            return { commentId, head: pr.head.sha, base: pr.base.sha };
        }
        case 'pull_merge': {
            const pr = await verifyExpectedPR(q, s);
            if (!pr.mergeable && !q.mergeWhenChecksSucceed) throw new ReadError('conflict');
            const doStyle = req(q.mergeStyle);
            const payload: Record<string, unknown> = {
                do: doStyle,
                head_commit_id: pr.head.sha,
            };
            if (q.mergeTitle !== undefined) payload.merge_title_field = q.mergeTitle;
            if (q.mergeMessage !== undefined) payload.merge_message_field = q.mergeMessage;
            if (q.deleteBranchAfterMerge !== undefined) payload.delete_branch_after_merge = q.deleteBranchAfterMerge;
            if (q.mergeWhenChecksSucceed) payload.merge_when_checks_succeed = true;
            await s.call('POST', `${s.root}/pulls/${pr.number}/merge`, payload);
            return {
                merged: !q.mergeWhenChecksSucceed,
                autoMergeScheduled: Boolean(q.mergeWhenChecksSucceed),
                head: pr.head.sha,
                base: pr.base.sha,
            };
        }
        case 'pull_cancel_automerge': {
            const pr = await verifyExpectedPR(q, s);
            await s.call('DELETE', `${s.root}/pulls/${pr.number}/merge`);
            return { autoMergeScheduled: false, head: pr.head.sha, base: pr.base.sha };
        }
        case 'pull_update': {
            const pr = await verifyExpectedPR(q, s);
            const style = q.updateStyle ?? 'merge';
            await s.call('POST', `${s.root}/pulls/${pr.number}/update?style=${style}`);
            const updated = pullDetailSchema.parse(parse(await s.call('GET', `${s.root}/pulls/${pr.number}`)));
            return { head: updated.head.sha, base: updated.base.sha };
        }
        case 'actions_run_control': {
            const ctrl = req(q.actionsControl);
            if (ctrl === 'dispatch') {
                const wf = req(q.workflowId);
                const ref = req(q.ref);
                const raw = await s.call('POST', `${s.root}/actions/workflows/${encodeURIComponent(wf)}/dispatches`, { ref });
                let runId: string | undefined;
                if (raw.trim()) {
                    const parsed = z.object({ workflow_run_id: id.optional() }).safeParse(parse(raw));
                    if (parsed.success) runId = parsed.data.workflow_run_id;
                }
                return { runId };
            }
            const runId = req(q.runId);
            const suffix = ctrl === 'cancel' ? 'cancel' : ctrl === 'rerun' ? 'rerun' : 'rerun-failed-jobs';
            await s.call('POST', `${s.root}/actions/runs/${runId}/${suffix}`);
            return { runId };
        }
        case 'wiki_save': {
            const title = req(q.wikiTitle);
            const content = req(q.wikiContent);
            const message = q.wikiMessage ?? `Update ${title}`;
            const contentBase64 = Buffer.from(content, 'utf8').toString('base64');
            if (q.wikiName) {
                if (q.expectedLastCommitSha) {
                    const current = wikiPageSchema.parse(parse(await s.call('GET', `${s.root}/wiki/page/${encodeURIComponent(q.wikiName)}`)));
                    if ((current.last_commit?.sha ?? '') !== q.expectedLastCommitSha) {
                        throw new ReadError('conflict');
                    }
                }
                const saved = wikiPageSchema.parse(
                    parse(
                        await s.call('PATCH', `${s.root}/wiki/page/${encodeURIComponent(q.wikiName)}`, {
                            title,
                            content_base64: contentBase64,
                            message,
                        }),
                    ),
                );
                return { wikiLastCommitSha: saved.last_commit?.sha ?? '' };
            }
            const created = wikiPageSchema.parse(
                parse(
                    await s.call('POST', `${s.root}/wiki/new`, {
                        title,
                        content_base64: contentBase64,
                        message,
                    }),
                ),
            );
            return { wikiLastCommitSha: created.last_commit?.sha ?? '' };
        }
        case 'wiki_delete': {
            const wikiName = req(q.wikiName);
            await s.call('DELETE', `${s.root}/wiki/page/${encodeURIComponent(wikiName)}`);
            return {};
        }
        case 'release_save': {
            const body: Record<string, unknown> = {};
            if (q.tagName !== undefined) body.tag_name = q.tagName;
            if (q.targetCommitish !== undefined) body.target_commitish = q.targetCommitish;
            if (q.releaseTitle !== undefined) body.name = q.releaseTitle;
            if (q.releaseBody !== undefined) body.body = q.releaseBody;
            if (q.draft !== undefined) body.draft = q.draft;
            if (q.prerelease !== undefined) body.prerelease = q.prerelease;
            if (q.releaseId) {
                const updated = releaseSchema.parse(parse(await s.call('PATCH', `${s.root}/releases/${q.releaseId}`, body)));
                return { releaseId: updated.id };
            }
            req(q.tagName);
            const created = releaseSchema.parse(parse(await s.call('POST', `${s.root}/releases`, body)));
            return { releaseId: created.id };
        }
        case 'release_delete': {
            const releaseId = req(q.releaseId);
            await s.call('DELETE', `${s.root}/releases/${releaseId}`);
            return { releaseId };
        }
        case 'settings_repo_patch': {
            if (!isAdmin) throw new ReadError('denied');
            const body: Record<string, unknown> = {};
            if (q.repoDescription !== undefined) body.description = q.repoDescription;
            if (q.repoDefaultBranch !== undefined) body.default_branch = q.repoDefaultBranch;
            if (q.repoPrivate !== undefined) body.private = q.repoPrivate;
            if (q.hasWiki !== undefined) body.has_wiki = q.hasWiki;
            if (q.hasIssues !== undefined) body.has_issues = q.hasIssues;
            if (q.hasPullRequests !== undefined) body.has_pull_requests = q.hasPullRequests;
            if (q.hasActions !== undefined) body.has_actions = q.hasActions;
            if (q.hasReleases !== undefined) body.has_releases = q.hasReleases;
            if (q.allowMergeCommits !== undefined) body.allow_merge_commits = q.allowMergeCommits;
            if (q.allowRebase !== undefined) body.allow_rebase = q.allowRebase;
            if (q.allowRebaseExplicit !== undefined) body.allow_rebase_explicit = q.allowRebaseExplicit;
            if (q.allowSquashMerge !== undefined) body.allow_squash_merge = q.allowSquashMerge;
            if (q.defaultDeleteBranchAfterMerge !== undefined) {
                body.default_delete_branch_after_merge = q.defaultDeleteBranchAfterMerge;
            }
            await s.call('PATCH', s.root, body);
            return {};
        }
        case 'settings_collaborator': {
            if (!isAdmin) throw new ReadError('denied');
            const collaborator = req(q.collaborator);
            const action = req(q.collaboratorAction);
            if (action === 'remove') {
                await s.call('DELETE', `${s.root}/collaborators/${encodeURIComponent(collaborator)}`);
                return {};
            }
            await s.call('PUT', `${s.root}/collaborators/${encodeURIComponent(collaborator)}`, {
                permission: q.collaboratorPermission ?? 'write',
            });
            return {};
        }
        case 'settings_branch_protection': {
            if (!isAdmin) throw new ReadError('denied');
            const ruleName = req(q.ruleName);
            const action = req(q.ruleAction);
            if (action === 'delete') {
                await s.call('DELETE', `${s.root}/branch_protections/${encodeURIComponent(ruleName)}`);
                return {};
            }
            const body: Record<string, unknown> = {
                rule_name: ruleName,
                branch_name: ruleName,
                enable_push: Boolean(q.enablePush),
                required_approvals: q.requiredApprovals ?? 0,
                dismiss_stale_approvals: Boolean(q.dismissStaleApprovals),
                enable_status_check: Boolean(q.enableStatusCheck),
                block_on_outdated_branch: Boolean(q.blockOnOutdatedBranch),
            };
            try {
                await s.call('PATCH', `${s.root}/branch_protections/${encodeURIComponent(ruleName)}`, body);
            } catch (err) {
                if (err instanceof ReadError && err.message === 'denied') {
                    await s.call('POST', `${s.root}/branch_protections`, body);
                } else {
                    throw err;
                }
            }
            return {};
        }
        case 'settings_tag_protection': {
            if (!isAdmin) throw new ReadError('denied');
            const action = req(q.ruleAction);
            if (action === 'delete') {
                await s.call('DELETE', `${s.root}/tag_protections/${req(q.keyId)}`);
                return {};
            }
            await s.call('POST', `${s.root}/tag_protections`, { name_pattern: req(q.ruleName) });
            return {};
        }
        case 'settings_hook': {
            if (!isAdmin) throw new ReadError('denied');
            const action = req(q.ruleAction);
            if (action === 'delete') {
                await s.call('DELETE', `${s.root}/hooks/${req(q.hookId)}`);
                return {};
            }
            const body = {
                type: 'gitea',
                active: q.hookActive !== false,
                events: q.hookEvents ?? ['push', 'pull_request'],
                config: { url: req(q.hookUrl), content_type: 'json' },
            };
            if (q.hookId) {
                await s.call('PATCH', `${s.root}/hooks/${q.hookId}`, body);
            } else {
                await s.call('POST', `${s.root}/hooks`, body);
            }
            return {};
        }
        case 'settings_deploy_key': {
            if (!isAdmin) throw new ReadError('denied');
            const action = req(q.ruleAction);
            if (action === 'delete') {
                await s.call('DELETE', `${s.root}/keys/${req(q.keyId)}`);
                return {};
            }
            await s.call('POST', `${s.root}/keys`, {
                title: req(q.keyTitle),
                key: req(q.keyPublic),
                read_only: q.keyReadOnly !== false,
            });
            return {};
        }
    }
}

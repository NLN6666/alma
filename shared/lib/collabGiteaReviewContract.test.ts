import { describe, expect, it } from 'vitest';
import {
    actionsLogStreamKey,
    giteaInspectQuerySchema,
    giteaMutateQuerySchema,
} from './collabGiteaReviewContract';

const base = {
    host: 'https://git.internal.test',
    repo: 'team/demo',
    repository: '42',
    user: 'alice',
    account: '7',
};

describe('collabGiteaReviewContract', () => {
    it('accepts valid inspect queries and rejects unknown fields or traversal', () => {
        const ok = giteaInspectQuerySchema.parse({
            ...base,
            op: 'actions_job_log',
            runId: '101',
            runAttempt: 2,
            jobId: '501',
            offset: 4096,
            chunkBytes: 16384,
        });
        expect(ok.op).toBe('actions_job_log');
        expect(ok.runAttempt).toBe(2);

        expect(() => giteaInspectQuerySchema.parse({ ...base, op: 'pr_bundle', extra: 'nope' })).toThrow();
        expect(() => giteaInspectQuerySchema.parse({ ...base, op: 'wiki_page', wikiName: '../secret' })).toThrow();
        expect(() => giteaInspectQuerySchema.parse({ ...base, host: 'http://git.internal.test', op: 'wiki_list' })).toThrow();
    });

    it('accepts valid mutate queries and rejects unsafe URLs, paths, or extra keys', () => {
        const ok = giteaMutateQuerySchema.parse({
            ...base,
            op: 'review_create',
            number: '12',
            expectedHead: 'a'.repeat(40),
            expectedBase: 'b'.repeat(40),
            event: 'PENDING',
            body: 'draft review',
            comments: [{ path: 'src/main.go', body: 'check err', newLine: 18 }],
        });
        expect(ok.event).toBe('PENDING');

        expect(() => giteaMutateQuerySchema.parse({ ...base, op: 'review_create', token: 'secret' })).toThrow();
        expect(() =>
            giteaMutateQuerySchema.parse({
                ...base,
                op: 'review_create',
                comments: [{ path: '../outside.go', body: 'x', newLine: 1 }],
            }),
        ).toThrow();
        expect(() =>
            giteaMutateQuerySchema.parse({
                ...base,
                op: 'settings_hook',
                hookUrl: 'javascript:alert(1)',
            }),
        ).toThrow();
    });

    it('builds distinct deterministic Actions log stream keys per run, attempt, and job', () => {
        const k1 = actionsLogStreamKey({ ...base, runId: '10', runAttempt: 1, jobId: '99' });
        const k2 = actionsLogStreamKey({ ...base, runId: '10', runAttempt: 2, jobId: '99' });
        const k3 = actionsLogStreamKey({ ...base, runId: '10', runAttempt: 1, jobId: '100' });
        expect(k1).not.toBe(k2);
        expect(k1).not.toBe(k3);
    });
});

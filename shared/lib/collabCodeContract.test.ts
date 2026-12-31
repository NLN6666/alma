import { describe, expect, it } from 'vitest';
import {
    collabCodeScopeKey,
    giteaCodeQuerySchema,
    githubCodeQuerySchema,
} from './collabCodeContract';

const shaA = 'a'.repeat(40);
const shaB = 'b'.repeat(40);

describe('collabCodeContract', () => {
    it('rejects arbitrary URL, path, command, header, and credential fields', () => {
        const baseGitea = {
            host: 'https://git.test/team',
            repo: 'team/demo',
            repository: '101',
            kind: 'pulls',
        };
        const baseGitHub = {
            host: 'https://github.test',
            repo: 'team/demo',
            repository: '202',
            kind: 'pulls',
        };
        for (const extra of [
            { url: 'https://evil.test/api' },
            { path: '/user' },
            { cmd: 'sh' },
            { args: ['--help'] },
            { token: 'secret' },
            { headers: { Authorization: 'Bearer x' } },
            { method: 'POST' },
        ]) {
            expect(giteaCodeQuerySchema.safeParse({ ...baseGitea, ...extra }).success).toBe(false);
            expect(githubCodeQuerySchema.safeParse({ ...baseGitHub, ...extra }).success).toBe(false);
        }
    });

    it('allows pinned repository reads but rejects unsupported operations and host/repo traversal', () => {
        for (const kind of ['commits', 'commit', 'issues', 'issue', 'reviews', 'center_tree', 'center_blob', 'center_revision']) {
            expect(githubCodeQuerySchema.safeParse({host: 'https://github.test', repo: 'team/demo', repository: '202', kind}).success).toBe(true);
        }
        for (const kind of ['branches', 'tree', 'blob', 'push', 'merge', 'review_create']) {
            expect(
                githubCodeQuerySchema.safeParse({
                    host: 'https://github.test',
                    repo: 'team/demo',
                    repository: '202',
                    kind,
                }).success,
            ).toBe(false);
        }
        expect(
            giteaCodeQuerySchema.safeParse({
                host: 'https://git.test/../team',
                repo: 'team/demo',
                repository: '101',
                kind: 'branches',
            }).success,
        ).toBe(false);
        expect(
            githubCodeQuerySchema.safeParse({
                host: 'https://github.test',
                repo: 'team/..',
                repository: '202',
                kind: 'pulls',
            }).success,
        ).toBe(false);
        expect(
            githubCodeQuerySchema.safeParse({
                host: 'https://github.test:8443',
                repo: 'team/demo',
                repository: '202',
                kind: 'pulls',
            }).success,
        ).toBe(false);
    });

    it('isolates scope keys across provider, host, account, repo ID, PR number, and SHA', () => {
        const base = {
            provider: 'gitea' as const,
            host: 'https://git.test',
            account: '11',
            repository: '101',
            kind: 'diff' as const,
            number: '4',
            head: shaA,
            base: shaB,
            page: 1,
        };
        const keys = new Set([
            collabCodeScopeKey(base),
            collabCodeScopeKey({ ...base, provider: 'github', host: 'https://github.test' }),
            collabCodeScopeKey({ ...base, host: 'https://other.test' }),
            collabCodeScopeKey({ ...base, account: '22' }),
            collabCodeScopeKey({ ...base, repository: '202' }),
            collabCodeScopeKey({ ...base, number: '5' }),
            collabCodeScopeKey({ ...base, head: shaB }),
            collabCodeScopeKey({ ...base, base: shaA }),
            collabCodeScopeKey({ ...base, page: 2 }),
        ]);
        expect(keys.size).toBe(9);
    });
});

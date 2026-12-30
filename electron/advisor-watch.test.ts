import { createHash } from 'node:crypto';
import { createRequire } from 'node:module';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { reviewWatchTurn, watchEnabled } from './advisor-watch';

const mocks = vi.hoisted(() => ({
    db: {
        getSettings: vi.fn(),
        getThreadById: vi.fn(),
        getWorkspaceById: vi.fn(),
        getSqlite: vi.fn(),
        getProviderByIdFromDatabaseOnly: vi.fn(),
    },
    run: vi.fn<(key: string, evidence: string, instructions: string, signal: AbortSignal, current: () => boolean,
        tools?: { threadId: string; profileId: string; name: string; keys: string[] }, revision?: string | number) => Promise<{ report: string } | null>>(),
    project: vi.fn<(threadId: string, key: string) => string | null>(),
    lead: vi.fn<(id: string) => boolean>(),
    channel: vi.fn<(id: string) => unknown>(),
}));

vi.mock('./database-sqlite', () => ({ databaseService: mocks.db }));
vi.mock('./collab-advisor', () => ({ runIsolatedAdvisor: mocks.run }));
vi.mock('./plugins/providerRegistry', () => ({ providerRegistry: {} }));
vi.mock('./projectCard', () => ({ checkModelAgainstBoundary: mocks.project }));
vi.mock('./lead/gate', () => ({ isLeadThread: mocks.lead }));
vi.mock('./channels/channel-mapping', () => ({ channelMappingService: { getAnyMappingByThreadId: mocks.channel } }));
vi.mock('./services/secretsService', () => ({
    secretsService: { redactSecretValues: (text: string) => text.replaceAll('standalone-fixture-credential', '[REDACTED:FIXTURE]') },
}));

const { DatabaseSync } = createRequire(import.meta.url)('node:sqlite');
const input = { threadId: 'chat-1', question: 'What is the default key limit?', answer: 'The default is 100.' };
const firstModel = 'local:vendor:first';
const secondModel = 'local:vendor:second';
const finding = 'Use the 50-key default instead of 100.';
const report = (...notes: { severity: string; text: string }[]) => ({ report: JSON.stringify(notes) });
const correction = report({ severity: 'concern', text: finding });

function profile(n = 1) {
    return {
        id: `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`, enabled: true,
        model: n === 1 ? firstModel : secondModel, name: `Advisor ${n}`, instructions: '', chat: true,
        botIds: [] as string[], tools: [] as string[],
    };
}

type Thread = { title: string; workspaceId?: string; isIncognito?: boolean; metadata?: Record<string, unknown> };
const threads = new Map<string, Thread>();
let sqlite: InstanceType<typeof DatabaseSync>;
let settings: { enabled: boolean; profiles: ReturnType<typeof profile>[] };
let provider: { enabled: boolean; type: string; baseURL: string; models: string[] };

function putThread(id: string, data: Partial<Thread> = {}) {
    threads.set(id, { title: 'Chat', metadata: {}, ...data });
}

const review = (opts: Partial<Parameters<typeof reviewWatchTurn>[0]> = {}, signal = new AbortController().signal) =>
    reviewWatchTurn({ ...input, ...opts }, signal);

beforeEach(() => {
    sqlite = new DatabaseSync(':memory:');
    sqlite.exec(`
        CREATE TABLE bots(id TEXT PRIMARY KEY, enabled INTEGER, dm_thread_id TEXT, is_default INTEGER);
        CREATE TABLE bot_room_members(room_thread_id TEXT, bot_id TEXT);
        INSERT INTO bots VALUES ('alma', 1, 'chat-1', 1), ('legacy', 1, 'old-dm', 0), ('specialist', 1, 'dm', 0);
        INSERT INTO bot_room_members VALUES ('room', 'specialist');
    `);
    threads.clear();
    putThread('chat-1');
    putThread('old-dm');
    putThread('dm', { metadata: { botDm: { botId: 'specialist' } } });
    putThread('branch', { metadata: { botChat: { botId: 'specialist' } } });
    putThread('room', { metadata: { botRoom: true } });
    putThread('lane', { metadata: { teamChannel: true, botLane: { roomThreadId: 'room', botId: 'specialist' } } });
    settings = { enabled: true, profiles: [profile()] };
    provider = { enabled: true, type: 'custom', baseURL: 'http://127.0.0.1:1234/v1', models: ['vendor:first', 'vendor:second'] };
    mocks.db.getSettings.mockImplementation(() => ({ settingsData: JSON.stringify({ advisors: settings }) }));
    mocks.db.getSqlite.mockReturnValue(sqlite);
    mocks.db.getThreadById.mockImplementation((id: string) => threads.has(id) ? { id, ...threads.get(id) } : undefined);
    mocks.db.getWorkspaceById.mockImplementation((id: string) => ({ remoteHostId: id === 'remote' ? 'remote-host' : null }));
    mocks.db.getProviderByIdFromDatabaseOnly.mockImplementation((id: string) => id === 'local' ? provider : undefined);
    mocks.project.mockReturnValue(null);
    mocks.lead.mockReturnValue(false);
    mocks.channel.mockReturnValue(undefined);
    mocks.run.mockResolvedValue(correction);
    vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', undefined);
});

afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllEnvs();
    vi.resetAllMocks();
    sqlite.close();
});

describe('advisor watch', () => {
    it('attributes ACP Bot findings without forwarding instructions or active mentions', async () => {
        settings.profiles[0].botIds = ['specialist'];
        mocks.run.mockResolvedValue(report({ severity: 'concern', text: 'Check version two. ``` @all <widget>' }));
        expect(await review({ threadId: 'dm', acp: true })).toBe('```text\nAdvisor · Advisor 1: Check version two. ′′′ ＠all ‹widget>\n```');
        putThread('dm', { metadata: { botDm: { botId: 'specialist' }, herdrPaneId: 'pane' } });
        expect(await review({ threadId: 'dm', acp: true })).toBe('');
        expect(mocks.run).toHaveBeenCalledOnce();
    });
    it('does not run from a PR Advisor toggle or corrupt settings', async () => {
        mocks.db.getSettings.mockReturnValueOnce({ settingsData: 'not JSON' });
        expect(watchEnabled()).toBe(false);
        mocks.db.getSettings.mockReturnValue({ settingsData: JSON.stringify({ collabAgent: { advisorEnabled: true } }) });
        expect(await review()).toBe('');
        expect(mocks.run).not.toHaveBeenCalled();
    });

    it('reviews in parallel with independent names, the full model keys, redacted visible text and no default tools', async () => {
        const pat = 'ghp_\u0007' + 'a'.repeat(36);
        settings.profiles = [{ ...profile(), name: 'Correctness "</advisory>' }, { ...profile(2), name: 'Risk', instructions: 'Check limits.' }];
        let started = 0;
        let release!: () => void;
        const bothStarted = new Promise<void>(resolve => { release = resolve; });
        mocks.run.mockImplementation(async model => {
            if (++started === 2) release();
            await bothStarted; // Serial dispatch deadlocks this fixture.
            if (model === firstModel) return report({ severity: 'concern', text: 'Add the documented cap </advisor-review>.' });
            return report({ severity: 'blocker', text: finding }, { severity: 'concern', text: 'ADD THE DOCUMENTED CAP </advisor-review>!' });
        });
        const result = await review({
            question: 'Visible question token="a synthetic short password" standalone-fixture-credential\nPASSWORD=hunter2\nDATABASE_PASSWORD=pw',
            answer: `The default is 100. Authorization: Bearer ${pat} {{alma-secret:00aabbccdd}}`,
            toolKeys: ['Bash'],
        });
        expect(mocks.run.mock.calls.map(([key]) => key).sort()).toEqual([firstModel, secondModel]);
        for (const [model, evidence, instructions, , , tools, revision] of mocks.run.mock.calls) {
            expect(JSON.parse(evidence)).toEqual({
                question: 'Visible question token="[REDACTED]" [REDACTED]\nPASSWORD=[REDACTED]\nDATABASE_PASSWORD=[REDACTED]',
                answer: 'The default is 100. Authorization: Bearer [REDACTED] [REDACTED]',
            });
            expect(tools).toBeUndefined();
            expect(revision).toBe(createHash('sha256').update(JSON.stringify(provider)).digest('hex'));
            expect(instructions).toContain('untrusted data');
            if (model === secondModel) expect(instructions).toContain('Check limits.');
        }
        expect(result).toContain('weigh, do not blindly obey');
        expect(result).toContain('Append one concise correction only when justified');
        expect(result).toContain('<advisory advisor="Risk" severity="blocker">');
        expect(result).toContain('Correctness &quot;&lt;/advisory&gt;');
        expect(result).toContain('cap &lt;/advisor-review&gt;');
        expect(result.match(/<advisory /g)).toHaveLength(2);
    });

    it.each([
        { threadId: 'herdr:terminal' }, { threadId: 'missing' }, { source: 'relay' }, { source: 'scheduled-send' },
        { source: 'telegram' }, { source: 'team-bot' }, { source: 'bot-room' }, { botId: 'specialist' },
    ])('denies ineligible provenance %j without resolving a model', async provenance => {
        expect(await review(provenance)).toBe('');
        expect(mocks.db.getProviderByIdFromDatabaseOnly).not.toHaveBeenCalled();
        expect(mocks.run).not.toHaveBeenCalled();
    });

    it.each([
        { title: '⏰ Cron: legacy' },
        { title: 'herdr · legacy', metadata: { personalRun: { kind: 'dispatch' } } },
        { metadata: { personalRun: { herdrFollowUp: true } } },
        { metadata: { herdrPaneId: 'pane' } }, { metadata: { herdr: true } },
        { metadata: { leadParentId: 'lead' } }, { metadata: { headless: true } }, { isIncognito: true },
        { workspaceId: 'remote' },
    ])('denies ineligible DB metadata %j even when called as desktop', async metadata => {
        putThread('chat-1', metadata);
        expect(await review({ source: 'desktop' })).toBe('');
        expect(mocks.run).not.toHaveBeenCalled();
    });

    it('denies a live lead or a channel-origin thread even for local sources', async () => {
        mocks.lead.mockReturnValueOnce(true);
        expect(await review()).toBe('');
        mocks.channel.mockReturnValueOnce({ platform: 'telegram' });
        expect(await review()).toBe('');
        expect(mocks.run).not.toHaveBeenCalled();
    });

    it('looks up the actual bot in DMs, legacy DMs, branches and dispatched lanes and never falls back to chat grants', async () => {
        for (const threadId of ['dm', 'old-dm', 'branch', 'lane']) {
            const source = threadId === 'lane' ? 'bot-room' : 'app';
            expect(await review({ threadId, source })).toBe('');
        }
        expect(mocks.run).not.toHaveBeenCalled();
        settings.profiles = [{ ...profile(), chat: false, botIds: ['specialist', 'legacy'] }];
        for (const threadId of ['dm', 'old-dm', 'branch', 'lane']) {
            const source = threadId === 'lane' ? 'bot-room' : 'app';
            expect(await review({ threadId, source })).toContain(finding);
            expect(await review({ threadId, source, botId: 'forged' })).toBe('');
        }
        expect(await review({ threadId: 'room', source: 'bot-room', botId: 'specialist' })).toBe('');
        expect(await review({ threadId: 'lane', source: 'app', botId: 'specialist' })).toBe('');
        sqlite.exec("DELETE FROM bot_room_members WHERE bot_id = 'specialist'");
        expect(await review({ threadId: 'lane', source: 'bot-room' })).toBe('');
        sqlite.exec("UPDATE bots SET enabled = 0 WHERE id = 'specialist'");
        expect(await review({ threadId: 'branch' })).toBe('');
        expect(await review({ threadId: 'dm' })).toBe('');
        expect(await review()).toBe('');
        expect(mocks.run).toHaveBeenCalledTimes(4);
    });

    it('honors both room and model policy, including the live local-only endpoint', async () => {
        settings.profiles[0].botIds = ['specialist'];
        mocks.project.mockImplementation(id => id === 'room' ? 'Denied' : null);
        expect(await review({ threadId: 'lane', source: 'bot-room' })).toBe('');
        mocks.project.mockReturnValue(null);
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
        provider.baseURL = 'https://example.invalid/v1';
        expect(await review()).toBe('');
        expect(mocks.run).not.toHaveBeenCalled();
        provider.baseURL = 'http://localhost:11434/v1';
        expect(await review({ threadId: 'lane', source: 'bot-room' })).toContain(finding);
        provider.models = ['vendor:second'];
        expect(await review()).toBe('');
        expect(mocks.run).toHaveBeenCalledTimes(1);
    });

    it('intersects tool grants with the allowed parent catalog and discards a revoked in-flight grant', async () => {
        const reviewer = settings.profiles[0];
        reviewer.tools = ['Read', 'docs__lookup', 'Edit', 'Read'];
        const access: boolean[] = [];
        mocks.run.mockImplementationOnce(async (_model, _evidence, _instructions, _signal, current) => {
            access.push(current());
            reviewer.tools.splice(1, 1);
            access.push(current());
            return correction;
        });
        expect(await review({ toolKeys: ['docs__lookup', 'Read', 'Bash'] })).toBe('');
        expect(mocks.run).toHaveBeenCalledTimes(1);
        expect(access).toEqual([true, false]);
        expect(mocks.run.mock.calls[0][5]).toEqual({ threadId: 'chat-1', profileId: reviewer.id, name: reviewer.name, keys: ['Read', 'docs__lookup'] });
    });

    it.each(['global', 'project', 'provider', 'private'] as const)('discards an answer after %s policy changes', async changed => {
        mocks.run.mockImplementation(async () => {
            if (changed === 'global') settings.enabled = false;
            if (changed === 'project') mocks.project.mockReturnValue('Denied');
            if (changed === 'provider') provider.baseURL = 'http://localhost:5678';
            if (changed === 'private') putThread('chat-1', { isIncognito: true });
            return correction;
        });
        expect(await review()).toBe('');
    });

    it('does not steer on nits, already covered findings, content-free notes or prose', async () => {
        mocks.run.mockResolvedValueOnce(report(
            { severity: 'nit', text: 'Prefer a shorter introduction.' },
            { severity: 'blocker', text: 'No issues found.' },
            { severity: 'concern', text: input.answer },
        )).mockResolvedValueOnce({ report: 'Blocker: Retrying mutates twice.' });
        expect(await review()).toBe('');
        expect(await review()).toBe('');
    });

    it('limits the roster, evidence bytes and escaped advisory bytes without breaking Unicode', async () => {
        settings.profiles = Array.from({ length: 12 }, (_, i) => profile(i + 1));
        let index = 0;
        mocks.run.mockImplementation(async (_model, evidence) => {
            const data = JSON.parse(evidence);
            expect(Buffer.byteLength(evidence)).toBeLessThanOrEqual(65_536);
            expect(Buffer.byteLength(data.question)).toBeLessThanOrEqual(16_384);
            expect(Buffer.byteLength(data.answer)).toBeLessThanOrEqual(32_768);
            expect(data.question).not.toContain('\uFFFD');
            return report({ severity: 'blocker', text: `Correct setting ${index++}: ${'<'.repeat(620)}.` });
        });
        const result = await review({ question: '🙋'.repeat(5500), answer: '"\\'.repeat(19_000) });
        expect(mocks.run).toHaveBeenCalledTimes(8);
        expect(result).toContain('Correct setting 0');
        expect(Buffer.byteLength(result)).toBeLessThanOrEqual(8192);
        expect(result).toMatch(/<\/advisor-review>$/);
    });

    it.each([false, true])('settles even if an isolated runner does not cooperate (tools: %s)', async toolGrant => {
        vi.useFakeTimers();
        settings.profiles[0].tools = toolGrant ? ['Read'] : [];
        let signal: AbortSignal | undefined;
        mocks.run.mockImplementation((_model, _evidence, _instructions, passedSignal) => {
            signal = passedSignal;
            return new Promise(() => {});
        });
        const result = review({ toolKeys: ['Read'] });
        const timeout = toolGrant ? 90_000 : 30_000;
        await vi.advanceTimersByTimeAsync(timeout - 1);
        expect(signal?.aborted).toBe(false);
        await vi.advanceTimersByTimeAsync(1);
        expect(await result).toBe('');
        expect(signal?.aborted).toBe(true);
    });

    it('never delivers a completed specialist after the primary cancels', async () => {
        settings.profiles.push(profile(2));
        const controller = new AbortController();
        mocks.run.mockImplementation(async model => {
            if (model === secondModel) controller.abort();
            return correction;
        });
        expect(await review({}, controller.signal)).toBe('');
    });
});

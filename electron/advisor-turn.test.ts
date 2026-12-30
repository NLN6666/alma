import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { once } from 'node:events';
import type { AddressInfo } from 'node:net';
import type { LanguageModelV4StreamPart } from '@ai-sdk/provider';
import { MockLanguageModelV4, simulateReadableStream } from 'ai/test';
import { tool, zodSchema, type ToolSet, type UIMessage } from 'ai';
import express from 'express';
import { z } from 'zod';
import type { TurnContext } from './chat-turn-context';
import { advisorCorrection, captureAdvisorInput, registerAdvisorBridge, reviewFinalAnswer } from './advisor-turn';
import { getWorkspaceRoot } from './tools/utils';

const mocks = vi.hoisted(() => ({
    model: vi.fn(), approve: vi.fn(), context: vi.fn((_ctx, run) => run()), settings: vi.fn(),
}));
vi.mock('./database-sqlite', () => ({ databaseService: {
    getThreadById: (id: string) => ({ id, title: 'Chat', metadata: {}, workspaceId: 'ws' }),
    getWorkspaceById: () => ({ id: 'ws', path: '/workspace' }),
    getSqlite: () => ({ prepare: () => ({ all: () => [] }) }), getSettings: mocks.settings,
    getProviderByIdFromDatabaseOnly: () => ({ enabled: true, type: 'custom', models: ['check'] }),
} }));
vi.mock('./plugins/providerRegistry', () => ({ providerRegistry: {} }));
vi.mock('./ai-model', () => ({ getAIModelByProviderId: mocks.model }));
vi.mock('./tool-approval', () => ({ requestToolApproval: mocks.approve }));
vi.mock('./tools/toolHooks', () => ({ toolHooksContext: { runWithContext: mocks.context } }));
vi.mock('./lead/gate', () => ({ isLeadThread: () => false }));
vi.mock('./projectCard', () => ({ checkModelAgainstBoundary: () => null, filterToolsByProjectBoundary: (tools: ToolSet) => tools }));
vi.mock('./channels/channel-mapping', () => ({ channelMappingService: { getAnyMappingByThreadId: () => null } }));
vi.mock('./services/secretsService', () => ({ secretsService: { redactSecretValues: (s: string) => s.replaceAll('private-value', '[REDACTED]') } }));

const profile = { id: 'fafafafa-1111-4111-8111-111111111111', name: 'Checker', model: 'gateway:check', instructions: 'Check versions.', enabled: true, chat: true, botIds: [], tools: ['Read', 'docs__lookup'] };
const question: Pick<UIMessage, 'role' | 'parts'> = { role: 'user', parts: [{ type: 'text', text: 'Which version?' }] };
const answer: Pick<UIMessage, 'parts'> = { parts: [{ type: 'reasoning', text: 'hidden-123' }, { type: 'text', text: 'Version one.' }] };
const finding = JSON.stringify([{ severity: 'blocker', text: 'Version two is required by the current lockfile.' }]);
function modelWith(text: string, callTool?: string) {
    let calls = 0;
    return new MockLanguageModelV4({ doStream: async () => {
        const call = callTool && !calls++;
        const chunks: LanguageModelV4StreamPart[] = call ? [
            { type: 'tool-call', toolCallId: 't', toolName: callTool!, input: '{"path":"lockfile"}' },
        ] : [
            { type: 'text-start', id: 'r' }, { type: 'text-delta', id: 'r', delta: text }, { type: 'text-end', id: 'r' },
        ];
        chunks.push({ type: 'finish', finishReason: { unified: call ? 'tool-calls' : 'stop', raw: call ? 'tool_calls' : 'stop' }, usage: {
            inputTokens: { total: 7, cacheRead: undefined, cacheWrite: undefined, noCache: 7 },
            outputTokens: { total: 3, text: 3, reasoning: 0 },
        } });
        return { stream: simulateReadableStream({ chunks }) };
    } });
}
function turn() {
    return { threadId: 'thread', workspacePath: '/workspace', advisorInput: captureAdvisorInput('thread', question), abortController: new AbortController() } as TurnContext;
}

beforeEach(() => {
    vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', undefined);
    mocks.settings.mockReturnValue({ settingsData: JSON.stringify({ advisors: { enabled: true, profiles: [profile] } }) });
    mocks.approve.mockResolvedValue({ approved: true });
});
afterEach(() => { vi.clearAllMocks(); vi.unstubAllEnvs(); });

it('reads only the present user text and never reviews Herdr, background work, PR context or a room history', () => {
    expect(captureAdvisorInput('herdr:pane', question)).toBeUndefined();
    for (const opts of [{ source: 'cron' }, { source: 'bot-room' }, { userMessageMetadata: { automated: true } }, { ephemeralContext: '[协同面板 · 当前对话关联的任务节点]' }]) {
        expect(captureAdvisorInput('thread', question, opts)).toBeUndefined();
    }
    expect(captureAdvisorInput('lane', question, { source: 'bot-room', advisorQuestion: 'human input' })?.question).toBe('human input');
    expect(captureAdvisorInput('thread', null)).toBeUndefined();
});

it('executes an approved scoped tool, redacts its output, and delivers at most one tool-free correction', async () => {
    const reviewer = modelWith(finding, 'Read');
    mocks.model.mockResolvedValue(reviewer);
    const read = vi.fn(async () => `${getWorkspaceRoot()} lockfile v2 private-value`);
    const local = tool({ inputSchema: zodSchema(z.object({ path: z.string() })), execute: read });
    const t = turn();
    const review = () => reviewFinalAnswer(t, answer, { Read: local, Bash: local }, () => ({}), () => false);
    const advice = await review();
    expect(advice).toContain('Version two');
    expect(await review()).toBe('');
    expect(read).toHaveBeenCalledOnce();
    expect(mocks.context.mock.calls[0][0]).toMatchObject({ threadId: 'thread', sessionId: expect.stringMatching(/^advisor:/), toolCatalog: ['Read'] });
    expect(reviewer.doStreamCalls[0].tools?.map(t => t.name)).toEqual(['Read']);
    const prompt = JSON.stringify(reviewer.doStreamCalls[1].prompt);
    expect(prompt).toContain('/workspace lockfile v2');
    expect(prompt).not.toMatch(/hidden-123|private-value/);
    const primary = modelWith('Correction: use version two.');
    const fixed = await advisorCorrection({ aiModel: primary, systemWithCache: [], providerOptions: {}, maxOutputTokens: 500 }, [{ role: 'user', content: 'Which version?' }], advice, t.abortController.signal);
    expect(fixed?.text).toBe('Correction: use version two.');
    expect(primary.doStreamCalls).toHaveLength(1);
    expect(primary.doStreamCalls[0].tools ?? []).toEqual([]);
    expect(JSON.stringify(primary.doStreamCalls[0].prompt)).toContain('Version two');
});

it('drops denied calls, stale steering, and corrections the parent declined', async () => {
    mocks.approve.mockResolvedValueOnce({ approved: false });
    mocks.model.mockResolvedValue(modelWith(finding, 'Read'));
    const read = vi.fn(async () => 'not allowed');
    const catalog = { Read: tool({ inputSchema: zodSchema(z.object({ path: z.string() })), execute: read }) };
    expect(await reviewFinalAnswer(turn(), answer, catalog, () => ({}), () => false)).toBe('');
    expect(read).not.toHaveBeenCalled();
    mocks.model.mockResolvedValue(modelWith(finding));
    let checked = false;
    expect(await reviewFinalAnswer(turn(), answer, undefined, () => ({}), () => { const last = checked; checked = true; return last; })).toBe('');
    const fix = await advisorCorrection({ aiModel: modelWith('NO_CORRECTION'), systemWithCache: [], providerOptions: {}, maxOutputTokens: 500 }, [], 'Check again', new AbortController().signal);
    expect(fix?.text).toBe('');
});

it('reserves a shared write only once across concurrently reviewing profiles', async () => {
    const profiles = [1, 2].map(n => ({ ...profile, id: profile.id.slice(0, -1) + n, name: `Checker ${n}`, tools: ['Write'] }));
    mocks.settings.mockReturnValue({ settingsData: JSON.stringify({ advisors: { enabled: true, profiles } }) });
    mocks.model.mockImplementation(() => modelWith(finding, 'Write'));
    const write = vi.fn(async () => 'saved');
    const catalog = { Write: tool({ inputSchema: zodSchema(z.object({ path: z.string() })), execute: write }) };
    expect(await reviewFinalAnswer(turn(), answer, catalog, () => ({}), () => false)).toContain('Version two');
    expect(mocks.model).toHaveBeenCalledTimes(2);
    expect(mocks.approve).toHaveBeenCalledOnce();
    expect(write).toHaveBeenCalledOnce();
});

it('binds an authenticated Go MCP callback to the exact turn and profile without exposing session credentials', async () => {
    const model = modelWith(finding, 'docs__lookup');
    mocks.model.mockResolvedValue(model);
    const app = express();
    const server = app.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    const secret = 'only-on-the-bridge';
    const token = 'private-ticket';
    const seen: unknown[] = [];
    registerAdvisorBridge(app, h => h['x-alma-go-secret'] === secret, { base, secret });
    app.post('/__alma_go/advisors/tool', express.json(), (req, res) => {
        if (req.headers['x-alma-go-secret'] !== secret) return res.sendStatus(403);
        seen.push(req.body);
        res.json({ output: 'docs: version two' });
    });
    const request = (key: string) => fetch(base + '/__alma_go/advisors/review', {
        method: 'POST', headers: { 'content-type': 'application/json', 'x-alma-go-secret': key },
        body: JSON.stringify({ threadId: 'thread', question: 'Which version?', answer: 'Version one.', toolSession: token,
            tools: ['docs__lookup', 'docs__publish'].map(name => ({ name, inputSchema: { type: 'object', properties: { path: { type: 'string' } } } })) }),
    });
    try {
        expect((await request('wrong')).status).toBe(403);
        expect(seen).toEqual([]);
        expect(await (await request(secret)).json()).toMatchObject({ advice: expect.stringContaining('Version two') });
        expect(seen).toEqual([{ threadId: 'thread', profileId: profile.id, session: token, name: 'docs__lookup', args: { path: 'lockfile' } }]);
        expect(model.doStreamCalls[0].tools?.map(t => t.name)).toEqual(['docs__lookup']);
        expect(JSON.stringify(model.doStreamCalls[1].prompt)).toContain('docs: version two');
        expect(JSON.stringify(model.doStreamCalls)).not.toMatch(/private-ticket|only-on-the-bridge/);
    } finally {
        const closed = once(server, 'close');
        server.close();
        await closed;
    }
});

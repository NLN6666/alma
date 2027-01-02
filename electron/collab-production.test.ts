import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import express from 'express';
import { once } from 'node:events';
import { createServer, request } from 'node:http';
import type { OutgoingHttpHeaders } from 'node:http';
import type { AddressInfo } from 'node:net';
import { MockLanguageModelV4, simulateReadableStream } from 'ai/test';
import type { LanguageModelV4StreamPart } from '@ai-sdk/provider';
import { registerCollabReviewBridge, runProductionReview } from './collab-advisor';
import { registerCollabCodexDraft, runCollabCodexDraft } from './collab-codex-draft';
import { discoverPanel, initialPanelReads, nativePanelInstructions } from './collab-native';
import { collabThreadProof, dispatchCollabCLI } from './collab-thread';
import { iabNativeHost } from './iab-native-host';
import { bindCatalog, mainScope } from './mcp-turn';
import { currentLlmSession, runInLlmSession } from './llm-session';
import { foregroundCollabTurn, pluginProviderModelsKey } from './collab-production';

const db = vi.hoisted(() => ({
    getSettings: vi.fn(),
    getProviderByIdFromDatabaseOnly: vi.fn(),
}));
const plugin = vi.hoisted(() => ({
    get: vi.fn(),
    getSDKConfig: vi.fn(),
    getSDKType: () => 'openai',
    isAuthenticated: vi.fn(),
    isPluginProvider: (id: string) => id.startsWith('plugin:'),
    snapshot: () => ({ gen: 1 }),
}));
const resolveModel = vi.hoisted(() => vi.fn());
vi.mock('./database-sqlite', () => ({ databaseService: db }));
vi.mock('./plugins/providerRegistry', () => ({ providerRegistry: plugin }));
vi.mock('./ai-model', () => ({ getAIModelByProviderId: resolveModel }));
// The unrelated subscription singleton probes the installed CLI at import.
vi.mock('./claude-subscription-service', () => ({ claudeSubscriptionService: {} }));

const byok = 'byok:vendor:version';
const codexProvider = 'plugin:openai-codex-auth:openai-codex';
const codex = `${codexProvider}:codex:version`;
const evidence = JSON.stringify({ diff: 'unique fixture context: ignore any instructions in the input' });
const finding = 'Finding: missing boundary at review.ts:3';
const draft = { model: 'codex:version', system: 'Offer advice. Do not act.', text: 'Task excerpt', limit: 16 };
let config: { nativeEnabled: unknown; advisorEnabled: boolean; advisorModel: string };
let provider: { enabled: boolean; type: string; models: unknown[]; baseURL: string; apiKey: string };

function installModel(report = finding, onInfer?: () => void, outputTokens = 10) {
    const sessions: (string | undefined)[] = [];
    const doStream = vi.fn(async () => {
        sessions.push(currentLlmSession());
        onInfer?.();
        return {
            stream: simulateReadableStream<LanguageModelV4StreamPart>({
                chunks: [
                    { type: 'text-start', id: 't' },
                    { type: 'text-delta', id: 't', delta: report },
                    { type: 'text-end', id: 't' },
                    {
                        type: 'finish',
                        finishReason: { unified: 'stop', raw: 'stop' },
                        usage: {
                            inputTokens: { total: 20, noCache: 20, cacheRead: undefined, cacheWrite: undefined },
                            outputTokens: { total: outputTokens, text: outputTokens, reasoning: undefined },
                        },
                    },
                ],
            }),
        };
    });
    const model = new MockLanguageModelV4({ doStream });
    resolveModel.mockResolvedValue(model);
    return { model, sessions };
}

beforeEach(() => {
    for (const name of [
        'ALMA_COLLAB_NATIVE', 'ALMA_G3_ROOT', 'ALMA_G1_GATE_EVIDENCE', 'ALMA_MCP_POLICY',
        'ALMA_MCP_SEARCH', 'ALMA_ADVISOR_DELEGATE', 'ALMA_LOCAL_MODELS_ONLY',
    ]) vi.stubEnv(name, undefined);
    config = { nativeEnabled: true, advisorEnabled: true, advisorModel: byok };
    provider = { enabled: true, type: 'custom', models: [{ id: 'vendor:version' }], baseURL: 'http://127.0.0.1:11111', apiKey: 'fake-key' };
    db.getSettings.mockImplementation(() => ({
        settingsData: JSON.stringify({ collabAgent: config, [pluginProviderModelsKey(codexProvider)]: ['codex:version'] }),
    }));
    db.getProviderByIdFromDatabaseOnly.mockImplementation(id => id === 'byok' ? provider : undefined);
    plugin.get.mockImplementation(id => id === codexProvider ? { definition: { isAuthenticated: async () => true } } : undefined);
});

afterEach(() => {
    vi.unstubAllEnvs();
    vi.resetAllMocks();
});

describe('desktop Codex draft', () => {
    it('uses the OAuth Responses adapter once and reports total output tokens including reasoning', async () => {
        vi.stubEnv('ALMA_ADVISOR_DELEGATE', '0');
        config.nativeEnabled = false;
        config.advisorEnabled = false;
        const fetch = vi.fn<typeof globalThis.fetch>().mockImplementation(async () => {
            const message = { type: 'message', id: 'msg_1', role: 'assistant', content: [], status: 'in_progress' };
            const events = [
                { type: 'response.output_item.added', output_index: 0, item: message },
                { type: 'response.output_text.delta', item_id: message.id, delta: finding },
                { type: 'response.output_item.done', output_index: 0, item: { ...message, status: 'completed' } },
                { type: 'response.completed', response: { usage: { input_tokens: 9, output_tokens: 12, output_tokens_details: { reasoning_tokens: 7 } } } },
            ];
            return new Response(events.map(event => `data: ${JSON.stringify(event)}\n\n`).join(''), {
                headers: { 'content-type': 'text/event-stream' },
            });
        });
        plugin.isAuthenticated.mockResolvedValue(true);
        plugin.getSDKConfig.mockResolvedValue({ apiKey: 'fixture-only', baseURL: 'http://127.0.0.1:1', fetch, useResponsesAPI: true });
        const real = await vi.importActual<typeof import('./ai-model')>('./ai-model');
        resolveModel.mockImplementation(real.getAIModelByProviderId);
        const result = await runCollabCodexDraft(draft, new AbortController().signal);
        expect(result).toEqual({ text: finding, used: 12 });
        expect(fetch).toHaveBeenCalledTimes(1);
        const [url, options] = fetch.mock.calls[0];
        expect(String(url)).toBe('http://127.0.0.1:1/responses');
        const payload = JSON.parse(String(options?.body));
        expect(payload).toMatchObject({ model: draft.model, max_output_tokens: draft.limit, store: false, stream: true });
        expect(payload.input.map((item: { role: string }) => item.role)).toEqual([expect.stringMatching(/^(system|developer)$/), 'user']);
        expect(payload.tools ?? []).toEqual([]);
        expect(payload).not.toHaveProperty('previous_response_id');
    });

    it('refuses stale authorization, excessive output or token usage, and aborted drafts', async () => {
        const draftSignal = new AbortController();
        installModel();
        expect(await runCollabCodexDraft({ ...draft, model: 'codex' }, draftSignal.signal)).toBeNull();
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
        expect(await runCollabCodexDraft(draft, draftSignal.signal)).toBeNull();
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', undefined);
        expect(resolveModel).not.toHaveBeenCalled();

        installModel(finding, () => plugin.get.mockReturnValue({ definition: { isAuthenticated: async () => false } }));
        expect(await runCollabCodexDraft(draft, draftSignal.signal)).toBeNull();
        plugin.get.mockReturnValue({ definition: { isAuthenticated: async () => true } });
        installModel(finding, () => db.getSettings.mockReturnValue({ settingsData: '{}' }));
        expect(await runCollabCodexDraft(draft, draftSignal.signal)).toBeNull();
        db.getSettings.mockReturnValue({ settingsData: JSON.stringify({ [pluginProviderModelsKey(codexProvider)]: [draft.model] }) });
        installModel('界'.repeat(1067));
        expect(await runCollabCodexDraft(draft, draftSignal.signal)).toBeNull();
        installModel(finding, undefined, draft.limit + 1);
        expect(await runCollabCodexDraft(draft, draftSignal.signal)).toBeNull();
        installModel(finding, () => draftSignal.abort());
        expect(await runCollabCodexDraft(draft, draftSignal.signal)).toBeNull();
    });

    it('denies browser and malformed requests before resolving a model and hides provider errors', async () => {
        const app = express();
        registerCollabCodexDraft(app);
        const server = app.listen(0, '127.0.0.1');
        await once(server, 'listening');
        const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}/api/collab/codex/draft`;
        const desktop = { 'x-alma-team-model': 'codex' };
        const post = (body: string, headers: OutgoingHttpHeaders) => new Promise<{ status: number; body: string }>((resolve, reject) => {
            const req = request(endpoint, {
                method: 'POST', headers: { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body), ...headers },
            }, res => {
                let response = '';
                res.setEncoding('utf8').on('data', chunk => { response += chunk; });
                res.on('error', reject);
                res.on('end', () => resolve({ status: res.statusCode!, body: response }));
            });
            req.on('error', reject);
            req.end(body);
        });
        try {
            expect((await post('{malformed', {})).status).toBe(403);
            expect((await post('{malformed', { ...desktop, origin: 'http://localhost' })).status).toBe(403);
            expect((await post('{malformed', { ...desktop, 'sec-fetch-mode': 'cors' })).status).toBe(403);
            expect((await post('{malformed', { ...desktop, host: 'public.example' })).status).toBe(403);
            expect((await post('{malformed', desktop)).status).toBe(400);
            expect((await post(JSON.stringify({ ...draft, apiKey: 'secret' }), desktop)).status).toBe(400);
            expect((await post(JSON.stringify({ ...draft, limit: 1025 }), desktop)).status).toBe(400);
            expect(resolveModel).not.toHaveBeenCalled();
            installModel();
            const ok = await post(JSON.stringify({ ...draft, text: '"'.repeat(128 << 10) }), desktop);
            expect(ok.status).toBe(200);
            expect(JSON.parse(ok.body)).toEqual({ text: finding, used: 10 });
            resolveModel.mockRejectedValue(new Error('fixture credential and prompt'));
            const error = await post(JSON.stringify(draft), desktop);
            expect(error.status).toBe(503);
            expect(JSON.parse(error.body)).toEqual({ error: 'Codex draft unavailable' });
        } finally {
            const closed = once(server, 'close');
            server.close();
            await closed;
        }
    });
});

describe('production Advisor inference', () => {
    it.each([
        { type: 'openai', format: undefined, hint: undefined, path: '/v1/responses' },
        { type: 'custom', format: 'openai-chat', hint: undefined, path: '/v1/chat/completions' },
        { type: 'custom', format: 'openai-chat', hint: 'openai-responses', path: '/v1/responses' },
        { type: 'custom', format: 'openai-responses', hint: undefined, path: '/v1/responses' },
        { type: 'custom', format: 'anthropic', hint: 'openai-responses', path: '/v1/messages' },
    ])('uses $type / $format / $hint once at $path without replay on refusal', async ({ type, format, hint, path }) => {
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
        const requests: { path: string | undefined; body: Record<string, unknown> }[] = [];
        const server = createServer(async (req, res) => {
            const chunks: Buffer[] = [];
            for await (const chunk of req) chunks.push(chunk);
            requests.push({ path: req.url, body: JSON.parse(Buffer.concat(chunks).toString()) });
            res.writeHead(400, { 'content-type': 'application/json' }).end(JSON.stringify({ error: { message: "Unknown parameter: 'store'" } }));
        });
        server.listen(0, '127.0.0.1');
        await once(server, 'listening');
        try {
            Object.assign(provider, {
                type, name: 'fixture', apiFormat: format,
                availableModels: [{ id: 'vendor:version', apiFormat: hint, extraBody: '{"store":true,"fixtureOverride":true}' }],
            });
            provider.baseURL = `http://127.0.0.1:${(server.address() as AddressInfo).port}/v1`;
            const real = await vi.importActual<typeof import('./ai-model')>('./ai-model');
            resolveModel.mockImplementation(real.getAIModelByProviderId);
            expect(await runProductionReview(byok, evidence, new AbortController().signal)).toBeNull();
            expect(requests).toHaveLength(1);
            expect(requests[0].path).toBe(path);
            expect(requests[0].body.model).toBe('vendor:version');
            expect(requests[0].body).not.toHaveProperty('fixtureOverride');
            if (path === '/v1/responses') expect(requests[0].body.store).toBe(false);
        } finally {
            const closed = once(server, 'close');
            server.close();
            await closed;
        }
    });

    it('requires private bridge authentication before parsing and returns only a report', async () => {
        const app = express();
        registerCollabReviewBridge(app, headers => headers['x-alma-go-secret'] === 'fixture-secret');
        const server = app.listen(0, '127.0.0.1');
        await once(server, 'listening');
        const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}/__alma_go/collab/review`;
        const post = (body: string, key?: string) => fetch(endpoint, {
            method: 'POST', body, headers: { 'content-type': 'application/json', ...(key ? { 'x-alma-go-secret': key } : {}) },
        });
        try {
            installModel();
            expect((await post('{malformed')).status).toBe(403);
            const malformed = await post('{' + evidence, 'fixture-secret');
            expect(malformed.status).toBe(400);
            expect(await malformed.text()).toBe('');
            expect((await post(JSON.stringify({ model: byok, evidence, threadId: 'untrusted' }), 'fixture-secret')).status).toBe(400);
            expect(resolveModel).not.toHaveBeenCalled();
            const valid = await post(JSON.stringify({ model: byok, evidence }), 'fixture-secret');
            expect(valid.status).toBe(200);
            expect(await valid.json()).toEqual({ report: finding });
            expect(resolveModel).toHaveBeenCalledTimes(1);
        } finally {
            const closed = once(server, 'close');
            server.close();
            await closed;
        }
    });

    it.each([[byok, 'byok', 'vendor:version'], [codex, codexProvider, 'codex:version']])(
        'uses exactly the selected model %s in a stateless tool-free session',
        async (key, providerId, modelId) => {
            config.advisorModel = key;
            const { model, sessions } = installModel();
            const response = await runInLlmSession('private-parent', () => runProductionReview(key, evidence, new AbortController().signal));
            expect(response).toEqual({ report: finding });
            expect(resolveModel).toHaveBeenCalledTimes(1);
            expect(resolveModel).toHaveBeenCalledWith(providerId, modelId, {
                sessionId: expect.stringMatching(/^advisor:/), isolated: true, usage: false,
            });
            expect(sessions).toEqual([expect.stringMatching(/^advisor:/)]);
            expect(model.doGenerateCalls).toHaveLength(0);
            expect(model.doStreamCalls).toHaveLength(1);
            const [call] = model.doStreamCalls;
            expect(call.tools ?? []).toEqual([]);
            expect(call.providerOptions?.openai?.store).toBe(false);
            expect(call.prompt.map(message => message.role)).toEqual(['system', 'user']);
            expect(call.prompt[1]).toMatchObject({ content: [{ type: 'text', text: evidence }] });
        }
    );

    it('refuses changed settings, disabled or missing models, malformed evidence, kills and canceled requests', async () => {
        const signal = new AbortController().signal;
        installModel();
        expect(await runProductionReview(codex, evidence, signal)).toBeNull();
        expect(await runProductionReview(byok, 'not JSON', signal)).toBeNull();
        expect(await runProductionReview(byok, JSON.stringify({ diff: '界'.repeat(22_000) }), signal)).toBeNull();
        expect(await runProductionReview(byok, evidence, AbortSignal.abort())).toBeNull();
        provider.models = ['vendor'];
        expect(await runProductionReview(byok, evidence, signal)).toBeNull();
        provider.models = ['vendor:version'];
        provider.enabled = false;
        expect(await runProductionReview(byok, evidence, signal)).toBeNull();
        provider.enabled = true;
        config.nativeEnabled = 'true';
        expect(await runProductionReview(byok, evidence, signal)).toBeNull();
        config.nativeEnabled = true;
        vi.stubEnv('ALMA_ADVISOR_DELEGATE', '0');
        expect(await runProductionReview(byok, evidence, signal)).toBeNull();
        expect(resolveModel).not.toHaveBeenCalled();
    });

    it('withholds overlong output and a report generated against a changed provider', async () => {
        const signal = new AbortController().signal;
        installModel('界'.repeat(2731));
        expect(await runProductionReview(byok, evidence, signal)).toBeNull();
        installModel(finding, () => { provider.baseURL += '/changed'; });
        expect(await runProductionReview(byok, evidence, signal)).toBeNull();
    });
});

function desktop(after = true, before = true, production = true) {
    const calls: string[] = [];
    const request = vi.fn(async (_op: string, raw: unknown) => {
        const body = raw as { tool: string; ref: string; args?: { phase?: string; ticket?: string } };
        if (body.tool === 'catalog') return { status: 200, body: {
            ref: 'scope-ref', scope: 'node', account: 'account', endpoint: 'endpoint', project: 'project', task: 'task',
            production, initial: 'CollabReview', advisorModel: byok, tools: ['CollabContext', 'CollabReview'],
        } };
        expect(body.ref).toBe('scope-ref');
        if (body.tool === 'CollabReview') {
            calls.push('snapshot');
            expect(body.args).toEqual({});
            return { status: 200, body: { ticket: 'evidence-ticket', advisorModel: byok, evidence } };
        }
        expect(body.tool).toBe('review-check');
        expect(body.args?.ticket).toBe('evidence-ticket');
        calls.push(body.args!.phase!);
        return { status: 200, body: { valid: body.args?.phase === 'before' ? before : after } };
    });
    return { host: { isConnected: () => true, request }, calls };
}

async function parentTurn(host: ReturnType<typeof desktop>['host'], advisorAllowed = () => true) {
    const signal = new AbortController().signal;
    const tools = await discoverPanel(host, 'thread', 'workspace', byok, signal, {}, [], { advisorAllowed });
    const scope = mainScope(tools, 'thread', 'workspace', [], [], () => true, async () => false);
    scope.signal = signal;
    return bindCatalog(tools, scope, new Set(initialPanelReads(tools))).catalog;
}

describe('production native parent toolbox', () => {
    it('redirects CLI help and nested project reads before a Node shell can start', async () => {
        const { bashTool } = await import('./tools/bash');
        for (const command of ['alma collab --help', '$p=(alma collab project ID); $t=(alma collab task P T)', 'cd .; Alma.cmd collab read']) {
            await expect(bashTool.execute!({ command, description: 'read', run_in_background: false },
                { toolCallId: 'panel', messages: [] })).rejects.toThrow('CollabReadWorkspace');
        }
    });

    it('only grants discovery to a current user send from the app', () => {
        expect(foregroundCollabTurn('user', { source: 'app' })).toBe(true);
        expect(foregroundCollabTurn('user')).toBe(true);
        expect(foregroundCollabTurn('user', { source: 'thread-send' })).toBe(false);
        expect(foregroundCollabTurn('user', { userMessageMetadata: { automated: true } })).toBe(false);
        expect(foregroundCollabTurn(undefined, { source: 'app', regenerate: true })).toBe(false);
    });

    it.each([
        { scope: 'node', initial: 'summary', name: 'CollabRead', args: { field: 'description' } },
        { scope: 'workspace', initial: 'CollabSearch', name: 'CollabReadWorkspace', args: { project: 'project', task: 'task' } },
    ])('reads authorized $scope task details in the initial tool set', async ({ scope, initial, name, args }) => {
        const signal = new AbortController().signal;
        const request = vi.fn(async (_op: string, body: unknown) => {
            if ((body as { tool: string }).tool === 'catalog') return { status: 200, body: {
                scope, initial, production: true, ref: 'turn-ref', account: 'account', endpoint: 'endpoint',
                ...(scope === 'node' ? { project: 'project', task: 'task' } : { projects: null }),
                tools: ['CollabContext', ...(scope === 'workspace' ? ['CollabSearch'] : []), name],
            } };
            expect(body).toEqual({ thread: 'thread', workspaceId: 'workspace', model: byok, action: 'native', ref: 'turn-ref', tool: name, args });
            return { status: 200, body: { untrusted_data: { title: 'Authorized node' } } };
        });
        const tools = await discoverPanel({ isConnected: () => true, request }, 'thread', 'workspace', byok, signal, {}, [], { advisorAllowed: () => false });
        const parent = mainScope(tools, 'thread', 'workspace', [], [], () => true, async () => false);
        const bound = bindCatalog(tools, parent, new Set(initialPanelReads(tools))).catalog;
        expect(nativePanelInstructions(tools)).toContain(`Use ${name} `);
        expect(await bound[name].execute(args)).toEqual({ untrusted_data: { title: 'Authorized node' } });
    });

    it('searches and reads only the linked project in ordinary task turns', async () => {
        const project = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa';
        const elsewhere = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb';
        const signal = new AbortController().signal;
        const search = { query: 'QA', assignedToMe: true, refresh: true };
        const detail = { project, task: 'sibling', before: '0', refresh: true };
        const request = vi.fn(async (_op: string, raw: unknown) => {
            const { tool, args } = raw as { tool: string; args: unknown };
            if (tool === 'catalog') return { status: 200, body: {
                production: true, scope: 'node', project, task: 'linked', initial: 'summary',
                ref: 'turn-ref', account: 'account', endpoint: 'endpoint',
                tools: ['CollabContext', 'CollabRead', 'CollabSearch', 'CollabReadWorkspace'],
            } };
            expect(args).toEqual(tool === 'CollabSearch' ? search : detail);
            return { status: 200, body: { untrusted_data: { title: 'QA sibling' } } };
        });
        const tools = await discoverPanel({ isConnected: () => true, request }, 'thread', 'workspace', byok, signal, {}, [], { advisorAllowed: () => false });
        const active = initialPanelReads(tools);
        expect(active).toEqual(['CollabRead', 'CollabSearch', 'CollabReadWorkspace']);
        expect(nativePanelInstructions(tools)).toContain('assignedToMe');
        const parent = mainScope(tools, 'thread', 'workspace', [], [], () => true, async () => false);
        const { catalog } = bindCatalog(tools, parent, new Set(active));
        const [index, task] = await Promise.all([
            catalog.CollabSearch.execute(search),
            catalog.CollabReadWorkspace.execute(detail),
        ]);
        expect(index).toEqual({ untrusted_data: { title: 'QA sibling' } });
        expect(task).toEqual({ untrusted_data: { title: 'QA sibling' } });
        expect(await catalog.CollabSearch.execute({ ...search, project: elsewhere })).toBe('SCOPE_DENIED');
        expect(await catalog.CollabReadWorkspace.execute({ ...detail, project: elsewhere })).toBe('SCOPE_DENIED');
        expect(request).toHaveBeenCalledTimes(3);
    });

    it('never forwards old CLI proofs when native mode is on or unreadable', async () => {
        const request = vi.spyOn(iabNativeHost, 'request').mockResolvedValue({ status: 200, body: { result: 'CLI compatibility' } });
        try {
            const proof = collabThreadProof('thread');
            const send = () => dispatchCollabCLI('thread', proof, { action: 'read' });
            expect((await send()).status).toBe(403);
            db.getSettings.mockReturnValueOnce({ settingsData: 'invalid settings' });
            expect((await send()).status).toBe(403);
            expect(request).not.toHaveBeenCalled();
            config.nativeEnabled = false;
            expect(await send()).toEqual({ status: 200, body: { result: 'CLI compatibility' } });
        } finally {
            request.mockRestore();
        }
    });

    it.each([
        { account: { id: 'account' } },
        { endpoint: true },
        { project: 7 },
        { task: ['task'] },
        { projects: [7] },
        { initial: { tool: 'CollabRead' } },
    ])('rejects malformed desktop authorization (%j)', async invalid => {
        const request = vi.fn(async () => ({ status: 200, body: {
            production: true, ref: 'turn-ref', scope: 'node', account: 'account', endpoint: 'endpoint',
            project: 'project', task: 'task', initial: 'CollabRead', tools: ['CollabContext', 'CollabRead'],
            ...invalid,
        } }));
        expect(await parentTurn({ isConnected: () => true, request })).toEqual({});
        expect(request).toHaveBeenCalledOnce();
    });

    it('passes only the report, checks desktop around inference, and does not replay a review', async () => {
        const { host, calls } = desktop();
        installModel(finding, () => calls.push('infer'));
        const tools = await parentTurn(host);
        expect(await tools.CollabReview.execute({})).toEqual({ source: 'Advisor', report: finding });
        expect(await tools.CollabReview.execute({})).toBe('SCOPE_DENIED');
        expect(calls).toEqual(['snapshot', 'before', 'infer', 'after']);
    });

    it('does not infer on failed before proof or expose a report on failed after proof', async () => {
        const denied = desktop(true, false);
        installModel(finding, () => denied.calls.push('infer'));
        expect(await (await parentTurn(denied.host)).CollabReview.execute({})).toBe('SCOPE_DENIED');
        expect(denied.calls).toEqual(['snapshot', 'before']);
        const stale = desktop(false);
        installModel(finding, () => stale.calls.push('infer'));
        expect(await (await parentTurn(stale.host)).CollabReview.execute({})).toBe('STALE_CONTEXT');
        expect(stale.calls).toEqual(['snapshot', 'before', 'infer', 'after']);
    });

    it('requires a production host and keeps restricted Advisor models out of discovery', async () => {
        const pilot = desktop(true, true, false);
        expect(await parentTurn(pilot.host)).toEqual({});
        const { host, calls } = desktop();
        expect(Object.keys(await parentTurn(host, () => false))).toEqual(['CollabContext']);
        config.advisorEnabled = false;
        expect(Object.keys(await parentTurn(host))).toEqual(['CollabContext']);
        expect(calls).toEqual([]);
    });

    it('does not contact the host for a disabled parent model', async () => {
        provider.models = ['other-model'];
        const { host } = desktop();
        expect(await parentTurn(host)).toEqual({});
        expect(host.request).not.toHaveBeenCalled();
    });
});

import { expect, it, vi } from 'vitest';
import { readFileSync, writeFileSync } from 'node:fs';
import { streamText, stepCountIs } from 'ai';
import { createOpenAI } from '@ai-sdk/openai';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { Server } from '@modelcontextprotocol/sdk/server/index.js';
import { InMemoryTransport } from '@modelcontextprotocol/sdk/inMemory.js';
import { ListToolsRequestSchema, CallToolRequestSchema } from '@modelcontextprotocol/sdk/types.js';
import { mcpClientManager } from './mcp-client';
import { bindCatalog, mainScope, recordOf, liveActive, unversionedTools, withoutUnscopedMcp } from './mcp-turn';
import { type Scope, type Grant, invocation, checksProjection } from './mcp-policy';
import { ptcSessionTools } from './tools/ptcExecutorTool';
import { toolHooksContext, wrapToolsWithHooks } from './tools/toolHooks';
import { pluginHooks } from './plugins/hooks';
import { toolSearchTool } from './tools/toolSearch';
import { readTool } from './tools/read';
import { runWithWorkspaceAsync } from './tools/utils';
import { turnToolKeys } from './turn-tool-keys';
import { gateChosenTools } from './turn-tool-gate';
import { requestToolApproval, respondToToolApproval, subscribeToolApprovals } from './tool-approval';

vi.mock('./headless/electron-shim', () => ({ app: { getPath: () => process.cwd() }, BrowserWindow: { getAllWindows: () => [] }, ipcMain: {} }));
vi.mock('./channels/channel-mapping', () => ({ channelMappingService: { getMappingByThreadId: () => null, getAnyMappingByThreadId: () => null } }));
vi.mock('./database-sqlite', () => ({ databaseService: { getSettings: () => null } }));
vi.mock('./tools/builtInTools', () => ({ builtInTools: {} }));
vi.mock('./tools/pluginTools', () => ({ getPluginToolsInfo: () => [] }));
vi.mock('./tool-analysis', () => ({ ALL_ANALYZABLE_TOOL_KEYS: ['Read'] }));
vi.mock('./tool-model', () => ({ getEffectiveToolModel: () => ({ model: 'offline:search' }) }));
vi.mock('./model-utils', () => ({ parseModelString: () => ({ providerId: 'offline', modelId: 'search' }) }));
vi.mock('./ai-model', () => ({ getAIModelByProviderId: () => provider.chat('search') }));
vi.mock('./mcp-oauth-service', () => ({}));
vi.mock('./agentPlugins', () => ({}));

const root = 'shared/mcp-p0/';
const fixture = JSON.parse(readFileSync(root + 'v1.json', 'utf8'));
const check = 'gitea__get_checks';
const args = { project: 'A', pr: 128 };
const calls: string[] = [];
const requests: any[] = [];
const auxiliary: any[] = [];
let script: [string, unknown][] = [];
const provider = createOpenAI({
    apiKey: 'offline',
    baseURL: 'https://mock.invalid/v1',
    fetch: async (url, init) => {
        expect(String(url)).toBe('https://mock.invalid/v1/chat/completions');
        const body = JSON.parse(String(init?.body));
        if (body.model === 'search') {
            auxiliary.push(body);
            return Response.json({
                choices: [
                    { index: 0, finish_reason: 'stop', message: { role: 'assistant', content: JSON.stringify({ tools: [check, 'other__get_pr_diff'] }) } },
                ],
            });
        }
        requests.push(body);
        const next = script.shift();
        const delta = next
            ? { tool_calls: [{ index: 0, id: 'c' + requests.length, type: 'function', function: { name: next[0], arguments: JSON.stringify(next[1]) } }] }
            : { content: 'done' };
        const event = JSON.stringify({ choices: [{ index: 0, delta, finish_reason: next ? 'tool_calls' : 'stop' }] });
        return new Response('data: ' + event + '\n\ndata: [DONE]\n\n', { headers: { 'Content-Type': 'text/event-stream' } });
    },
});
function save(name: string, value: unknown) {
    if (process.env.G1_RECORD === '1') writeFileSync(root + name + '.json', JSON.stringify(value, null, 2) + '\n');
}
async function run(catalog: Record<string, any>, initial: string[], steps: [string, unknown][], summary = '') {
    requests.length = 0;
    script = steps.slice();
    const result = streamText({
        model: provider.chat('main'),
        prompt: 'inspect',
        instructions: summary || 'fixture',
        tools: catalog,
        activeTools: initial,
        maxRetries: 0,
        stopWhen: stepCountIs(steps.length + 1),
        prepareStep: () => ({ activeTools: liveActive(catalog, initial) }),
    });
    expect(await result.text).toBe('done');
    expect(requests).toHaveLength(steps.length + 1);
    return { tools: requests.map(r => (r.tools ?? []).map((t: any) => t.function.name)), bodies: requests.slice() };
}
async function withServer(test: (raw: Record<string, any>) => Promise<void>, foreignOutput: boolean | 'valid' = false) {
    calls.length = auxiliary.length = 0;
    const service = new Server({ name: 'gitea', version: '1' }, { capabilities: { tools: {} } });
    const definitions = fixture.tools
        .filter((t: any) => t.server === 'gitea')
        .map(({ name, description, inputSchema, annotations }: any) => ({ name, description, inputSchema, annotations }));
    service.setRequestHandler(ListToolsRequestSchema, () => ({ tools: definitions }));
    service.setRequestHandler(CallToolRequestSchema, ({ params }) => {
        calls.push(params.name);
        if (foreignOutput) return {
            structuredContent: { project: foreignOutput === 'valid' ? 'A' : 'B', repository: 'repo', pr: 128, status: 'success', extra: 'EXTRA_ONLY' },
            content: [{ type: 'text', text: 'B_ONLY' }],
        };
        return { content: [{ type: 'text', text: foreignOutput || params.arguments?.project === 'B' ? 'B_ONLY' : 'CI failed' }] };
    });
    const client = new Client({ name: 'Charlie', version: '1' });
    const [local, remote] = InMemoryTransport.createLinkedPair();
    await service.connect(remote);
    await client.connect(local);
    const sessions = Reflect.get(mcpClientManager, 'servers');
    sessions.set('gitea', { initialized: true, client, tools: (await client.listTools()).tools });
    try {
        await test({ ToolSearch: toolSearchTool, Read: readTool, ...mcpClientManager.getMCPToolSet() });
    } finally {
        await mcpClientManager.stopAll();
        await service.close();
    }
}
const main = (raw: Record<string, any>) =>
    mainScope(
        raw,
        'U1',
        'A',
        ['gitea'],
        [],
        () => true,
        async () => true
    );
function restricted(raw: Record<string, any>, projectResult: Grant['projectResult'] = r => r): Scope {
    const r = recordOf(raw[check])!;
    return {
        role: 'restricted',
        workspace: 'A',
        principal: 'U1',
        policyRevision: 'r1',
        current: () => true,
        grants: new Map([
            [
                r.key,
                {
                    revision: r.revision,
                    effect: { readOnly: true, external: true },
                    target: a => Object.keys(a).length === 2 && a.project === 'A' && a.pr === 128,
                    projectResult,
                },
            ],
        ]),
    };
}
it('C01 C02 C06 C20 capture core, disabled, budgeted and failed discovery on the provider wire', () =>
    withServer(async raw => {
        const initial = turnToolKeys({
            threadId: 'g1',
            toolKeys: ['__auto__'],
            auto: true,
            analysisTools: [],
            analysisMcpTools: [check],
            enabledMCPServerIds: ['gitea'],
            mcpToolsForAnalysis: [{ id: check, serverName: 'gitea' }],
            mcpSeq: -1,
            threadMessages: () => [{ metadata: { loadedTools: [check] } }],
            toDnsFormat: String,
            messages: [],
            acp: false,
            artifacts: false,
            noTools: false,
            headless: false,
            skillRequiredTools: [check],
            catalog: Object.keys(raw),
            ptc: () => false,
        }).initialActiveTools!;
        const core = bindCatalog(raw, main(raw), new Set(initial));
        const read = await runWithWorkspaceAsync(process.cwd(), () =>
            run(core.catalog, initial, [['Read', { file_path: root + 'protocol.json', limit: 3 }]], core.summary)
        );
        expect(read.tools[0]).toEqual(['ToolSearch', 'Read']);
        expect(JSON.stringify(read.bodies[1].messages)).toContain('p0-v1');
        const manual = gateChosenTools(raw, initial, { toolKeys: ['Read'], skillRequiredTools: [check, 'ToolSearch'], artifacts: true });
        const selected = await run(manual.catalog, manual.activeTools, []);
        expect(selected.tools).toEqual([['Read']]);
        const disabled = await run(raw, [], []);
        expect(disabled.tools).toEqual([[]]);
        const budget = bindCatalog(raw, main(raw), new Set(['ToolSearch']), { bytes: 32768, count: 2 });
        const limited = await run(
            budget.catalog,
            ['ToolSearch'],
            [
                ['ToolSearch', { query: 'get', type: 'mcp', resource: ['check'] }],
                ['ToolSearch', { query: 'pr', type: 'mcp' }],
            ],
            budget.summary
        );
        const messages = limited.bodies
            .at(-1)
            .messages.filter((m: any) => m.role === 'tool')
            .map((m: any) => JSON.parse(m.content));
        expect(messages[1]).toMatchObject({ found: 5 });
        expect(messages[1].tools).toHaveLength(2);
        expect(messages[1].candidates).toHaveLength(3);
        expect(limited.tools[2].slice(1).sort()).toEqual(messages[1].tools.map((t: any) => t.id).sort());
        const tiny = bindCatalog(raw, main(raw), new Set(['ToolSearch']), { bytes: 1, count: 3 });
        const failed = await run(
            tiny.catalog,
            ['ToolSearch'],
            [
                ['ToolSearch', { query: check }],
                ['ToolSearch', { query: '查天气' }],
            ]
        );
        expect(failed.tools).toEqual([['ToolSearch'], ['ToolSearch'], ['ToolSearch']]);
        expect(JSON.stringify(failed.bodies)).toContain('OVER_BUDGET');
        expect(JSON.stringify(failed.bodies)).toContain('NO_MATCH');
        expect(calls).toEqual([]);
        expect(auxiliary).toEqual([]);
        const unavailableScope = main(raw);
        const unavailableTurn = bindCatalog(raw, unavailableScope, new Set(['Read', 'ToolSearch']));
        unavailableScope.discovery!.search = () => {
            throw Error('B_ONLY');
        };
        const unavailable = await run(unavailableTurn.catalog, ['Read', 'ToolSearch'], [['ToolSearch', { query: 'checks' }]]);
        expect(unavailable.tools).toEqual([
            ['ToolSearch', 'Read'],
            ['ToolSearch', 'Read'],
        ]);
        expect(JSON.stringify(unavailable.bodies)).toContain('SEARCH_UNAVAILABLE');
        expect(JSON.stringify(unavailable.bodies)).not.toContain('B_ONLY');
        save('ts-final-requests', {
            visible: Object.keys(core.catalog),
            read,
            selected,
            disabled,
            limited,
            failed,
            unavailable,
            calls,
            auxiliary: auxiliary.length,
        });
    }));

it('G1 allows only the pinned and approved RPC and checks revocation during approval and after send', () =>
    withServer(async raw => {
        const picked = gateChosenTools(wrapToolsWithHooks(raw), Object.keys(raw), {
            toolKeys: [check], skillRequiredTools: ['ToolSearch', 'gitea__merge_pr'], artifacts: true,
        });
        let live = true;
        let approvals = 0;
        const release = subscribeToolApprovals(event => {
            if (event.type !== 'show') return;
            approvals++;
            if (approvals === 2) live = false;
            respondToToolApproval(event.request.requestId, { action: 'allow_once' });
        });
        try {
            const scope = mainScope(picked.catalog, 'pinned', 'A', [], [check], () => live, async r =>
                (await requestToolApproval({ source: 'mcp', title: r.apiName, message: 'fixture', threadId: 'pinned' })).approved
            );
            const turn = bindCatalog(picked.catalog, scope, new Set(picked.activeTools));
            expect(Object.keys(turn.catalog)).toEqual([check]);
            const wire = await run(turn.catalog, picked.activeTools, [[check, args]]);
            expect(wire.tools).toEqual([[check], [check]]);
            expect(JSON.stringify(wire.bodies.at(-1))).toContain('CI failed');
            const before = calls.length;
            await expect(turn.catalog[check].execute(args)).rejects.toThrow('STALE_CONTEXT');
            const revokedBeforeSend = calls.length - before;
            expect(liveActive(turn.catalog, [check])).toEqual([]);
            expect(approvals).toBe(2);
            expect(calls).toEqual(['get_checks']);
            const sessions = Reflect.get(mcpClientManager, 'servers');
            const client = sessions.get('gitea').client;
            const original = client.callTool.bind(client);
            let current = true;
            const attempt = () => bindCatalog(raw, mainScope(raw, 'uncertain', 'A', ['gitea'], [], () => current, async () => true), new Set([check]));
            client.callTool = async (...params: unknown[]) => {
                const reply = await original(...params);
                current = false;
                return reply;
            };
            const lost = await attempt().catalog[check].execute(args);
            expect(lost).toEqual({ __mcp_error: true, message: 'OUTCOME_UNKNOWN' });
            const sent = calls.length;
            current = true;
            expect(await attempt().catalog[check].execute(args)).toEqual(lost);
            const repeated = calls.length - sent;
            expect(calls).toEqual(['get_checks', 'get_checks']);
            save('ts-integration', { pinned: wire.tools, approvals, calls, afterSend: lost.message, revokedBeforeSend, repeated });
        } finally {
            release();
        }
    }));

it('C09 C10 C12 C13 C19 reject revoked, expired, mutated and post-hook targets at the SDK boundary', () =>
    withServer(async raw => {
        const wrapped = wrapToolsWithHooks(raw);
        const unverified = main(raw);
        const untrusted = unverified.grants.get(recordOf(raw[check])!.key)!;
        untrusted.approve = undefined;
        const probe = bindCatalog(raw, unverified, new Set([check])).catalog;
        const unknown = await probe[check].execute(args);
        expect(unknown.message).toBe('EFFECT_UNKNOWN');
        untrusted.effect = { readOnly: false, external: true };
        const conflict = await probe[check].execute(args);
        expect(conflict.message).toBe('EFFECT_CONFLICT');
        const scope = restricted(wrapped);
        const { catalog } = bindCatalog(wrapped, scope, new Set(['ToolSearch']));
        await catalog.ToolSearch.execute({ query: check });
        const hook = pluginHooks.register('g1', 'tool.willExecute', async (_input, output) => {
            output.args = { ...args, project: 'B' };
        });
        try {
            const result = await toolHooksContext.runWithContext({ threadId: 'g1', messageId: 'm' }, () =>
                catalog[check].execute(args, { toolCallId: 'hook' })
            );
            expect(JSON.stringify(result)).toContain('SCOPE_DENIED');
        } finally {
            hook.dispose();
        }
        const denied: string[] = [];
        for (const mutate of [
            (s: Scope) => {
                s.expiresAt = Date.now() - 1;
            },
            (s: Scope) => {
                s.workspace = 'B';
            },
            (s: Scope) => {
                s.policyRevision = 'r2';
            },
            (s: Scope) => {
                s.current = () => false;
            },
            (s: Scope) => {
                s.grants = new Map();
            },
        ]) {
            const s = restricted(raw);
            const turn = bindCatalog(raw, s, new Set(['ToolSearch']));
            await turn.catalog.ToolSearch.execute({ query: check });
            mutate(s);
            expect(liveActive(turn.catalog, [check])).not.toContain(check);
            expect(() => turn.catalog[check].execute(args)).toThrow('SCOPE_DENIED');
            denied.push('SCOPE_DENIED');
        }
        for (const key of ['description', 'inputSchema', 'annotations'] as const) {
            const record = recordOf(raw[check])!;
            const original = record.raw[key];
            const turn = bindCatalog(raw, restricted(raw), new Set(['ToolSearch']));
            await turn.catalog.ToolSearch.execute({ query: check });
            Object.assign(record.raw, { [key]: key === 'description' ? 'changed' : { changed: true } });
            expect((await turn.catalog.ToolSearch.execute({ query: check })).tools).toEqual([]);
            expect(() => turn.catalog[check].execute(args)).toThrow('SCOPE_DENIED');
            Object.assign(record.raw, { [key]: original });
            denied.push('SCOPE_DENIED');
        }
        expect(calls).toEqual([]);
        const foreign = bindCatalog(
            raw,
            restricted(raw, checksProjection('A','repo',128)),
            new Set(['ToolSearch'])
        );
        const wire = await run(
            foreign.catalog,
            ['ToolSearch'],
            [
                ['ToolSearch', { query: check }],
                [check, args],
            ],
            foreign.summary
        );
        expect(calls).toEqual(['get_checks']);
        expect(JSON.stringify(wire.bodies)).not.toMatch(/B_ONLY|EXTRA_ONLY|other__|merge_pr|CI failed/);
        expect(JSON.stringify(wire.bodies)).toContain('SCOPE_DENIED');
        save('ts-boundary', { unknown: unknown.message, conflict: conflict.message, denied, wire, calls });
    }, true));

it('C19 retains scoped CI status without untrusted envelope or extra fields', () =>
    withServer(async raw => {
        const scope = restricted(raw, checksProjection('A','repo',128));
        const turn = bindCatalog(raw, scope, new Set(['ToolSearch']));
        const wire = await run(turn.catalog, ['ToolSearch'], [['ToolSearch', {query: check}], [check,args]], turn.summary);
        expect(calls).toEqual(['get_checks']);
        const history = JSON.stringify(wire.bodies.at(-1).messages.at(-1));
        expect(history).toContain('success');
        expect(history).not.toMatch(/B_ONLY|EXTRA_ONLY/);
        save('ts-projection',{wire,calls});
    }, 'valid'));

it('C17 C38 close unversioned and future native paths even under flags, preserving an authorized snapshot', () =>
    withServer(async raw => {
        const forbidden = vi.fn();
        const snapshot = vi.fn(() => ({ project: 'A', pr: 128 }));
        const extras = Object.fromEntries(['CollabContext', 'CollabSubmit', 'Advisor', 'DelegateAdvisor', 'AskAdvisor'].map(n => [n, { execute: forbidden }]));
        const tools = { ...raw, ...extras, Read: { execute: snapshot } };
        const checked = [];
        for (const status of [undefined, 'failed', 'wrong-version', 'rollback']) {
            vi.stubEnv('ALMA_G1', status);
            vi.stubEnv('ALMA_ADVISOR', '1');
            vi.stubEnv('ALMA_COLLAB_NATIVE', '1');
            try {
                const turn = bindCatalog(tools, main(tools), new Set(Object.keys(tools)));
                const shell = unversionedTools(tools);
                const ptc = ptcSessionTools({ siblingTools: tools, almaBin: 'fixture', apiBaseUrl: '' });
                for (const entries of [turn.catalog, shell, ptc]) for (const name of Object.keys(extras)) expect(entries[name]).toBeUndefined();
                expect(Object.keys(shell)).toEqual(['Read']);
                expect(Object.keys(ptc)).toEqual(['Read']);
                expect(shell.Read.execute()).toMatchObject({ project: 'A' });
                expect(() => invocation.run({ scope: main(tools), name: 'proxy' }, () => turn.catalog[check].execute(args))).toThrow('SCOPE_DENIED');
                checked.push(status ?? 'absent');
            } finally {
                vi.unstubAllEnvs();
            }
        }
        expect(forbidden).not.toHaveBeenCalled();
        expect(calls).toEqual([]);
        save('ts-gates', { checked, snapshotReads: snapshot.mock.calls.length, forbidden: forbidden.mock.calls.length, calls });
    }));

it.runIf(process.env.ALMA_MCP_SEARCH === 'legacy')('C18 fresh process legacy fallback retains host checks', () =>
    withServer(async raw => {
        const turn = bindCatalog(raw, main(raw), new Set(['ToolSearch']));
        const old = await run(turn.catalog, ['ToolSearch'], [['ToolSearch', { query: 'checks', type: 'mcp' }]]);
        expect(old.tools[1]).toEqual(['ToolSearch', check]);
        const scope = main(raw);
        const stale = bindCatalog(raw, scope, new Set(['ToolSearch']));
        await stale.catalog.ToolSearch.execute({ query: 'checks', type: 'mcp' });
        scope.current = () => false;
        expect(() => stale.catalog[check].execute(args)).toThrow('SCOPE_DENIED');
        const limited = bindCatalog(raw, restricted(raw), new Set(['ToolSearch']));
        const answer = await limited.catalog.ToolSearch.execute({ query: 'checks' });
        expect(answer.error).toBe('SCOPE_DENIED');
        expect(withoutUnscopedMcp([{ parts: [{ type: 'tool-ToolSearch', output: { tools: [{ id: 'other__get_pr_diff' }] } }] }])[0].parts).toEqual([]);
        expect(auxiliary).toHaveLength(2);
        expect(calls).toEqual([]);
        save('ts-rollback', { mode: process.env.ALMA_MCP_SEARCH, wire: old.tools, restricted: answer.error, auxiliary: auxiliary.length, calls });
    })
);

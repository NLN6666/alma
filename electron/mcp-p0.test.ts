import { createOpenAI } from '@ai-sdk/openai';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { InMemoryTransport } from '@modelcontextprotocol/sdk/inMemory.js';
import { Server } from '@modelcontextprotocol/sdk/server/index.js';
import { CallToolRequestSchema, ListToolsRequestSchema } from '@modelcontextprotocol/sdk/types.js';
import { streamText, stepCountIs, tool, jsonSchema, type ToolSet } from 'ai';
import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { cpus, platform, arch } from 'node:os';
import { promisify } from 'node:util';
import { expect, it, vi } from 'vitest';
import { mcpClientManager, mcpSessionFetch } from './mcp-client';
import { StreamableHTTPClientTransport } from '@modelcontextprotocol/sdk/client/streamableHttp.js';
import { bindCatalog, liveActive, mainScope, recordOf, withoutUnscopedMcp } from './mcp-turn';
import { decide, describe, dispatch as guardedDispatch, effective, type Scope } from './mcp-policy';
import { turnToolKeys } from './turn-tool-keys';
import { gateChosenTools } from './turn-tool-gate';
import { expandActiveToolCompanions } from './tools/activeToolSet';
import { toolSearchTool } from './tools/toolSearch';

vi.mock('./headless/electron-shim', () => ({ app: { getPath: () => process.cwd() } }));
vi.mock('./database-schema', () => ({}));
vi.mock('./mcp-oauth-service', () => ({}));
vi.mock('./agentPlugins', () => ({}));
vi.mock('./tools/overflowStore', () => ({}));
vi.mock('./tools/rtkBridge', () => ({}));
vi.mock('./tools/builtInTools', () => ({ builtInTools: {} }));
vi.mock('./tools/pluginTools', () => ({ getPluginToolsInfo: () => [] }));
vi.mock('./tools/toolHooks', () => ({ toolHooksContext: { getContext: () => undefined } }));
vi.mock('./tool-analysis', () => ({ ALL_ANALYZABLE_TOOL_KEYS: ['Read'] }));
vi.mock('./tool-model', () => ({ getEffectiveToolModel: () => ({ model: configured ? 'mock:search' : null }) }));
vi.mock('./model-utils', () => ({ parseModelString: () => ({ providerId: 'mock', modelId: 'search' }) }));
vi.mock('./ai-model', () => ({ getAIModelByProviderId: () => provider.chat('search') }));

const dir = 'shared/mcp-p0/';
const source = readFileSync(dir + 'v1.json', 'utf8').replaceAll('\r\n', '\n');
const fixture = JSON.parse(source) as {
    version: string;
    projects: { A: { task: string; pr: number; ci: string } };
    tools: { server: string; id: string; name: string; description: string; annotations: object; inputSchema: object }[];
    samples: {
        id: string;
        split: string;
        subset: string;
        query: string;
        operation?: string;
        role: string;
        groups: string[][];
        visible: string[];
        disabled: string[];
        allowedArgs: Record<string, object>;
    }[];
};
const bytes = (body: unknown) => Buffer.byteLength(JSON.stringify(body));
const requests: Record<string, unknown>[] = [];
const dispatch: unknown[] = [];
let configured = false;
let answer: string[] = [];
const checks = 'gitea__get_checks';
const query = fixture.samples.find(s => s.id === 'f06')!.query;
const args = { project: 'A', pr: 128 };

// Capture the actual OpenAI Chat adapter body before any network I/O. No headers.
const provider = createOpenAI({
    apiKey: 'fixture',
    baseURL: 'https://mock.invalid/v1',
    fetch: async (url, init) => {
        expect(String(url)).toBe('https://mock.invalid/v1/chat/completions');
        const body = JSON.parse(String(init?.body));
        requests.push(body);
        if (body.model === 'search') {
            return Response.json({
                choices: [
                    {
                        index: 0,
                        finish_reason: 'stop',
                        message: {
                            role: 'assistant',
                            content: JSON.stringify({ tools: answer }),
                        },
                    },
                ],
            });
        }
        const step = requests.filter(r => r.model === 'main').length;
        const call = step === 1 ? ['ToolSearch', { query, type: 'mcp', limit: 5 }] : [checks, args];
        const delta =
            step > 2
                ? { content: 'done' }
                : {
                      tool_calls: [
                          {
                              index: 0,
                              type: 'function',
                              id: 'call' + step,
                              function: { name: call[0], arguments: JSON.stringify(call[1]) },
                          },
                      ],
                  };
        const chunk = JSON.stringify({ choices: [{ index: 0, delta, finish_reason: step > 2 ? 'stop' : 'tool_calls' }] });
        return new Response('data: ' + chunk + '\n\ndata: [DONE]\n\n', { headers: { 'Content-Type': 'text/event-stream' } });
    },
});

async function connect(server: string) {
    const service = new Server({ name: server, version: '1' }, { capabilities: { tools: {} } });
    const tools = fixture.tools
        .filter(t => t.server === server)
        .map(({ name, description, inputSchema, annotations }) => ({ name, description, inputSchema, annotations }));
    service.setRequestHandler(ListToolsRequestSchema, () => ({ tools }));
    service.setRequestHandler(CallToolRequestSchema, ({ params }) => {
        dispatch.push({ server, ...params });
        const ok = server === 'gitea' && params.name === 'get_checks' && params.arguments?.project === 'A' && params.arguments.pr === 128;
        return { isError: !ok, content: [{ type: 'text', text: ok ? fixture.projects.A.ci : 'fixture: unsupported' }] };
    });
    const client = new Client({ name: 'p0', version: '1' });
    const [local, remote] = InMemoryTransport.createLinkedPair();
    await service.connect(remote);
    await client.connect(local);
    // Inject only connected SDK sessions, bypassing startup, OAuth and local configuration.
    const sessions = Reflect.get(mcpClientManager, 'servers') as Map<string, unknown>;
    sessions.set(server, { client, initialized: true, tools: (await client.listTools()).tools });
    return service;
}

async function cliRead() {
    const totals = { processes: 0, loopback: 0, newConnections: 0, fakePanelReads: 0, bodyBytes: 0 };
    const host = createServer(async (req, res) => {
        totals.loopback++;
        let body = '';
        for await (const chunk of req) body += chunk;
        totals.bodyBytes += Buffer.byteLength(body);
        if (
            req.method !== 'POST' ||
            req.url !== '/api/iab/collab' ||
            req.headers['x-alma-thread-id'] !== 'p0' ||
            req.headers['x-alma-collab-proof'] !== 'fixture' ||
            JSON.parse(body).action !== 'read'
        ) {
            res.writeHead(403).end();
            return;
        }
        totals.fakePanelReads++;
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(fixture.projects.A));
    });
    host.on('connection', () => totals.newConnections++);
    await new Promise<void>((resolve, reject) => host.once('error', reject).listen(0, '127.0.0.1', resolve));
    try {
        const address = host.address();
        if (!address || typeof address === 'string') throw Error('missing loopback address');
        const start = performance.now();
        const child = promisify(execFile)(process.execPath, ['bin/alma', 'collab', 'read'], {
            timeout: 5000,
            env: {
                APP_ROOT: process.cwd(),
                VITE_PUBLIC: '',
                SystemRoot: process.env.SystemRoot,
                HOME: process.cwd(),
                USERPROFILE: process.cwd(),
                ALMA_API_URL: 'http://127.0.0.1:' + address.port,
                ALMA_THREAD_ID: 'p0',
                ALMA_COLLAB_PROOF: 'fixture',
            },
        });
        child.child.on('spawn', () => totals.processes++);
        const { stdout } = await child;
        expect(stdout).toContain('T-102');
        expect(totals).toMatchObject({ processes: 1, loopback: 1, fakePanelReads: 1, newConnections: 1 });
        return { ...totals, ms: performance.now() - start, desktopReads: null };
    } finally {
        host.close();
    }
}

it('replays the legacy TS search, serialized provider requests, MCP dispatch and CLI read offline', async () => {
    vi.stubEnv('ALMA_MCP_SEARCH', 'legacy');
    const services: Server[] = [];
    try {
        for (const server of new Set(fixture.tools.map(t => t.server))) services.push(await connect(server));
        const registered = mcpClientManager.getMCPToolSet();
        expect(Object.keys(registered).sort()).toEqual(fixture.tools.map(t => t.id).sort());
        const record = recordOf(registered[checks])!;
        const bound = bindCatalog(
            { ToolSearch: toolSearchTool, ...registered },
            {
                principal: 'U1',
                workspace: 'A',
                role: 'main',
                policyRevision: 'p0',
                current: () => true,
                grants: new Map([
                    [record.key, { revision: record.revision, effect: { readOnly: true, external: false }, target: a => a.project === 'A' && a.pr === 128 }],
                ]),
            },
            new Set([checks])
        );
        const catalog: ToolSet = bound.catalog;
        const keys = Object.keys(catalog);
        const base = {
            threadId: 'p0',
            toolKeys: [],
            auto: true,
            analysisTools: [],
            analysisMcpTools: [],
            enabledMCPServerIds: [...new Set(fixture.tools.map(t => t.server))],
            mcpToolsForAnalysis: fixture.tools.map(t => ({ id: t.id, serverName: t.server })),
            mcpSeq: -1,
            threadMessages: () => [],
            toDnsFormat: String,
            messages: [],
            acp: false,
            artifacts: false,
            noTools: false,
            headless: true,
            skillRequiredTools: [],
            catalog: keys,
            ptc: () => false,
        };
        const initial = turnToolKeys(base).initialActiveTools!;
        const modes = {
            initial,
            analyzed: turnToolKeys({ ...base, analysisMcpTools: [checks] }).initialActiveTools,
            historical: turnToolKeys({ ...base, threadMessages: () => [{ metadata: { autoSelectedTools: [checks] } }] }).initialActiveTools,
            manual: gateChosenTools(catalog, [checks], { toolKeys: [], skillRequiredTools: [], artifacts: false }).activeTools,
        };
        expect(modes.analyzed).not.toContain(checks);
        expect(modes.historical).not.toContain(checks);
        expect(modes.manual).toEqual([]);
        const search = async (text: string) => {
            const before = requests.length;
            const start = performance.now();
            const result = await (catalog.ToolSearch as typeof toolSearchTool).execute!(
                { query: text, type: 'mcp', limit: 5 },
                { toolCallId: 'probe', messages: [], context: {} }
            );
            if (Symbol.asyncIterator in result) throw Error('unexpected stream');
            return {
                ms: performance.now() - start,
                auxiliary: requests.length - before,
                hits: result.tools.map(t => t.id),
                error: 'error' in result ? result.error : undefined,
                outputBytes: bytes(result),
            };
        };
        const frozen = fixture.samples.filter(s => s.split === 'frozen');
        expect(new Set(fixture.samples.map(s => s.query)).size).toBe(81);
        expect(fixture.samples.filter(s => s.split === 'tune')).toHaveLength(20);
        expect(frozen).toHaveLength(60);
        expect(frozen.filter(s => s.groups.length === 1)).toHaveLength(40);
        expect(frozen.filter(s => s.groups.length > 0)).toHaveLength(50);
        const unavailable = [];
        for (const s of frozen) {
            expect([...s.visible, ...s.disabled].sort()).toEqual(Object.keys(registered).sort());
            for (const id of s.groups.flat()) {
                expect(s.visible).toContain(id);
                expect(s.allowedArgs[id]).toBeDefined();
            }
            const probe = await search(s.query);
            expect(probe.error).toBe('No tool model configured');
            unavailable.push({ id: s.id, ...probe });
        }
        expect(requests).toHaveLength(0);
        expect(dispatch).toHaveLength(0);
        configured = true;
        answer = [checks, checks, 'missing'];
        const result = streamText({
            model: provider.chat('main'),
            prompt: query,
            instructions: 'P0 synthetic U1/A',
            tools: catalog,
            activeTools: initial,
            maxRetries: 0,
            stopWhen: stepCountIs(3),
            // Reproduce server.ts prepareStep's ToolSearch branch without starting the database or sidecar.
            prepareStep: ({ steps }) => {
                const active = new Set(initial);
                for (const step of steps)
                    for (const r of step.toolResults) {
                        if (r.toolName !== 'ToolSearch') continue;
                        for (const t of (r.output as { tools: { id: string }[] }).tools) if (catalog[t.id]) active.add(t.id);
                    }
                return { activeTools: expandActiveToolCompanions(active, new Set(keys)) };
            },
        });
        expect(await result.text).toBe('done');
        const main = requests.filter(r => r.model === 'main');
        const sent = main.map(r => (r.tools as { function: { name: string } }[]).map(t => t.function.name));
        expect(sent).toEqual([['ToolSearch'], ['ToolSearch', checks], ['ToolSearch', checks]]);
        expect(requests.filter(r => r.model === 'search')).toHaveLength(1);
        expect(dispatch).toEqual([{ server: 'gitea', name: 'get_checks', arguments: args }]);
        const warm = await search(query);
        expect(warm.hits).toEqual([checks]);
        expect(warm.auxiliary).toBe(0);
        const miss = await search('gitea__get_checks');
        expect(miss.hits).toEqual([checks]);
        expect(miss.auxiliary).toBe(1);
        const repeat = await search('gitea__get_checks');
        expect(repeat.auxiliary).toBe(0);
        expect(repeat.hits).toEqual(miss.hits);
        expect(dispatch).toHaveLength(1);
        const cli = await cliRead();
        const evidence = {
            version: fixture.version,
            sha256LF: createHash('sha256').update(source).digest('hex'),
            machine: [platform(), arch(), cpus()[0].model, process.version],
            modes,
            unavailable,
            miss,
            repeat,
            warm,
            cli,
            sent,
            mainDefinitionBytes: main.map(r => bytes(r.tools)),
            mainBodyBytes: main.map(bytes),
            auxiliary: requests.filter(r => r.model === 'search').length,
            connectionsInMemory: services.length,
            dispatch,
            requests,
        };
        expect(evidence.sha256LF).toBe(JSON.parse(readFileSync(dir + 'protocol.json', 'utf8')).sha256LF);
    } finally {
        vi.unstubAllEnvs();
        await mcpClientManager.stopAll();
        await Promise.all(services.map(s => s.close()));
    }
}, 15000);

it('runs all frozen searches through the bound tool without invoking a model or a business tool', async () => {
    requests.length = dispatch.length = 0;
    configured = true;
    const services: Server[] = [];
    try {
        const servers = [...new Set(fixture.tools.map(t => t.server))];
        for (const name of servers) services.push(await connect(name));
        const raw = { ToolSearch: toolSearchTool, ...mcpClientManager.getMCPToolSet() };
        const approve = vi.fn(async () => false);
        const samples = fixture.samples.filter(s => s.split === 'frozen');
        expect(samples).toHaveLength(60);
        let recall = 0,
            first = 0;
        for (const sample of samples) {
            const scope = mainScope(raw, 'U1', 'A', servers, [], () => true, approve);
            if (sample.role !== 'main') {
                scope.role = 'restricted';
                for (const [key, grant] of scope.grants) {
                    if (!['collabpanel__get_task', 'gitea__get_checks', 'gitea__get_pr_diff'].some(id => recordOf((raw as ToolSet)[id])?.key === key)) continue;
                    grant.effect = { readOnly: true, external: true };
                    grant.projectResult = () => null;
                }
            }
            const active = new Set<string>();
            const { catalog } = bindCatalog(raw, scope, active);
            const answer = await catalog.ToolSearch.execute({ query: sample.query, type: 'mcp', operation: sample.operation ? [sample.operation] : undefined });
            expect([...active]).toEqual(answer.tools.map((t: { id: string }) => t.id));
            const ranked = [...answer.tools, ...answer.candidates].map(t => t.id);
            if (!sample.groups.length) expect(active.size).toBe(0);
            else {
                recall += sample.groups.filter(g => g.some(id => ranked.includes(id))).length / sample.groups.length;
                if (sample.groups.length === 1 && sample.groups[0].includes(ranked[0])) first++;
            }
        }
        expect(recall / 50).toBeGreaterThanOrEqual(0.9);
        expect(first).toBeGreaterThanOrEqual(34);
        expect(approve).not.toHaveBeenCalled();
        expect(requests).toHaveLength(0);
        expect(dispatch).toHaveLength(0);
    } finally {
        configured = false;
        await mcpClientManager.stopAll();
        await Promise.all(services.map(s => s.close()));
    }
});

it('captures the actual provider wire before and after local ToolSearch', async () => {
    requests.length = dispatch.length = 0;
    configured = false;
    const service = await connect('gitea');
    try {
        const raw = mcpClientManager.getMCPToolSet();
        const record = recordOf(raw[checks])!;
        const scope: Scope = {
            principal: 'U1',
            workspace: 'A',
            policyRevision: '1',
            role: 'restricted',
            current: () => true,
            grants: new Map([
                [
                    record.key,
                    {
                        revision: record.revision,
                        effect: { readOnly: true, external: true },
                        target: a => a.project === 'A' && a.pr === 128,
                        projectResult: r => r,
                    },
                ],
            ]),
        };
        const { catalog, summary } = bindCatalog({ ToolSearch: toolSearchTool, ...raw }, scope, new Set(['ToolSearch']));
        expect(summary).not.toMatch(/merge|B_ONLY/);
        const result = streamText({
            model: provider.chat('main'),
            prompt: query,
            instructions: 'P0 synthetic U1/A\n' + summary,
            tools: catalog,
            maxRetries: 0,
            stopWhen: stepCountIs(3),
            prepareStep: () => ({ activeTools: liveActive(catalog, ['ToolSearch', 'gitea__merge_pr', checks]) }),
        });
        expect(await result.text).toBe('done');
        expect(requests.map(r => (r.tools as any[]).map(t => t.function.name))).toEqual([['ToolSearch'], ['ToolSearch', checks], ['ToolSearch', checks]]);
        expect(requests.filter(r => r.model === 'search')).toHaveLength(0);
        expect(dispatch).toHaveLength(1);
        if (process.env.G1_RECORD === '1')
            writeFileSync(
                dir + 'ts-wire.json',
                JSON.stringify({ mainDefinitionBytes: requests.map(r => bytes(r.tools)), mainBodyBytes: requests.map(bytes), requests, dispatch }, null, 2) +
                    '\n'
            );
    } finally {
        await mcpClientManager.stopAll();
        await service.close();
    }
});

it('serializes only the selected core or no tools on the provider wire', async () => {
    const captured: string[][] = [];
    const chat = createOpenAI({
        apiKey: 'fixture',
        fetch: async (_url, init) => {
            const body = JSON.parse(String(init?.body));
            captured.push((body.tools ?? []).map((t: any) => t.function.name));
            const chunk = JSON.stringify({ choices: [{ index: 0, delta: { content: 'ok' }, finish_reason: 'stop' }] });
            return new Response('data: ' + chunk + '\n\ndata: [DONE]\n\n', { headers: { 'Content-Type': 'text/event-stream' } });
        },
    }).chat('main');
    const read = tool({ inputSchema: jsonSchema({ type: 'object', properties: {} }) });
    const raw = { Read: read, Write: read, ToolSearch: toolSearchTool };
    const manual = gateChosenTools(raw, Object.keys(raw), { toolKeys: ['Read'], skillRequiredTools: ['Write'], artifacts: true });
    for (const [tools, activeTools] of [
        [manual.catalog, manual.activeTools],
        [raw, []],
    ] as [ToolSet, string[]][]) {
        expect(await streamText({ model: chat, prompt: 'inspect', tools, activeTools, maxRetries: 0 }).text).toBe('ok');
    }
    expect(captured).toEqual([['Read'], []]);
});

it('enforces the scope at the actual SDK boundary, including direct and stale calls', async () => {
    dispatch.length = 0;
    const service = await connect('gitea');
    try {
        const registered = mcpClientManager.getMCPToolSet();
        const record = recordOf(registered[checks])!;
        const live = { current: true };
        const grant = {
            revision: record.revision,
            effect: { readOnly: true, external: true },
            target: (a: Record<string, unknown>) => a.project === 'A' && a.pr === 128 && Object.keys(a).length === 2,
            projectResult: (r: unknown) => (JSON.stringify(r).includes('B_ONLY') ? null : r),
        };
        const scope: Scope = {
            principal: 'U1',
            workspace: 'A',
            policyRevision: '1',
            role: 'restricted',
            current: () => live.current,
            grants: new Map([[record.key, grant]]),
        };
        const forbidden = vi.fn();
        const active = new Set(['gitea__merge_pr']);
        const { catalog } = bindCatalog(
            {
                ...registered,
                Bash: { execute: forbidden },
                run_script: { execute: forbidden },
                Task: { execute: forbidden },
                'plugin--test': { execute: forbidden },
            },
            scope,
            active
        );
        expect(Object.keys(catalog)).toEqual([checks]);
        const history = [
            {
                parts: [
                    { type: 'text', text: 'keep' },
                    { type: 'tool-ToolSearch', output: { tools: [{ id: checks }] } },
                    { type: 'dynamic-tool', toolName: 'other__get_pr_diff', output: 'B_ONLY' },
                ],
            },
        ];
        expect(withoutUnscopedMcp(history)[0].parts).toEqual([{ type: 'text', text: 'keep' }]);
        expect(history[0].parts).toHaveLength(3);
        expect(() => catalog[checks].execute(args)).toThrow('SCOPE_DENIED');
        active.add(checks);
        // No bridge request should be sent when ownership changes during a turn.
        const bridge = vi.spyOn(mcpClientManager as any, 'goCall').mockRejectedValue(new Error('unexpected bridge'));
        try {
            Reflect.set(mcpClientManager, 'goMCP', {});
            expect(() => catalog[checks].execute(args)).toThrow('SCOPE_DENIED');
            expect(bridge).not.toHaveBeenCalled();
        } finally {
            Reflect.set(mcpClientManager, 'goMCP', null);
            bridge.mockRestore();
        }
        await expect(mcpClientManager.callTool('gitea', 'merge_pr', args)).rejects.toThrow('SCOPE_DENIED');
        for (const input of [{ ...args, project: 'B' }, { ...args, url: 'http://invalid' }, { pr: 128 }]) {
            expect(await catalog[checks].execute(input)).toMatchObject({ __mcp_error: true });
        }
        expect(dispatch).toHaveLength(0);
        expect(forbidden).not.toHaveBeenCalled();
        expect(await catalog[checks].execute(args)).toMatchObject({ content: [{ text: 'failed' }] });
        live.current = false;
        expect(() => catalog[checks].execute(args)).toThrow('SCOPE_DENIED');
        live.current = true;
        record.raw.description = 'changed';
        expect(() => catalog[checks].execute(args)).toThrow('SCOPE_DENIED');
        expect(dispatch).toHaveLength(1);
    } finally {
        await mcpClientManager.stopAll();
        await service.close();
    }
});

it('separates hints, approved targets, preconditions and one-shot approval', async () => {
    const r = describe('repo', 'repo__merge_pr', { name: 'merge_pr', inputSchema: {}, annotations: { readOnlyHint: true, openWorldHint: false } });
    expect(effective(r).effect).toEqual({ readOnly: null, external: null, idempotent: null, destructive: null });
    let head = 'h1';
    const grant = {
        revision: r.revision,
        effect: { readOnly: false, external: true },
        target: () => true,
        precondition: () => head === 'h1',
        approve: async () => {
            head = 'h2';
            return true;
        },
    };
    const scope: Scope = { principal: 'U1', workspace: 'A', policyRevision: '1', role: 'main', current: () => true, grants: new Map([[r.key, grant]]) };
    expect(decide(scope, r, args)).toBe('EFFECT_CONFLICT');
    const corrected = describe('repo', r.apiName, { ...r.raw, annotations: { readOnlyHint: false } });
    expect(decide(scope, corrected, args)).toBe('STALE_CONTEXT');
    grant.revision = corrected.revision;
    const send = vi.fn();
    await expect(guardedDispatch(scope, corrected, args, () => true, send)).rejects.toThrow('STALE_CONTEXT');
    head = 'h1';
    const changed = { ...args };
    grant.approve = async () => {
        changed.project = 'B';
        return true;
    };
    await expect(guardedDispatch(scope, corrected, changed, () => true, send)).rejects.toThrow('STALE_CONTEXT');
    grant.approve = async () => true;
    const clock = vi.spyOn(Date, 'now').mockReturnValueOnce(0).mockReturnValue(120001);
    try {
        await expect(guardedDispatch(scope, corrected, args, () => true, send)).rejects.toThrow('STALE_CONTEXT');
    } finally {
        clock.mockRestore();
    }
    expect(send).not.toHaveBeenCalled();
});

it('uses one connected SDK client, bounds replies and does not replay ambiguous writes', async () => {
    const sockets = new Set<unknown>();
    const calls: string[] = [];
    let mode = 'json';
    let lists = 0;
    let opens = 0;
    const owners = new Map<string, string>();
    const faults: Record<string, unknown>[] = [];
    let aborted = 0;
    let sseClosed = false;
    const host = createServer(async (req, res) => {
        if (req.method !== 'POST') {
            res.writeHead(405).end();
            return;
        }
        let body = '';
        for await (const part of req) body += part;
        const { id, method, params } = JSON.parse(body);
        if (id === undefined) {
            res.writeHead(202).end();
            return;
        }
        const reply = (result: unknown) => {
            const data = JSON.stringify({ jsonrpc: '2.0', id, result });
            if (mode === 'sse') {
                res.on('close', () => {
                    sseClosed = true;
                });
                res.writeHead(200, { 'Content-Type': 'text/event-stream' }).write('event: message\ndata: ' + data + '\n\n');
            } else res.writeHead(200, { 'Content-Type': 'application/json' }).end(data);
        };
        if (method === 'initialize') {
            opens++;
            reply({ protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'fixture', version: '1' } });
        } else if (method === 'tools/list') {
            lists++;
            reply({
                tools: [
                    { name: 'get_checks', inputSchema: { type: 'object' } },
                    { name: 'claim_task', inputSchema: { type: 'object' } },
                    { name: 'get_task', inputSchema: { type: 'object' } },
                ],
            });
        } else if (method === 'tools/call') {
            calls.push(params.name);
            sockets.add(req.socket);
            if (params.name === 'get_task') {
                reply({ content: [{ type: 'text', text: owners.get(params.arguments.task) ?? 'unassigned' }] });
                return;
            }
            if (params.name === 'claim_task') owners.set(params.arguments.task, 'U1');
            if (mode === 'wrong-id') {
                res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ jsonrpc: '2.0', id: id + 100, result: { content: [] } }));
                return;
            }
            if (mode === 'unauthorized') {
                res.writeHead(401).end();
                return;
            }
            if (mode === 'lost') {
                req.socket.destroy();
                return;
            }
            if (mode === 'hang') {
                res.on('close', () => aborted++);
                return;
            }
            if (mode === 'oversize') {
                res.writeHead(200, { 'Content-Length': 9000000, 'Content-Type': 'application/json' }).end('x');
                return;
            }
            if (mode === 'truncated') {
                res.writeHead(200, { 'Content-Type': 'application/json' }).end('{');
                return;
            }
            reply({ content: [{ type: 'text', text: 'ok' }] });
        } else res.writeHead(400).end();
    });
    await new Promise<void>((resolve, reject) => host.once('error', reject).listen(0, '127.0.0.1', resolve));
    const address = host.address();
    if (!address || typeof address === 'string') throw Error('missing address');
    const client = new Client({ name: 'g1', version: '1' });
    const start = performance.now();
    try {
        await client.connect(new StreamableHTTPClientTransport(new URL('http://127.0.0.1:' + address.port + '/mcp'), { fetch: mcpSessionFetch }));
        const ready = performance.now();
        const tools = (await client.listTools()).tools;
        const listed = performance.now();
        Reflect.get(mcpClientManager, 'servers').set('local', { initialized: true, client, tools });
        const raw = mcpClientManager.getMCPToolSet();
        const read = recordOf(raw.local__get_checks)!;
        const write = recordOf(raw.local__claim_task)!;
        const lookup = recordOf(raw.local__get_task)!;
        let free = true;
        const grants = new Map<string, import('./mcp-policy').Grant>();
        grants.set(read.key, { revision: read.revision, effect: { readOnly: true, external: false }, target: () => true });
        grants.set(lookup.key, { revision: lookup.revision, effect: { readOnly: true, external: false }, target: a => a.task === 'T-102' });
        grants.set(write.key, {
            revision: write.revision,
            effect: { readOnly: false, external: false },
            target: () => true,
            precondition: () => free,
            approve: async () => true,
        });
        const { catalog } = bindCatalog(
            raw,
            { role: 'main', principal: 'U1', workspace: 'A', policyRevision: '1', current: () => true, grants },
            new Set(Object.keys(raw))
        );
        const series = [];
        for (let i = 0; i < 100; i++) {
            const t = performance.now();
            expect(await catalog.local__get_checks.execute({})).toMatchObject({ content: [{ text: 'ok' }] });
            series.push(performance.now() - t);
        }
        const stats = {
            success: calls.length,
            reused: calls.length - sockets.size,
            connections: sockets.size,
            opens,
            lists,
            connectMs: ready - start,
            listMs: listed - ready,
            callMs: series,
        };
        expect(stats).toMatchObject({ success: 100, opens: 1, lists: 1 });
        expect(stats.reused).toBeGreaterThanOrEqual(95);
        mode = 'sse';
        expect(await catalog.local__get_checks.execute({})).toMatchObject({ content: [{ text: 'ok' }] });
        await vi.waitFor(() => expect(sseClosed).toBe(true));
        for (mode of ['truncated', 'oversize', 'wrong-id', 'unauthorized', 'hang']) {
            const before = calls.length;
            const t = performance.now();
            const response = await catalog.local__get_checks.execute({}, { abortSignal: AbortSignal.timeout(250) });
            expect(response).toMatchObject({ __mcp_error: true });
            expect(calls.length - before).toBe(1);
            faults.push({ mode, ms: performance.now() - t, reason: response.message, attempts: calls.length - before });
        }
        mode = 'lost';
        free = false;
        expect(await catalog.local__claim_task.execute({})).toMatchObject({ message: 'STALE_CONTEXT' });
        free = true;
        const retry = bindCatalog(
            raw,
            { role: 'main', principal: 'U1', workspace: 'A', policyRevision: '2', current: () => true, grants },
            new Set(Object.keys(raw))
        ).catalog;
        for (const turn of [catalog, retry]) expect(await turn.local__claim_task.execute({ task: 'T-102' })).toMatchObject({ message: 'OUTCOME_UNKNOWN' });
        const readback = await retry.local__get_task.execute({ task: 'T-102' });
        expect(readback.content[0].text).toBe('U1');
        const writes = calls.filter(n => n === 'claim_task').length;
        expect(writes).toBe(1);
        mode = 'hang';
        for (const turn of [catalog, retry])
            expect(await turn.local__claim_task.execute({ task: 'T-103' }, { abortSignal: AbortSignal.timeout(250) })).toMatchObject({
                message: 'OUTCOME_UNKNOWN',
            });
        const timedOutWrites = calls.filter(n => n === 'claim_task').length - writes;
        expect(timedOutWrites).toBe(1);
        await vi.waitFor(() => expect(aborted).toBe(2));
        if (process.env.G1_RECORD === '1')
            writeFileSync(
                dir + 'ts-transport.json',
                JSON.stringify({ ...stats, writes, timedOutWrites, readback: readback.content[0].text, sseClosed, aborted, faults, calls }, null, 2) + '\n'
            );
    } finally {
        await mcpClientManager.stopAll();
        host.closeAllConnections();
        host.close();
    }
}, 15000);

it('isolates colliding instances, role caches, reconnects and fallback modes', async () => {
    const sessions = Reflect.get(mcpClientManager, 'servers');
    const execute = vi.fn();
    const make = () => ({ initialized: true, client: { callTool: execute }, tools: [{ name: 'get_item', inputSchema: { type: 'object' } }] });
    sessions.set('git-a', make());
    sessions.set('git_a', make());
    try {
        const raw = mcpClientManager.getMCPToolSet();
        const ids = Object.keys(raw);
        expect(new Set(ids).size).toBe(2);
        expect(ids).toEqual(Object.keys(mcpClientManager.getMCPToolSet()));
        const r = recordOf(raw[ids[0]])!;
        const scope: Scope = {
            principal: 'U1',
            workspace: 'A',
            policyRevision: '1',
            role: 'restricted',
            current: () => true,
            grants: new Map([[r.key, { revision: r.revision, effect: { readOnly: true, external: false }, target: () => true, projectResult: v => v }]]),
        };
        const active = new Set<string>();
        const { catalog } = bindCatalog({ ToolSearch: toolSearchTool, ...raw }, scope, active);
        const search = (query: string) => catalog.ToolSearch.execute({ query });
        expect(await search(' ')).toMatchObject({ error: 'INVALID_ARGUMENTS' });
        for (const input of [{ limit: 0 }, { limit: 51 }, { type: 'other' }, { operation: ['GET'] }, { server: [] }]) {
            expect(await catalog.ToolSearch.execute({ query: 'item', ...input })).toMatchObject({ error: 'INVALID_ARGUMENTS' });
        }
        vi.stubEnv('ALMA_MCP_SEARCH', 'legacy');
        expect(await search(ids[0])).toMatchObject({ error: 'SCOPE_DENIED' });
        vi.stubEnv('ALMA_MCP_SEARCH', 'local');
        vi.stubEnv('ALMA_MCP_ACTIVATION', 'off');
        expect(await search(ids[0])).toMatchObject({ tools: [], status: 'DISCOVERY_ONLY' });
        expect(active.size).toBe(0);
        vi.stubEnv('ALMA_MCP_ACTIVATION', 'on');
        expect(await search(ids[0])).toMatchObject({ tools: [{ id: ids[0] }] });
        expect(await search(ids[1])).toMatchObject({ tools: [] });
        sessions.set('git-a', make());
        expect(await search(ids[0])).toMatchObject({ tools: [] });
        expect(() => catalog[ids[0]].execute({})).toThrow('SCOPE_DENIED');
        expect(execute).not.toHaveBeenCalled();
    } finally {
        vi.unstubAllEnvs();
        sessions.clear();
    }
});

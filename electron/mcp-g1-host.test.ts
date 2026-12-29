import { afterAll, beforeAll, expect, it, vi } from 'vitest';
import { createRequire } from 'node:module';
import { createServer } from 'node:http';
import { rmSync, writeFileSync } from 'node:fs';
import { getTableColumns, getTableName } from 'drizzle-orm';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { z } from 'zod';
import { createOpenAI } from '@ai-sdk/openai';
import { streamText } from 'ai';
import { databaseService as database } from './database-sqlite';
import { appSettings, chatThreads, workspaces, providers, mcpOAuthTokens } from './database-schema';
import { bindMainTurn } from './mcp-host';
import { liveActive } from './mcp-turn';
import { builtInTools, builtInEditTools } from './tools/builtInTools';
import { builtInCatalogEntries } from './turn-tools';
import { enforceP3Configuration } from './mcp-stage';
import { turnChosenToolKeys, gateTurnToolSet, turnCatalogForChosen } from './turn-tool-set';
import { turnToolKeys } from './turn-tool-keys';
import { normalizeToolSchemas } from './turn-tools-schema';
import { mcpClientManager as manager } from './mcp-client';
import { createPluginContext, getPluginTool } from './plugins/context';
import { subscribeToolApprovals, respondToToolApproval } from './tool-approval';
import { wrapToolsWithHooks } from './tools/toolHooks';

// Isolate the host filesystem. No provider, registry, MCP client, policy,
// approval decision or dispatch function is replaced.
vi.mock('./headless/electron-shim', async importOriginal => {
    const original = await importOriginal<typeof import('./headless/electron-shim')>();
    const home = (await import('node:fs')).mkdtempSync(process.cwd() + '/electron/.g1-');
    return { ...original, app: { ...original.app, getPath: () => home } };
});
import { app } from './headless/electron-shim';

const { DatabaseSync } = createRequire(import.meta.url)('node:sqlite');
const sqlite = new DatabaseSync(':memory:');
it.runIf(!!process.env.G3_PANEL)(
    'G3 local native main delegation',
    async () => {
        sqlite.exec(`INSERT INTO chat_threads(id,workspace_id,model) VALUES('bound','workspace','test:alma-g3-2c4a93798');
        INSERT INTO providers(id,enabled) VALUES('test',1);
        INSERT INTO workspaces(id,path) VALUES('workspace','synthetic')`);
        const { runLocalMain } = await import('./advisor-main.fixture');
        const selection = await selectCatalog(['__auto__'], 'bound', []);
        await runLocalMain(selection.selectedTools!, selection.keys!.initialActiveTools ?? []);
    },
    150000
);
const modes = ['AskUserQuestion', 'widgetReadme', 'widgetRenderer', 'pieChart', 'barChart'];
beforeAll(() => {
    // Use the real DatabaseService reads against SQLite. Node's raw row
    // switch is called setReturnArrays instead of better-sqlite3's raw().
    for (const table of [providers, workspaces, chatThreads, mcpOAuthTokens, appSettings]) {
        const names = Object.values(getTableColumns(table)).map(column => '"' + column.name + '"');
        sqlite.exec('CREATE TABLE ' + getTableName(table) + ' (' + names.join(',') + ')');
    }
    sqlite.exec(`INSERT INTO chat_threads(id,workspace_id,model) VALUES('thread','ws','model');
        INSERT INTO providers(id,enabled,copilot_account_id) VALUES('provider',1,'one');
        INSERT INTO workspaces(id,path,project_config) VALUES('ws','project','{"restricted":{"mcpServers":["local"]}}')`);
    const driver = {
        prepare(query: string) {
            const stmt = sqlite.prepare(query);
            stmt.raw = () => {
                stmt.setReturnArrays(true);
                return stmt;
            };
            return stmt;
        },
    };
    Reflect.set(database, 'db', drizzle(driver as never));
});
afterAll(() => {
    sqlite.close();
    const path = app.getPath('home');
    if (path.startsWith(process.cwd() + '/electron/.g1-')) rmSync(path, { recursive: true, force: true });
});
function save(section: string, data: unknown) {
    if (process.env.G1_RECORD === '1') writeFileSync('shared/mcp-p0/ts-host-' + section + '.json', JSON.stringify(data, null, 2) + '\n');
}

async function selectCatalog(keys: string[], threadId: string, servers: string[]) {
    const catalog = { ...builtInTools, ...wrapToolsWithHooks(manager.getMCPToolSet()) };
    normalizeToolSchemas(catalog);
    const chosen = turnChosenToolKeys(keys, false);
    return gateTurnToolSet(turnCatalogForChosen(catalog, chosen), {
        skillGate: { threadSkillIds: '__auto__', defaultSkillSelection: 'auto', effectiveSkillIds: [] },
        chosenToolKeys: chosen,
        skillRequiredTools: ['Skill', 'Bash'],
        artifacts: !!chosen,
        acp: false,
        keys: names =>
            turnToolKeys({
                catalog: names,
                toolKeys: keys,
                threadId,
                auto: !chosen,
                headless: false,
                acp: false,
                artifacts: !!chosen,
                enabledMCPServerIds: servers,
                mcpSeq: -1,
                mcpToolsForAnalysis: [],
                toDnsFormat: String,
                analysisTools: [],
                analysisMcpTools: [],
                threadMessages: () => [],
                messages: [],
                noTools: false,
                skillRequiredTools: chosen ? ['Skill', 'Bash'] : [],
                ptc: () => false,
            }),
    });
}
async function prepare(keys: string[], signal = new AbortController().signal) {
    const selection = await selectCatalog(keys, 'thread', ['local']);
    const chosen = turnChosenToolKeys(keys, false);
    return bindMainTurn(
        selection.selectedTools!,
        database.getThreadById('thread'),
        'provider',
        signal,
        chosen,
        ['local'],
        selection.keys!.initialActiveTools,
        false
    );
}

it('C02 full production catalog reaches the final Chat request only through the selected set', async () => {
    const bodies: any[] = [];
    const model = createOpenAI({
        apiKey: 'offline',
        baseURL: 'https://offline.invalid/v1',
        fetch: async (_url, init) => {
            bodies.push(JSON.parse(String(init?.body)));
            return new Response('data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}\n\ndata: [DONE]\n\n', {
                headers: { 'Content-Type': 'text/event-stream' },
            });
        },
    }).chat('main');
    expect(Object.keys(builtInTools)).toEqual(expect.arrayContaining(modes));
    for (const keys of [['Read'], [], ['__auto__'], ['pieChart'], ['Bash']]) {
        const turn = await prepare(keys);
        if (!keys.includes('__auto__')) expect(Object.keys(turn.catalog)).toEqual(keys);
        const response = streamText({
            model,
            prompt: 'inspect',
            tools: turn.catalog,
            activeTools: [...turn.active],
            prepareStep: () => ({ activeTools: liveActive(turn.catalog, turn.active) }),
            maxRetries: 0,
        });
        expect(await response.text).toBe('ok');
        const names = (bodies.at(-1).tools ?? []).map((x: any) => x.function.name);
        if (keys.includes('__auto__')) expect(names).toEqual(expect.arrayContaining([...modes, 'ToolSearch', 'Read', 'Glob', 'Grep', 'Edit', 'Write', 'Bash']));
        else expect(names).toEqual(keys);
    }
    save('wire', { catalog: Object.keys(builtInTools), bodies });
});

it('C38 rejects future entries during catalog generation and plugin registration', async () => {
    const context = createPluginContext({
        plugin: { id: 'gate-probe', manifest: { id: 'gate-probe' } },
        checkPermission: () => true,
        getSettings: () => ({}),
        saveSettings: async () => {},
    } as never);
    const calls: string[] = [];
    const definition = (name: string) => ({
        description: name,
        parameters: z.object({}),
        execute: async () => {
            calls.push(name);
            return name;
        },
    });
    const allowed = context.tools.register('Snapshot', definition('Snapshot'));
    const attempts = [];
    try {
        const baseline = await builtInCatalogEntries(builtInTools, builtInEditTools.hashline);
        expect(baseline.tools.length).toBe(Object.keys(builtInTools).length);
        for (const gate of ['ALMA_G1', 'ALMA_G2'])
            for (const state of [undefined, 'failed', 'wrong-version', 'rollback']) {
                vi.stubEnv(gate, state);
                vi.stubEnv('ALMA_COLLAB_NATIVE', '1');
                vi.stubEnv('ALMA_ADVISOR', '1');
                vi.stubEnv('ALMA_ADVISOR_LIVE', '1');
                vi.stubEnv('ALMA_ADVISOR_DELEGATE', '1');
                const blocked = enforceP3Configuration(process.env);
                expect(blocked).toHaveLength(4);
                expect(blocked.every(key => process.env[key] === undefined)).toBe(true);
                for (const name of ['CollabContext', 'CollabSubmit', 'DelegateAdvisor', 'Advisor', 'AskAdvisor']) {
                    await expect(builtInCatalogEntries({ ...builtInTools, [name]: builtInTools.Read }, builtInEditTools.hashline)).rejects.toThrow(
                        'GATE_CLOSED'
                    );
                    expect(Reflect.set(builtInTools, name, builtInTools.Read)).toBe(false);
                    expect(() => context.tools.register(name, definition(name))).toThrow('GATE_CLOSED');
                    expect(getPluginTool('gate-probe.' + name)).toBeUndefined();
                    attempts.push({ gate, state: state ?? 'absent', name, blocked });
                }
                await getPluginTool('gate-probe.Snapshot')!.execute({}, {} as never);
                vi.unstubAllEnvs();
            }
        expect(calls).toEqual(Array(8).fill('Snapshot'));
        save('stage', { attempts, calls });
    } finally {
        vi.unstubAllEnvs();
        allowed.dispose();
    }
});

it('C12 C14 verifies live identity and resolves ambiguous claims from the bound MCP service', async () => {
    const writes: string[] = [];
    const requests: string[] = [];
    const owners = new Map<string, string>();
    const approvals: string[] = [];
    let account = 'one',
        projects = ['project'],
        wrongReceipt = false;
    const host = createServer(async (req, res) => {
        if (req.method !== 'POST') {
            res.writeHead(405).end();
            return;
        }
        let body = '';
        for await (const chunk of req) body += chunk;
        const { method, id, params } = JSON.parse(body);
        const reply = (result: unknown) => res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ jsonrpc: '2.0', id, result }));
        if (method === 'initialize')
            return reply({ protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name: 'local', version: '1' } });
        if (method === 'tools/list')
            return reply({
                tools: ['whoami', 'get_task', 'claim_task'].map(name => ({
                    name,
                    inputSchema: { type: 'object', properties: { projectId: { type: 'string' }, taskId: { type: 'string' }, version: { type: 'number' } } },
                })),
            });
        if (method !== 'tools/call') {
            res.writeHead(202).end();
            return;
        }
        const { projectId, taskId } = params.arguments;
        requests.push(params.name);
        const text = (value: unknown) => reply({ content: [{ type: 'text', text: JSON.stringify(value) }] });
        if (params.name === 'whoami') return text({ userId: account, token: { projectIds: projects } });
        if (params.name === 'get_task')
            return text({ taskId, projectId: wrongReceipt && owners.has(taskId) ? 'other' : projectId, ownerId: owners.get(taskId) ?? null });
        if (params.name !== 'claim_task') {
            res.writeHead(400).end();
            return;
        }
        writes.push(taskId);
        owners.set(taskId, account);
        if (taskId === 'lost' || taskId === 'mismatch') {
            req.socket.destroy();
            return;
        }
        if (taskId === 'cancel') return;
        if (taskId === 'changed-in-flight') account = 'two';
        return text({ projectId, taskId, ownerId: account });
    });
    await new Promise<void>((resolve, reject) => host.once('error', reject).listen(0, '127.0.0.1', resolve));
    const address = host.address();
    if (!address || typeof address === 'string') throw Error('missing port');
    const config = {
        mcpServers: {
            local: {
                url: 'http://127.0.0.1:' + address.port + '/mcp',
                authority: { workspaceId: 'ws', accountId: 'one', projectIds: ['project'], taskClaimReadback: true },
            },
        },
    };
    const unsubscribe = subscribeToolApprovals(event => {
        if (event.type === 'show') {
            approvals.push(event.request.source);
            respondToToolApproval(event.request.requestId, { action: 'allow_once' });
        }
    });
    const name = 'local__claim_task';
    const next = (signal?: AbortSignal) => prepare([name], signal);
    const claim = (turn: Awaited<ReturnType<typeof next>>, taskId: string) => turn.catalog[name].execute({ taskId, projectId: 'project' });
    const denied: string[] = [];
    try {
        manager.saveConfig(config);
        await manager.initialize();
        const first = await next();
        expect(Object.keys(first.catalog)).toEqual([name]);
        expect(JSON.stringify(await claim(first, 'allowed'))).toContain('ownerId');
        sqlite.exec("UPDATE providers SET copilot_account_id='two'");
        expect(() => claim(first, 'provider')).toThrow('SCOPE_DENIED');
        denied.push('provider-account');
        sqlite.exec("UPDATE providers SET copilot_account_id='one'");
        expect(() => claim(first, 'restored')).toThrow('SCOPE_DENIED');
        denied.push('restored-old-turn');
        const oauth = await next();
        sqlite.exec("INSERT INTO mcp_oauth_tokens(id,server_id,scope) VALUES('id','local','changed')");
        expect(() => claim(oauth, 'oauth')).toThrow('SCOPE_DENIED');
        denied.push('oauth-scope');
        sqlite.exec('DELETE FROM mcp_oauth_tokens');
        const project = await next();
        sqlite.exec(`UPDATE workspaces SET project_config='{"restricted":{"mcpServers":["other"]}}'`);
        expect(() => claim(project, 'project')).toThrow('SCOPE_DENIED');
        denied.push('project-list');
        sqlite.exec(`UPDATE workspaces SET project_config='{"restricted":{"mcpServers":["local"]}}'`);
        for (const change of ['account', 'projects']) {
            const before = await next();
            if (change === 'account') account = 'two';
            else projects = ['other'];
            await expect(claim(before, change)).rejects.toThrow('STALE_CONTEXT');
            denied.push(change);
            account = 'one';
            projects = ['project'];
            expect((await manager.reconnectServer('local')).success).toBe(true);
        }
        expect(writes).toEqual(['allowed']);
        const lost = await claim(await next(), 'lost');
        expect(JSON.stringify(lost)).toContain('verifiedBy');
        expect(await claim(await next(), 'lost')).toMatchObject({ message: 'STALE_CONTEXT' });
        const controller = new AbortController();
        const cancelled = claim(await next(controller.signal), 'cancel');
        await vi.waitFor(() => expect(writes).toContain('cancel'));
        controller.abort();
        const afterCancel = await cancelled;
        expect(afterCancel).toMatchObject({ message: 'OUTCOME_UNKNOWN' });
        const recovered = await claim(await next(), 'cancel');
        expect(JSON.stringify(recovered)).toContain('verifiedBy');
        wrongReceipt = true;
        const mismatch = await claim(await next(), 'mismatch');
        expect(mismatch).toMatchObject({ message: 'OUTCOME_UNKNOWN' });
        vi.stubEnv('ALMA_MCP_SEARCH', 'legacy');
        const retried = await (await next()).catalog[name].execute({ taskId: 'mismatch', projectId: 'project', version: 2 });
        vi.unstubAllEnvs();
        expect(retried).toMatchObject({ message: 'OUTCOME_UNKNOWN' });
        wrongReceipt = false;
        expect(JSON.stringify(await claim(await next(), 'mismatch'))).toContain('verifiedBy');
        const changed = await claim(await next(), 'changed-in-flight');
        expect(changed).toEqual({ __mcp_error: true, message: 'OUTCOME_UNKNOWN' });
        account = 'one';
        expect((await manager.reconnectServer('local')).success).toBe(true);
        expect(JSON.stringify(await claim(await next(), 'changed-in-flight'))).toContain('verifiedBy');
        expect(writes).toEqual(['allowed', 'lost', 'cancel', 'mismatch', 'changed-in-flight']);
        const stale = await next();
        config.mcpServers.local.authority.projectIds = ['other'];
        manager.saveConfig(config);
        expect(() => claim(stale, 'reconfigured')).toThrow('SCOPE_DENIED');
        denied.push('config');
        save('authority', { requests, approvals, denied, writes, lost, afterCancel, recovered, mismatch, retried, changed });
    } finally {
        vi.unstubAllEnvs();
        unsubscribe();
        await manager.stopAll();
        host.closeAllConnections();
        host.close();
    }
}, 20000);

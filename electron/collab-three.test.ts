import { it, expect, vi } from 'vitest';
import { once } from 'node:events';
import { channel } from 'node:diagnostics_channel';
import { createServer } from 'node:http';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { resolve } from 'node:path';
import { createInterface } from 'node:readline';
import * as tls from 'node:tls';
import { WebSocketServer } from 'ws';
import { iabNativeHost } from './iab-native-host';
import { collabThreadProof, mainCollabProof, dispatchCollabCLI } from './collab-thread';
import { enforceP3Configuration } from './mcp-stage';
import { discoverPanel, initialPanelReads } from './collab-native';
import { bindCatalog, mainScope } from './mcp-turn';
import { mcpClientManager as manager } from './mcp-client';

// Isolate the user home and the empty OAuth store. Real SDK, CLI, host,
// discovery, tool policy and panel requests all use the loopback fixture.
vi.mock('./headless/electron-shim', async original => {
    const mod = await original<typeof import('./headless/electron-shim')>();
    const home = (await import('node:fs')).mkdtempSync(process.cwd() + '/node_modules/.r4-');
    return { ...mod, app: { ...mod.app, getPath: () => home } };
});
vi.mock('./database-sqlite', () => ({ databaseService: { getMCPOAuthTokenByServerId: () => undefined } }));

it.runIf(process.env.G2_DESKTOP === '1').each(['node', 'workspace'])(
    'C39 live TS routes %s',
    async mode => {
        const workspace = mode === 'workspace';
        const project = workspace ? 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb' : '22222222-2222-4222-8222-222222222222';
        const task = '33333333-3333-4333-8333-333333333333';
        const service = 'local__get_task';
        const cli = resolve('bin/alma');
        const counters = { shell: 0, cli: 0, http: 0, other: 0 };
        const trace = channel('tracing:child_process.spawn:start');
        const observe = (event: unknown) => {
            const { process: child } = event as { process: { spawnfile: string; spawnargs: string[] } };
            if (child.spawnargs.includes(cli)) counters.cli++;
            else if (/(?:^|[\\/])(?:sh|bash|cmd|powershell|pwsh)(?:\.exe)?$/i.test(child.spawnfile)) counters.shell++;
            else counters.other++;
        };
        const server = createServer(async (req, res) => {
            if (req.method !== 'POST' || req.url !== '/api/iab/collab') return res.writeHead(404).end();
            counters.http++;
            let data = '';
            for await (const chunk of req) data += chunk;
            const reply = await dispatchCollabCLI(req.headers['x-alma-thread-id'], req.headers['x-alma-collab-proof'], JSON.parse(data));
            res.writeHead(reply.status, { 'content-type': 'application/json' }).end(JSON.stringify(reply.body));
        });
        const ws = new WebSocketServer({ server });
        server.listen(0, '127.0.0.1');
        await once(server, 'listening');
        const address = server.address();
        if (!address || typeof address === 'string') throw Error('no loopback address');
        const connected = once(ws, 'connection');
        const run = promisify(execFile);
        const host = run(resolve('g2-host.test.exe'), ['-test.run=^TestCollabSavedEdgeTurn$', '-test.v'], {
            env: { ...process.env, G2_THREE: '1', G2_WRITE: '1', G2_WORKSPACE: workspace ? '1' : '0', G2_HOST_PORT: String(address.port) },
            timeout: 30000,
        });
        let final = '';
        const info = new Promise<string[]>((resolve, reject) => {
            createInterface({ input: host.child.stdout! })
                .on('line', line => {
                    if (line.startsWith('fixture ')) resolve(line.split(' '));
                    if (line.startsWith('service ')) final = line;
                })
                .on('close', () => reject(Error('missing fixture handshake')));
        });
        const roots = tls.getCACertificates('default');
        const { setDefaultCACertificates } = tls as typeof tls & { setDefaultCACertificates(roots: string[]): void };
        trace.subscribe(observe);
        try {
            const [, url, cert] = await info;
            expect(url).toMatch(/^https:\/\/127\.0\.0\.1:\d+\/mcp$/);
            setDefaultCACertificates(['-----BEGIN CERTIFICATE-----\n' + cert + '\n-----END CERTIFICATE-----']);
            const [socket] = await connected;
            iabNativeHost.attach(socket);
            vi.stubEnv('ALMA_G1_GATE_EVIDENCE', 'shared/mcp-p0/g1-pass.json');
            vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
            vi.stubEnv('ALMA_COLLAB_NATIVE', '1');
            vi.stubEnv('ALMA_COLLAB_CLI', undefined);
            manager.saveConfig({
                mcpServers: {
                    local: {
                        url,
                        headers: { Authorization: 'Bearer cpat_test' },
                        authority: {
                            accountId: '11111111-1111-4111-8111-111111111111',
                            workspaceId: 'workspace',
                            projectIds: [project],
                        },
                    },
                },
            });
            await manager.refresh();
            const catalog: Record<string, any> = { ...manager.getMCPToolSet() };
            expect(Object.keys(catalog)).toContain(service);
            const tools = await discoverPanel(iabNativeHost, 'bound', 'workspace', 'test:m', new AbortController().signal, catalog);
            Object.assign(catalog, tools);
            const scope = mainScope(
                catalog,
                'bound',
                'workspace',
                ['local'],
                [],
                () => true,
                async () => true
            );
            const bound = bindCatalog(catalog, scope, new Set(initialPanelReads(tools))).catalog;
            if (workspace) {
                expect(initialPanelReads(tools)).toEqual(['CollabSearch']);
                expect(JSON.stringify(await bound.CollabSearch.execute({}))).toContain('Public sibling');
                expect(await bound.CollabSearch.execute({ project: '*' })).toBe('SCOPE_DENIED');
            }
            const search = scope.discovery!.search;
            const auto = search({ query: 'get_task', type: 'mcp' }).tools.map(t => t.id);
            expect(auto.includes(service)).toBe(!workspace);
            const native = workspace ? 'CollabReadWorkspace' : 'CollabRead';
            expect(search({ query: native, type: 'builtin' }).tools.map(t => t.id)).toContain(native);
            const args = workspace ? { project, task } : { field: 'attachments' };
            const expected = workspace ? '节点实测' : 'sample.pdf';
            const result = await bound[native].execute(args);
            expect(JSON.stringify(result)).toContain(expected);
            expect(counters).toEqual({ shell: 0, cli: 0, http: 0, other: 0 });
            expect(search({ query: 'get_task', type: 'mcp', server: ['local'] }).tools.map(t => t.id)).toContain(service);
            const input = { projectId: project, taskId: task };
            expect(JSON.stringify(await bound[service].execute(input))).toContain(expected);
            expect(mainCollabProof('bound')).toBe('');
            expect(await bound[native].execute({ ...args, thread: 'forged' })).toBe('SCOPE_DENIED');
            expect(() => bound[service].execute(input)).toThrow('SCOPE_DENIED');
            vi.stubEnv('ALMA_TOOL_APPROVAL', 'deny');
            const comment = workspace ? 'CollabWorkspaceComment' : 'CollabComment';
            expect(search({ query: comment, type: 'builtin' }).tools.map(t => t.id)).toContain(comment);
            await expect(bound[comment].execute(workspace ? { project, task, text: 'denied' } : { version: '2', text: 'denied' })).rejects.toThrow(
                'SCOPE_DENIED'
            );
            expect(search({ query: 'comment_task', server: ['local'], type: 'mcp' }).tools.map(t => t.id)).toContain('local__comment_task');
            expect(() => bound.local__comment_task.execute({ ...input, body: 'denied' })).toThrow('SCOPE_DENIED');
            expect(counters).toEqual({ shell: 0, cli: 0, http: 0, other: 0 });
            console.log('C39 native + MCP + denied fallback', mode, JSON.stringify(counters));
            const read = async (proof: string) =>
                run(process.execPath, [cli, 'collab', ...(workspace ? ['task', project, task] : ['read'])], {
                    env: { APP_ROOT: '', VITE_PUBLIC: '', ALMA_API_URL: 'http://127.0.0.1:' + address.port, ALMA_THREAD_ID: 'bound', ALMA_COLLAB_PROOF: proof },
                    timeout: 10000,
                });
            expect((await read(collabThreadProof('bound'))).stdout).toContain(expected);
            vi.stubEnv('ALMA_G1_GATE_EVIDENCE', 'shared/mcp-p0/g1-record.json');
            expect(mainCollabProof('bound')).not.toBe('');
            enforceP3Configuration(process.env);
            expect((await read(mainCollabProof('bound'))).stdout).toContain(expected);
            vi.stubEnv('ALMA_COLLAB_CLI', 'off');
            expect(mainCollabProof('bound')).toBe('');
            expect(counters).toEqual({ shell: 0, cli: 2, http: 2, other: 0 });
            console.log('C39 authorized CLI + rollback', mode, JSON.stringify(counters));
        } finally {
            trace.unsubscribe(observe);
            await manager.stopAll();
            setDefaultCACertificates(roots);
            vi.unstubAllEnvs();
            ws.clients.forEach(s => s.close());
            ws.close();
            server.close();
            const { stdout } = await host;
            for (const line of stdout.split(/\r?\n/)) if (line.includes('host op=')) console.log(line.slice(line.indexOf('host op=')));
            console.log(mode, final);
        }
        expect(final).toMatch(/lists=1 whoami=\d+ get_task=1 writes=0 .*commands=0/);
    },
    40000
);

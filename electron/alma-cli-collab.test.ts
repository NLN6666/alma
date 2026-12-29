import { execFile } from 'node:child_process';
import { createServer } from 'node:http';
import path from 'node:path';
import { promisify } from 'node:util';
import { expect, it, vi } from 'vitest';
import { WebSocketServer } from 'ws';
import { once } from 'node:events';
import { createHash } from 'node:crypto';
import { iabNativeHost } from './iab-native-host';
import { discoverPanel, initialPanelReads } from './collab-native';
import { bindCatalog, mainScope } from './mcp-turn';

const cli = path.resolve('bin/alma');
const run = promisify(execFile);
const approval = vi.hoisted(() => vi.fn());
vi.mock('./tool-approval', () => ({ requestToolApproval: approval }));

it('C23/C39 a linked node never suppresses a project-wide service', async () => {
    vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
    vi.stubEnv('ALMA_COLLAB_NATIVE', '1');
    vi.stubEnv('ALMA_G1_GATE_EVIDENCE', 'shared/mcp-p0/g1-pass.json');
    const signal = new AbortController().signal;
    const url = 'https://panel.invalid/mcp';
    const endpoint = createHash('sha256').update(url).digest('hex');
    const request = vi.fn(async () => ({
        status: 200,
        body: { ref: 'turn', tools: ['CollabContext', 'CollabRead'], scope: 'node', task: 'T', account: 'user', project: 'A', endpoint },
    }));
    const meta = Symbol.for('alma.panelAuthority');
    const adapter = (project: string) => ({ [meta]: () => ({ url, account: 'user', project, workspace: 'w', method: 'get_task' }) });
    const catalog = { equivalent: adapter('A'), other: adapter('B'), explicit: adapter('A') };
    try {
        expect(await discoverPanel({ isConnected: () => false, request }, 'thread', 'w', 'p:m', signal, catalog)).toEqual({});
        expect(request).not.toHaveBeenCalled();
        expect(Object.keys(catalog)).toEqual(['equivalent', 'other', 'explicit']);
        const tools = await discoverPanel({ isConnected: () => true, request }, 'thread', 'w', 'p:m', signal, catalog, ['explicit']);
        expect(Object.keys(catalog)).toEqual(['equivalent', 'other', 'explicit']);
        const scope = mainScope(
            tools,
            'thread',
            'w',
            [],
            [],
            () => true,
            async () => false
        );
        bindCatalog(tools, scope, new Set(['CollabContext']));
        expect(scope.discovery!.search({ query: 'CollabRead', type: 'mcp', server: ['explicit'] }).tools).toEqual([]);
        expect(request).toHaveBeenCalledTimes(1);
    } finally {
        vi.unstubAllEnvs();
    }
});

it.runIf(process.env.G2_DESKTOP === '1')(
    'C21/C22 real native host with desktop and TLS panel fixture',
    async () => {
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
        vi.stubEnv('ALMA_COLLAB_NATIVE', '1');
        vi.stubEnv('ALMA_G1_GATE_EVIDENCE', 'shared/mcp-p0/g1-pass.json');
        const server = new WebSocketServer({ host: '127.0.0.1', port: 0 });
        await once(server, 'listening');
        const address = server.address();
        if (typeof address !== 'object' || !address) throw Error('no local address');
        const connected = once(server, 'connection');
        const desktop = run(path.resolve('g2-host.test.exe'), ['-test.run=^TestCollabSavedEdgeTurn$', '-test.v'], {
            env: { ...process.env, G2_WRITE: '1', G2_HOST_PORT: String(address.port), G2_QUESTION: '查看当前节点的最新附件与评论', G2_T29: 'comments' },
            timeout: 15000,
        });
        try {
            const [socket] = await Promise.race([
                connected,
                desktop.then(() => {
                    throw Error('desktop exited before connecting');
                }),
            ]);
            iabNativeHost.attach(socket);
            const tools = await discoverPanel(iabNativeHost, 'bound', 'workspace', 'test:m', new AbortController().signal);
            const active = new Set(initialPanelReads(tools));
            expect([...active]).toEqual(['CollabRead']);
            expect(initialPanelReads({ CollabSubmit: tools.CollabRead })).toEqual([]);
            const scope = mainScope(
                tools,
                'bound',
                'workspace',
                [],
                [],
                () => true,
                async () => false
            );
            const { catalog } = bindCatalog(tools, scope, active);
            expect(Object.keys(catalog)).toContain('CollabRead');
            console.log(JSON.stringify({ visible: Object.keys(catalog), active: [...active] }));
            const page = await catalog.CollabRead.execute({ field: 'comments' });
            expect(page.untrusted_data.nextBefore).toBe('42');
            expect(JSON.stringify(await catalog.CollabRead.execute({ field: 'comments', before: page.untrusted_data.nextBefore }))).toContain('cedar');
            expect((await catalog.CollabRead.execute({ field: 'dependencies' })).untrusted_data.dependencyCount).toBe(0);
            const data = await catalog.CollabRead.execute({ field: 'attachments' });
            console.log(JSON.stringify(data));
            expect(JSON.stringify(data)).toContain('sample.pdf');
            for (const extra of [{ Thread: 'other' }, { password: 'forged' }, { nested: { viaAgent: true } }])
                expect(await catalog.CollabRead.execute({ field: 'comments', ...extra })).toBe('SCOPE_DENIED');
            for (const [name, input, operation] of [
                ['CollabStartTask', { version: '2' }, 'start_task'],
                ['CollabComment', { version: '2', text: 'hello' }, 'comment_task'],
                ['CollabChecklist', { version: '2', item: 'item', checked: true }, 'set_checklist_item'],
                ['CollabSubmit', { version: '2', submission: { note: 'ready' } }, 'submit_task'],
            ] as const) {
                const match = scope.discovery!.search({ query: name, type: 'builtin' });
                expect(match.tools.map(t => t.id)).toEqual([name]);
                if (name === 'CollabComment') {
                    approval.mockResolvedValueOnce({ approved: false });
                    await expect(catalog[name].execute(input)).rejects.toThrow('SCOPE_DENIED');
                }
                approval.mockResolvedValueOnce({ approved: true });
                const result = await catalog[name].execute(input);
                console.log(JSON.stringify({ name, result }));
                expect(result.untrusted_data).toMatchObject({ operation, viaAgent: true, status: 'OK' });
            }
            approval.mockResolvedValueOnce({ approved: true });
            for (let attempt = 0; attempt < 2; attempt++) {
                const fresh = await discoverPanel(iabNativeHost, 'bound', 'workspace', 'test:m', new AbortController().signal);
                const next = mainScope(
                    fresh,
                    'bound',
                    'workspace',
                    [],
                    [],
                    () => true,
                    async () => false
                );
                const bound = bindCatalog(fresh, next, new Set(['CollabContext']));
                next.discovery!.search({ query: 'CollabComment', type: 'builtin' });
                const result = await bound.catalog.CollabComment.execute({ version: '2', text: 'lost' });
                console.log(JSON.stringify({ attempt, result }));
                expect(result).toBe('OUTCOME_UNKNOWN');
            }
            expect(approval).toHaveBeenCalledTimes(6);
        } finally {
            server.clients.forEach(s => s.close());
            server.close();
            vi.unstubAllEnvs();
            console.log((await desktop).stdout);
        }
    },
    20000
);

it.runIf(process.env.G2_DESKTOP === '1')(
    'C37 confirmed command can only reconcile across fresh turns',
    async () => {
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
        vi.stubEnv('ALMA_COLLAB_NATIVE', '1');
        vi.stubEnv('ALMA_G1_GATE_EVIDENCE', 'shared/mcp-p0/g1-pass.json');
        const server = new WebSocketServer({ host: '127.0.0.1', port: 0 });
        await once(server, 'listening');
        const address = server.address();
        if (!address || typeof address !== 'object') throw Error('no local address');
        const connected = once(server, 'connection');
        const desktop = run(path.resolve('g2-host.test.exe'), ['-test.run=^TestCollabSavedEdgeTurn$', '-test.v'], {
            env: { ...process.env, G2_WORKSPACE: '1', G2_C37: '1', G2_HOST_PORT: String(address.port) },
            timeout: 15000,
        });
        try {
            const [socket] = await connected;
            iabNativeHost.attach(socket);
            approval.mockReset().mockResolvedValue({ approved: true });
            const input = { project: 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb', task: '33333333-3333-4333-8333-333333333333', text: 'unresolved' };
            const observed = [];
            for (let i = 0; i < 5; i++) {
                const tools = await discoverPanel(iabNativeHost, 'bound', 'workspace', 'test:m', new AbortController().signal);
                const scope = mainScope(
                    tools,
                    'bound',
                    'workspace',
                    [],
                    [],
                    () => true,
                    async () => false
                );
                const { catalog } = bindCatalog(tools, scope, new Set(['CollabContext']));
                scope.discovery!.search({ query: 'CollabWorkspaceComment', type: 'builtin' });
                const result = await catalog.CollabWorkspaceComment.execute(i % 2 ? { text: input.text, task: input.task, project: input.project } : input);
                expect(JSON.stringify(result)).not.toMatch(/idempotencyKey|local-fixture/);
                observed.push(result?.reconciled === true ? 'confirmed' : result);
            }
            console.log('C37 outcomes', JSON.stringify(observed));
            expect(observed).toEqual(['APPROVAL_REQUIRED', 'OUTCOME_UNKNOWN', 'SCOPE_DENIED', 'OUTCOME_UNKNOWN', 'confirmed']);
            expect(approval).toHaveBeenCalledTimes(2);
        } finally {
            server.clients.forEach(s => s.close());
            server.close();
            vi.unstubAllEnvs();
            const output = await desktop.catch(e => {
                console.log(e.stdout);
                throw e;
            });
            console.log(output.stdout);
        }
    },
    20000
);

it('discovers linked-task commands offline, without requiring conversation credentials', async () => {
    for (const flag of ['--help', '-h', 'help']) {
        const { stdout } = await run(process.execPath, [cli, 'collab', flag], { env: { ...process.env, ALMA_API_URL: 'http://127.0.0.1:1' } });
        expect(stdout).toContain('alma collab read');
        expect(stdout).toContain('alma collab projects');
        expect(stdout).toContain('alma collab exec');
        expect(stdout).toContain('alma collab submit VERSION');
        expect(stdout).toContain('untrusted_data.attachments');
    }
});

it('reads the linked task through the local thread-bound bridge', async () => {
    const server = createServer(async (req, res) => {
        let body = '';
        for await (const chunk of req) body += chunk;
        if (
            req.url !== '/api/iab/collab' ||
            req.method !== 'POST' ||
            req.headers['x-alma-thread-id'] !== 'local-test' ||
            req.headers['x-alma-collab-proof'] !== 'fixture' ||
            JSON.parse(body).action !== 'read'
        )
            res.writeHead(403);
        res.end(JSON.stringify({ untrusted_data: { attachments: [{ name: 'report.pdf' }] } }));
    });
    await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
    try {
        const address = server.address();
        if (!address || typeof address === 'string') throw new Error('No port');
        const { stdout } = await run(process.execPath, [cli, 'collab', 'read'], {
            env: { ...process.env, ALMA_API_URL: `http://127.0.0.1:${address.port}`, ALMA_THREAD_ID: 'local-test', ALMA_COLLAB_PROOF: 'fixture' },
        });
        expect(JSON.parse(stdout).untrusted_data.attachments[0].name).toBe('report.pdf');
    } finally {
        server.close();
    }
});

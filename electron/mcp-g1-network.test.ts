import { createServer } from 'node:http';
import { createServer as tlsServer } from 'node:https';
import { connect, type AddressInfo, type Server } from 'node:net';
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { getGlobalDispatcher, setGlobalDispatcher, type Dispatcher } from 'undici';
import { expect, it, vi } from 'vitest';
import { createProxyDispatcher } from './proxy-dispatcher';
import { mcpClientManager as manager } from './mcp-client';
import { invalidateMcpCredentials } from './mcp-policy';
import { mainScope, bindCatalog } from './mcp-turn';

let user = 'U1';
vi.mock('./headless/electron-shim', () => ({ app: { getPath: () => process.cwd() } }));
vi.mock('./database-schema', () => ({ isMCPStdioConfig: () => false, isMCPRemoteConfig: () => true }));
vi.mock('./mcp-oauth-service', () => ({
    mcpOAuthManager: {
        refreshTokenIfNeeded: async () => 'valid',
        getProviderForServer: () => ({ tokens: async () => ({ access_token: 'fixture-' + user, token_type: 'Bearer' }) }),
    },
}));
vi.mock('./agentPlugins', () => ({}));
vi.mock('./tools/overflowStore', () => ({}));
vi.mock('./tools/rtkBridge', () => ({}));

function certificate() {
    // Ephemeral loopback-only self-signed certificate, never written to disk.
    const pem = execFileSync(
        'openssl',
        ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', '-', '-out', '-', '-subj', '/CN=localhost', '-addext', 'subjectAltName=IP:127.0.0.1'],
        { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }
    );
    return {
        key: pem.match(/-----BEGIN PRIVATE KEY-----[\s\S]*?-----END PRIVATE KEY-----/)![0],
        cert: pem.match(/-----BEGIN CERTIFICATE-----[\s\S]*?-----END CERTIFICATE-----/)![0],
    };
}
async function listen(host: Server) {
    await new Promise<void>((resolve, reject) => host.once('error', reject).listen(0, '127.0.0.1', resolve));
    return (host.address() as AddressInfo).port;
}
it('C28 uses per-request identity through real local TLS and CONNECT, revoking old sessions on rotation', async () => {
    const first = certificate(),
        second = certificate();
    const accounts: string[] = [];
    const routeCounts = [0, 0];
    const transport = getGlobalDispatcher();
    let dispatcher: Dispatcher | undefined;
    let opens = 0,
        lists = 0,
        tokenMismatch = 0;
    let events: import('node:http').ServerResponse | undefined;
    let removed = false;
    const host = tlsServer(first, async (req, res) => {
        if (req.method === 'GET') {
            events = res;
            res.writeHead(200, { 'Content-Type': 'text/event-stream' }).write(': ready\n\n');
            return;
        }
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
        if (req.headers.authorization !== 'Bearer fixture-' + user) tokenMismatch++;
        const reply = (result: unknown) => res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ jsonrpc: '2.0', id, result }));
        if (method === 'initialize') {
            opens++;
            reply({ protocolVersion: params.protocolVersion, capabilities: { tools: { listChanged: true } }, serverInfo: { name: 'fixture', version: '1' } });
        } else if (method === 'tools/list') {
            lists++;
            reply({ tools: removed ? [] : [{ name: 'whoami', inputSchema: { type: 'object' }, annotations: { readOnlyHint: true } }] });
        } else if (method === 'tools/call') {
            accounts.push(user);
            reply({ content: [{ type: 'text', text: req.headers.authorization === 'Bearer fixture-U1' ? 'U1' : 'U2' }] });
        } else res.writeHead(400).end();
    });
    const port = await listen(host);
    const proxies = routeCounts.map((_, i) =>
        createServer().on('connect', (req, socket, head) => {
            if (req.url !== '127.0.0.1:' + port) {
                socket.destroy();
                return;
            }
            routeCounts[i]++;
            const peer = connect(port, '127.0.0.1', () => {
                socket.write('HTTP/1.1 200 Connection Established\r\n\r\n');
                if (head.length) peer.write(head);
                socket.pipe(peer).pipe(socket);
            });
            peer.on('error', () => socket.destroy());
            socket.on('error', () => peer.destroy());
            socket.on('close', () => peer.destroy());
        })
    );
    const ports = await Promise.all(proxies.map(listen));
    const config = vi.spyOn(manager as any, 'runtimeServers').mockReturnValue({ test: { url: 'https://127.0.0.1:' + port + '/mcp', startupTimeoutSec: 2 } });
    async function rotate(i: number, cert: string) {
        const proxy = { type: 'http' as const, enabled: true, host: '127.0.0.1', port: ports[i] };
        manager.updateNetworkPolicy({ proxy, cert });
        await dispatcher?.close();
        dispatcher = createProxyDispatcher(proxy, [cert]);
        setGlobalDispatcher(dispatcher);
    }
    async function reconnect() {
        const status = await manager.reconnectServer('test');
        expect(status).toMatchObject({ success: true });
        const raw = manager.getMCPToolSet();
        const scope = mainScope(
            raw,
            user,
            'A',
            ['test'],
            [],
            () => true,
            async () => true
        );
        const { catalog } = bindCatalog(raw, scope, new Set(['test__whoami']));
        return () => catalog.test__whoami.execute({});
    }
    const verify = async (call: () => Promise<unknown>) => expect(await call()).toMatchObject({ content: [{ text: user }] });
    try {
        await rotate(0, first.cert);
        const one = await reconnect();
        await verify(one);
        await verify(one);
        user = 'U2';
        invalidateMcpCredentials('test');
        expect(one).toThrow('SCOPE_DENIED');
        const two = await reconnect();
        await verify(two);
        await rotate(1, first.cert);
        expect(two).toThrow('SCOPE_DENIED');
        const rerouted = await reconnect();
        await verify(rerouted);
        const before = routeCounts[1];
        host.setSecureContext(second);
        await rotate(1, second.cert);
        expect(rerouted).toThrow('SCOPE_DENIED');
        const last = await reconnect();
        await verify(last);
        expect(routeCounts[0]).toBeGreaterThan(0);
        expect(before).toBeGreaterThan(0);
        expect(routeCounts[1]).toBeGreaterThan(before);
        expect(accounts).toEqual(['U1', 'U1', 'U2', 'U2', 'U2']);
        expect({ opens, lists, tokenMismatch }).toEqual({ opens: 4, lists: 4, tokenMismatch: 0 });
        removed = true;
        events!.write('event: message\ndata: ' + JSON.stringify({ jsonrpc: '2.0', method: 'notifications/tools/list_changed' }) + '\n\n');
        await vi.waitFor(() => expect(lists).toBe(5));
        expect(last).toThrow('SCOPE_DENIED');
        expect(manager.getMCPToolSet()).toEqual({});
        expect(accounts.length).toBe(5);
        if (process.env.G1_RECORD === '1')
            writeFileSync(
                'shared/mcp-p0/ts-rotation.json',
                JSON.stringify({ opens, lists, accounts, tokenMismatch, routeCounts, beforeTlsRotation: before }, null, 2) + '\n'
            );
    } finally {
        config.mockRestore();
        await manager.stopAll();
        setGlobalDispatcher(transport);
        await dispatcher?.destroy();
        host.closeAllConnections();
        host.close();
        for (const p of proxies) p.close();
    }
}, 15000);

import { afterEach, expect, it, vi } from 'vitest';
import { createServer } from 'node:http';
import { mcpClientManager as manager } from './mcp-client';
import { mcpMemorySearch } from './mcpMemory';
import { mcpWebFetch, mcpWebSearch } from './tools/mcpWeb';

vi.mock('./headless/electron-shim', () => ({ app: { getPath: () => process.cwd() } }));
vi.mock('./mcp-oauth-service', () => ({}));
vi.mock('./agentPlugins', () => ({}));
vi.mock('./database-sqlite', () => ({
    databaseService: { getSettings: () => ({ settingsData: JSON.stringify(settings) }) },
}));

const settings = { memory: { source: 'mcp', mcpServer: 'test' }, webSearch: { engine: 'mcp', mcpServer: 'test' } };
const servers = Reflect.get(manager, 'servers');
const text = (value: string) => ({ content: [{ type: 'text', text: value }] });
function connect() {
    const tools = ['memory_search', 'web_search', 'web_fetch', 'delete_web_search'].map(name => ({ name, inputSchema: { type: 'object' } }));
    const callTool = vi.fn(async ({ name }: { name: string }) => text(name));
    servers.set('test', { name: 'test', initialized: true, tools, client: { callTool } });
    return { tools, callTool };
}
afterEach(() => {
    servers.clear();
    settings.memory.mcpServer = 'test';
});

it('routes only the configured reads through the real policy and SDK boundary', async () => {
    const { tools, callTool } = connect();
    expect(await mcpMemorySearch('test', 'tea', 2)).toEqual([{ id: 'mcp-0', content: 'memory_search' }]);
    callTool.mockResolvedValueOnce(text('[{"url":"https://example.test","title":"result"}]'));
    expect(await mcpWebSearch('test', 'tea', 2)).toMatchObject([{ title: 'result' }]);
    expect(await mcpWebFetch('test', 'https://example.test')).toBe('web_fetch');
    await expect(manager.callTool('test', 'memory_search', {})).rejects.toThrow('SCOPE_DENIED');
    await expect(manager.callConfiguredRead('test', tools[3], {}, 'search')).rejects.toThrow('SCOPE_DENIED');
    settings.memory.mcpServer = 'other';
    await expect(mcpMemorySearch('test', 'tea', 2)).rejects.toThrow('SCOPE_DENIED');
    expect(callTool).toHaveBeenCalledTimes(3);
});

it('discards late memory results after a settings change and never retries without the folder', async () => {
    const { tools, callTool } = connect();
    Object.assign(tools[0].inputSchema, { properties: { projectPath: { type: 'string' } } });
    callTool.mockImplementationOnce(async () => {
        settings.memory.mcpServer = 'other';
        return text('stale');
    });
    await expect(mcpMemorySearch('test', 'tea', 2, 1000, { projectFolder: '/project' })).rejects.toThrow('STALE_CONTEXT');
    expect(callTool).toHaveBeenCalledTimes(1);
});

it('pins the configured read to the Go snapshot and rejects a reply after reconnect', async () => {
    const { tools } = connect();
    const state = (seq: number) => ({ seq, servers: [{ name: 'test', initialized: true, tools }] });
    const requests: unknown[] = [];
    const bridge = createServer(async (req, res) => {
        let body = '';
        for await (const chunk of req) body += chunk;
        requests.push(JSON.parse(body));
        res.end(JSON.stringify({ result: text('page'), state: state(requests.length) }));
    });
    await new Promise<void>(resolve => bridge.listen(0, '127.0.0.1', resolve));
    try {
        const address = bridge.address();
        if (!address || typeof address === 'string') throw Error('missing loopback port');
        manager.useGoServer(`http://127.0.0.1:${address.port}`, 'test');
        manager.applyGoState(state(1));
        expect(await mcpWebFetch('test', 'https://example.test')).toBe('page');
        expect(requests[0]).toMatchObject({ op: 'configuredRead', seq: 1, serverName: 'test', toolName: 'web_fetch', args: { url: 'https://example.test' } });
        await expect(mcpWebFetch('test', 'https://example.test')).rejects.toThrow('STALE_CONTEXT');
    } finally {
        bridge.close();
        Reflect.set(manager, 'goMCP', null);
        Reflect.set(manager, 'goSeq', 0);
        Reflect.set(manager, 'servers', servers);
    }
});

import { it, expect } from 'vitest';
import { MockLanguageModelV3 } from 'ai/test';
import { WebSocketServer } from 'ws';
import { once } from 'node:events';
import { execFile } from 'node:child_process';
import { createInterface } from 'node:readline';
import { resolve } from 'node:path';
import { promisify } from 'node:util';
import { reviewEvidence } from './advisor';
import { iabNativeHost } from './iab-native-host';

it.runIf(process.env.G2_DESKTOP === '1')(
    'C07/08/11/16/40 isolated desktop delegation',
    async () => {
        const ws = new WebSocketServer({ host: '127.0.0.1', port: 0 });
        await once(ws, 'listening');
        const address = ws.address();
        if (!address || typeof address === 'string') throw Error('no loopback socket');
        const connected = once(ws, 'connection');
        const host = promisify(execFile)(resolve('g2-host.test.exe'), ['-test.run=^TestAdvisorSocket$', '-test.v'], {
            env: { ...process.env, G3_PORT: String(address.port) },
            timeout: 50000,
        });
        try {
            const tickets = new Promise<Record<string, string>>((ok, fail) => {
                createInterface({ input: host.child.stdout! })
                    .on('line', line => {
                        if (line.startsWith('tickets ')) ok(JSON.parse(line.slice(8)));
                    })
                    .on('close', () => fail(Error('no tickets')));
            });
            const [ids, [socket]] = await Promise.all([tickets, connected]);
            iabNativeHost.attach(socket);
            async function run(id: string, ...actions: string[]) {
                const model = new MockLanguageModelV3({
                    provider: 'alma.local',
                    modelId: 'offline-script',
                    doGenerate: async opts => {
                        const raw = JSON.stringify(opts.prompt);
                        expect(raw).not.toMatch(/merge_pr|child-|hidden-history|ticket|Bash/);
                        expect(raw).not.toContain(id === 'B' ? 'A_ONLY' : 'B_ONLY');
                        expect(opts.prompt).toHaveLength(1);
                        const input = JSON.parse(rawPrompt(opts.prompt));
                        expect(input.project).toBe(id === 'B' ? 'B' : 'A');
                        expect(input.active).toEqual(id === 'snapshot' || id === 'empty' ? [] : ['code', 'diff', 'ci'].filter(k => !(k in input.evidence)));
                        expect((opts.tools ?? []).map(t => t.name)).toEqual(input.active);
                        const action = actions.shift()!;
                        const final = action === 'finish' || action === 'concern';
                        return {
                            content: final
                                ? [{ type: 'text', text: action }]
                                : [{ type: 'tool-call', toolCallId: '1', toolName: action, input: id === 'foreign' ? '{"project":"B"}' : '{}' }],
                            finishReason: { unified: final ? 'stop' : 'tool-calls', raw: undefined },
                            warnings: [],
                            usage: {
                                inputTokens: { total: 1, noCache: 1, cacheRead: undefined, cacheWrite: undefined },
                                outputTokens: { total: 1, text: 1, reasoning: undefined },
                            },
                        };
                    },
                });
                return reviewEvidence(ids[id], model, AbortSignal.timeout(15000));
            }
            expect((await run('snapshot', 'finish')).locations).toHaveLength(3);
            expect((await run('empty', 'finish')).conclusion).toBe('inconclusive');
            for (const id of ['revoked', 'changed']) await expect(run(id, 'finish')).rejects.toThrow('STALE_CONTEXT');
            await expect(run('sibling', 'merge_pr')).rejects.toThrow('SCOPE_DENIED');
            for (const op of ['Bash', 'script', 'proxy', 'delegate', 'http', 'foreign']) {
                await expect(run(op, op === 'foreign' ? 'ci' : op)).rejects.toThrow('SCOPE_DENIED');
            }
            const reports = await Promise.all(['A', 'B'].map(id => run(id, 'code', 'diff', 'ci', 'concern')));
            for (const [i, r] of reports.entries()) {
                expect(r.conclusion).toBe('concern');
                expect(r.locations).toHaveLength(3);
                expect(r.locations.every(p => p.startsWith('AB'[i] + '/repo/pr/128@h1'))).toBe(true);
            }
        } finally {
            for (const socket of ws.clients) socket.terminate();
            ws.close();
            await host;
        }
    },
    55000
);

function rawPrompt(prompt: unknown) {
    const text = (prompt as { content: { text: string }[] }[])[0].content[0].text;
    return text.slice(text.indexOf('\n') + 1);
}

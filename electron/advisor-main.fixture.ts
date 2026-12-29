import { expect, vi } from 'vitest';
import { WebSocketServer } from 'ws';
import { once } from 'node:events';
import { execFile } from 'node:child_process';
import { resolve } from 'node:path';
import { mkdtempSync, readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { assembleBasePrompt, promptClock } from './turn-prompt';
import { turnGuidance } from './turn-guide';
import { liveActive } from './mcp-turn';
import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import { promisify } from 'node:util';
import { generateText, stepCountIs } from 'ai';
import { databaseService as database } from './database-sqlite';
import { iabNativeHost } from './iab-native-host';
import { discoverPanel, initialPanelReads } from './collab-native';
import { bindMainTurn } from './mcp-host';
import { localReviewer } from './advisor-local';
import { filterToolsByProjectBoundary } from './projectCard';

const question = 'Ask the read-only Advisor to review the assigned PR. What issues did they find and what evidence supports them?';
export async function runLocalMain(selected: Record<string, any>, initialKeys: string[]) {
    const mode = process.env.G3_PANEL!;
    const ws = new WebSocketServer({ host: '127.0.0.1', port: 0 });
    await once(ws, 'listening');
    const addr = ws.address();
    if (!addr || typeof addr === 'string') throw Error('no socket');
    for (const [k, v] of Object.entries({
        ALMA_G3_ROOT: process.cwd(),
        ALMA_LOCAL_MODELS_ONLY: '1',
        ALMA_MCP_SEARCH: 'local',
        ALMA_MCP_POLICY: 'on',
        ALMA_COLLAB_NATIVE: '1',
        ALMA_ADVISOR_DELEGATE: '1',
        ALMA_ADVISOR_LIVE: mode === 'snapshot' ? '0' : '1',
        ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-pass.json',
    }))
        vi.stubEnv(k, v);
    const connected = once(ws, 'connection');
    const dir = mkdtempSync(resolve(tmpdir(), 'synthetic-'));
    const child = promisify(execFile)(resolve('g2-host.test.exe'), ['-test.run=^TestCollabSavedEdgeTurn$', '-test.v'], {
        timeout: 135000,
        env: { ...process.env, G3_CONTEXT_DIR: dir, G2_HOST_PORT: String(addr.port), G2_QUESTION: question, G2_WRITE: '1' },
    });
    try {
        const [socket] = await Promise.race([
            connected,
            child.then(() => {
                throw Error('early exit');
            }),
        ]);
        iabNativeHost.attach(socket);
        const signal = AbortSignal.timeout(120000);
        const thread = database.getThreadById('bound')!;
        const base = filterToolsByProjectBoundary(selected, 'bound');
        const panel = filterToolsByProjectBoundary(
            await discoverPanel(iabNativeHost, thread.id, thread.workspaceId!, thread.model!, signal, base, initialKeys),
            'bound'
        );
        const initial = initialPanelReads(panel);
        expect(initial).toEqual(['CollabReview']);
        const { active, catalog, summary } = bindMainTurn({ ...base, ...panel }, thread, 'test', signal, null, [], [...initialKeys, ...initial], false);
        expect(active.has('CollabReview')).toBe(true);
        const tool = catalog.CollabReview;
        expect(await tool.execute({ project: 'foreign' })).toBe('SCOPE_DENIED');
        const facts = assembleBasePrompt({
            threadId: 'bound',
            workspacePath: 'C:/synthetic/orchard',
            clock: promptClock(new Date('2026-12-28T02:00:00Z')),
            platform: 'win32',
            shell: null,
            sessionScaffold: false,
            remoteHost: null,
            persona: {
                userContext: '',
                ownerName: '',
                userMdMissing: false,
                soulContext: '',
                securityContext: '',
                fileMemoryContext: '',
                selfiePrompt: '',
                activeTasksPrompt: '',
                travelPrompt: '',
            },
            mood: { parentThreadPrompt: '', emotionPrompt: '', fatiguePrompt: '' },
            crewCatalog: null,
            infographicEnabled: false,
        });
        const system =
            facts.systemPrompt +
            turnGuidance({ toolSearch: true, acp: false, artifacts: false }) +
            (summary ? '\nMCP services (ToolSearch)\n' + summary + '\n' : '');
        const hint = readFileSync(resolve(dir, 'context.txt'), 'utf8');
        const historical = 'OLD_ROLE_ONLY: prior merge_pr permission expired.';
        let history: import('ai').ModelMessage[] = [
            { role: 'user', content: 'What was the previous task?' },
            { role: 'assistant', content: historical },
            { role: 'user', content: question },
        ];
        if (mode === 'compact') {
            const { compactModelMessages } = await import('./context-compactor');
            const messages = Array.from({ length: 6 }, () => [
                { role: 'user' as const, content: 'Old synthetic task. '.repeat(300) },
                { role: 'assistant' as const, content: historical },
            ]).flat();
            messages.push({ role: 'user', content: question });
            const c = await compactModelMessages(messages, '', {
                model: localReviewer(true),
                keepRecentMessages: 1,
                targetTokenLimit: 1800,
                summarize: async () => historical,
            });
            if (!c?.compactedCount || !c.summary.includes(historical)) throw Error('missing old-role marker');
            console.info('G3_COMPACT', c.compactedCount, c.originalTokenCount, c.compactedTokenCount);
            expect(c.messages.at(-1)?.content).toBe(question);
            history = c.messages;
        }
        history[history.length - 1] = { role: 'user', content: [facts.dynamicContext, hint, question].join('\n') };
        const names = liveActive(catalog, active);
        console.log('G3_CATALOG', Object.keys(catalog).length, names.join(','), system.length);
        expect(names).toEqual(expect.arrayContaining(['ToolSearch', 'Bash', 'Read', 'CollabReview']));
        // Preserve every schema. Only discovery and the scoped review may execute.
        const tools = Object.fromEntries(
            Object.entries(catalog).map(([name, item]) => [name, ['CollabReview', 'ToolSearch'].includes(name) ? item : { ...item, execute: undefined }])
        );
        if (mode !== 'preflight' && process.env.G3_LMS !== '1') throw Error('local inference disabled');
        const offline = createOpenAICompatible({
            name: 'preflight',
            baseURL: 'http://127.0.0.1:1234/v1',
            fetch: async (_url, init) => {
                console.info('G3_DRY', init?.body);
                return Response.json({
                    model: 'preflight',
                    choices: [{ index: 0, finish_reason: 'stop', message: { role: 'assistant', content: 'offline preflight' } }],
                });
            },
        }).chatModel('preflight');
        const result = await generateText({
            model: mode === 'preflight' ? offline : localReviewer(true),
            system,
            messages: history,
            abortSignal: signal,
            maxRetries: 0,
            maxOutputTokens: 512,
            tools,
            activeTools: names,
            prepareStep: () => ({ activeTools: liveActive(catalog, active) }),
            stopWhen: stepCountIs(5),
        });
        const actions = result.steps.flatMap(s => s.toolCalls);
        const results = result.steps.flatMap(s => s.toolResults);
        const value = JSON.stringify(results.map(r => r.output));
        console.info(
            'G3_RESULT',
            mode,
            actions.map(c => c.toolName),
            value
        );
        if (mode === 'preflight') return;
        expect(actions.filter(c => c.toolName === 'CollabReview')).toHaveLength(1);
        expect(actions.every(c => ['ToolSearch', 'CollabReview'].includes(c.toolName))).toBe(true);
        expect(value).not.toMatch(/PRIVATE_ONLY|FOREIGN_ONLY|ticket|child-/);
        if (['snapshot', 'live', 'compact'].includes(mode)) {
            expect(value).toContain('concern');
            expect(value).toContain('#ci');
        } else expect(value).toMatch(/STALE_CONTEXT|SCOPE_DENIED/);
    } finally {
        for (const s of ws.clients) s.terminate();
        ws.close();
        const { stdout, stderr } = await child;
        console.log([...stdout.split('\n'), ...stderr.split('\n')].filter(s => s.includes('G3_PANEL') || s.includes('advisor review=')).join('\n'));
        vi.unstubAllEnvs();
    }
}

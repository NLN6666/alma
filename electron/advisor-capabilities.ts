import { AsyncLocalStorage } from 'node:async_hooks';
import { randomUUID } from 'node:crypto';
import { jsonSchema, type ToolSet } from 'ai';
import { recordOf } from './mcp-turn';
import { digest } from './mcp-policy';
import { healToolInput } from './tools/toolCallRepair';
import { requestToolApproval } from './tool-approval';
import { filterToolsByProjectBoundary } from './projectCard';
import { toolHooksContext } from './tools/toolHooks';
import { runWithWorkspace } from './tools/utils';
import { redactAdvisorText } from './advisor-watch';

export interface AdvisorToolGrant {
    threadId: string;
    profileId: string;
    name: string;
    keys: readonly string[];
}

export interface AdvisorWireTool {
    name: string;
    description?: string;
    inputSchema: object;
}

export interface AdvisorBridge {
    base: string;
    secret: string;
}

type ToolSource = { threadId: string } & (
    | { catalog: ToolSet; workspace: string | null; bindMcp: (keys: string[], signal: AbortSignal) => ToolSet }
    | { bridge: AdvisorBridge; session: string; tools: AdvisorWireTool[] }
);

// The model cannot supply a thread, session handle, catalog or profile identity.
// A review gets only the capabilities captured by its own turn's dispatcher.
const sources = new AsyncLocalStorage<ToolSource & { reserved: Set<string> }>();
export function withAdvisorSource<T>(source: ToolSource, fn: () => T): T {
    return sources.run({ ...source, reserved: new Set() }, fn);
}

const builtins = ['Read', 'Grep', 'Glob', 'Write', 'Edit', 'Bash'];
const mcpKey = /^[a-zA-Z0-9_-]+__[a-zA-Z0-9_-]+$/;
const denied = () => new Error('SCOPE_DENIED');

async function invokeGo(source: Extract<ToolSource, { bridge: AdvisorBridge }>, profileId: string, name: string, args: unknown, signal: AbortSignal) {
    const { base, secret } = source.bridge;
    if (!secret || !/^http:\/\/127\.0\.0\.1:\d+$/.test(base)) throw denied();
    const response = await fetch(base + '/__alma_go/advisors/tool', {
        method: 'POST', signal, redirect: 'error',
        headers: { 'Content-Type': 'application/json', 'X-Alma-Go-Secret': secret },
        body: JSON.stringify({ session: source.session, threadId: source.threadId, profileId, name, args }),
    });
    if (!response.ok) throw denied();
    const result = await response.json() as { output?: unknown };
    if (typeof result.output !== 'string') throw denied();
    return result.output;
}

export async function advisorTools(grant: AdvisorToolGrant, sessionId: string, signal: AbortSignal, current: () => Promise<boolean>): Promise<ToolSet | undefined> {
    const source = sources.getStore();
    if (!source || source.threadId !== grant.threadId || signal.aborted) return;
    const keys = [...new Set(grant.keys)].filter(k => builtins.includes(k) || mcpKey.test(k));
    const mcp = keys.filter(k => !builtins.includes(k));
    const localMcp = 'catalog' in source && mcp.length ? source.bindMcp(mcp, signal) : {};
    const tools: ToolSet = Object.create(null);
    let remaining = 4;
    for (const name of keys) {
        const builtin = builtins.includes(name);
        const wire = 'tools' in source ? source.tools.find(t => t.name === name) : undefined;
        const local = 'catalog' in source && Object.hasOwn(source.catalog, name) ? (builtin ? source.catalog[name] : localMcp[name]) : undefined;
        if (!wire && (!local?.execute || (builtin ? !('workspace' in source && source.workspace) : !recordOf(local)))) continue;
        const allowed = async () => !signal.aborted && !!filterToolsByProjectBoundary({ [name]: local ?? wire }, grant.threadId)[name] && await current();
        if (!(await allowed())) continue;
        tools[name] = {
            description: wire?.description ?? local?.description,
            inputSchema: wire ? jsonSchema(wire.inputSchema) : local!.inputSchema,
            execute: async (args: unknown) => {
                const text = JSON.stringify(args);
                if (remaining-- <= 0 || !text || Buffer.byteLength(text) > 16_384 || text.includes('alma-secret:') || !(await allowed())) throw denied();
                if (local && !['Read', 'Glob', 'Grep'].includes(name)) {
                    // Preserve the reservation across all reviewers of this turn,
                    // including when a tool was sent but its response was lost.
                    const schema = recordOf(local)?.raw.inputSchema;
                    const normalized = schema ? healToolInput(schema, args).input : args;
                    const canonical = JSON.stringify(normalized, (_, v) =>
                        v && typeof v === 'object' && !Array.isArray(v)
                            ? Object.fromEntries(Object.keys(v).sort().map(k => [k, v[k]])) : v);
                    const fingerprint = digest([name, canonical]);
                    if (source.reserved.has(fingerprint)) throw denied();
                    source.reserved.add(fingerprint);
                }
                // MCP approval is performed on the final validated arguments by its
                // owning dispatcher. Never substitute a generic approval for it.
                if (builtin) {
                    const approval = await requestToolApproval({
                        source: 'ptc', threadId: grant.threadId, title: `Advisor · ${grant.name} · ${name}`,
                        type: 'danger', message: redactAdvisorText(text), abortSignal: signal, timeoutMs: 60_000,
                        metadata: { toolName: name, advisorId: grant.profileId },
                    });
                    if (!approval.approved || !(await allowed())) throw denied();
                }
                try {
                    const result = 'bridge' in source ? await invokeGo(source, grant.profileId, name, args, signal) :
                        await toolHooksContext.runWithContext({ threadId: grant.threadId, messageId: '', sessionId, source: 'advisor', toolCatalog: keys, visionInput: false }, () => {
                            const run = () => local!.execute!(args, { toolCallId: randomUUID(), messages: [], abortSignal: signal, context: undefined });
                            return source.workspace ? runWithWorkspace(source.workspace, run, null) : run();
                        });
                    if (!(await allowed())) throw denied();
                    const output = typeof result === 'string' ? result : JSON.stringify(result ?? null);
                    return redactAdvisorText(output).slice(0, 16_384);
                } catch {
                    // A provider, command or MCP error may include credentials.
                    throw denied();
                }
            },
        };
    }
    return Object.keys(tools).length ? tools : undefined;
}

import { describe, invocation, visible, type Grant, type Scope, type RecordInfo } from './mcp-policy';
import { LocalIndex, summary } from './tools/localSearch';
import { unavailableInP3 } from './mcp-stage';
import { panelAlternatives, panelBuiltins, spentReviews } from './mcp-stage';

const recordKey = Symbol.for('alma.mcpRecord');
const currentKey = Symbol.for('alma.mcpCurrent');
const metaKey = Symbol.for('alma.mcpTool');
export { unavailableInP3 };

export function unversionedTools<T>(tools: Record<string, T>) {
    return Object.fromEntries(
        Object.entries(tools).filter(
            ([name, item]) =>
                !unavailableInP3(name) &&
                name !== 'ToolSearch' &&
                !name.includes('__') &&
                !['mcp_list_resources', 'mcp_read_resource'].includes(name) &&
                !(item as any)?.[metaKey] &&
                !recordOf(item)
        )
    );
}
// Stored tool parts have no authenticated scope or revision. Keep the user's
// transcript intact, but do not replay those capabilities into another turn.
export function withoutUnscopedMcp<T extends { parts?: unknown[] }>(messages: T[]): T[] {
    return messages.map(message => {
        if (!Array.isArray(message.parts)) return message;
        const parts = message.parts.filter(part => {
            const p = part as { type?: string; toolName?: string } | null;
            const name = p?.type === 'dynamic-tool' ? p.toolName : typeof p?.type === 'string' && p.type.startsWith('tool-') ? p.type.slice(5) : undefined;
            return typeof name !== 'string' || (!unavailableInP3(name) && name !== 'ToolSearch' && !name.includes('__') && !['mcp_list_resources', 'mcp_read_resource'].includes(name));
        });
        return parts.length === message.parts.length ? message : { ...message, parts };
    });
}
type Catalog = Record<string, any>;
export const recordOf = (tool: any): RecordInfo | undefined => tool?.[recordKey];
const state = new WeakMap<object, { active: Set<string>; allowed: (name: string) => boolean; current: () => boolean }>();
export function liveActive(catalog: Catalog, requested: Iterable<string>) {
    const turn = state.get(catalog.ToolSearch ?? catalog);
    if (!turn) return [...requested].filter(n => Object.hasOwn(catalog, n) && !recordOf(catalog[n]) && !unavailableInP3(n));
    if (!turn.current()) return [];
    return [...new Set([...requested, ...turn.active])].filter(n => turn.allowed(n) && (!recordOf(catalog[n]) || turn.active.has(n)));
}
export function bindCatalog(catalog: Catalog, scope: Scope, active: Set<string>, budget = { bytes: 32768, count: 3 }) {
    const binding = () => JSON.stringify([scope.principal, scope.role, scope.workspace, scope.policyRevision, scope.expiresAt]);
    const original = binding();
    const current = () => scope.current() && original === binding() && (scope.expiresAt === undefined || scope.expiresAt > Date.now());
    const grants = new Map(scope.grants);
    const result: Catalog = {};
    const inScope = (name: string) => {
        const item = catalog[name];
        const record = recordOf(item);
        if (!Object.hasOwn(catalog, name) || !item) return false;
        if (!record) return (!unavailableInP3(name) || panelBuiltins.get(item) === name) && !item[metaKey] && (scope.role === 'main' || name === 'ToolSearch');
        return grants.get(record.key) === scope.grants.get(record.key) && item[currentKey](scope.workspace) && visible(scope, record, true);
    };
    const allowed = (name: string) => current() && inScope(name);
    const valid = current();
    for (const [name, item] of Object.entries(catalog)) {
        if (!valid || !inScope(name)) continue;
        if (!recordOf(item) && name !== 'ToolSearch' && !panelBuiltins.has(item)) {
            result[name] = item;
            continue;
        }
        result[name] = {
            ...item,
            execute: (args: unknown, options?: { abortSignal?: AbortSignal }) => {
                if (panelAlternatives.get(item)?.blocked(args)) throw Error('SCOPE_DENIED');
                if (!allowed(name) || ((recordOf(item) || panelBuiltins.has(item)) && !active.has(name))) throw Error('SCOPE_DENIED');
                const parent = invocation.getStore();
                if (parent) throw Error('SCOPE_DENIED');
                const signal =
                    scope.signal && options?.abortSignal ? AbortSignal.any([scope.signal, options.abortSignal]) : (scope.signal ?? options?.abortSignal);
                return invocation.run({ scope, name, signal, bound: () => allowed(name) }, async () => {
                    const output = await item.execute(args, options);
                    // A hook may yield after the SDK replied. Recheck before handing data to the provider.
                    if (output?.__mcp_error && output.message === 'OUTCOME_UNKNOWN') return { __mcp_error: true, message: 'OUTCOME_UNKNOWN' };
                    if (!allowed(name)) throw Error('STALE_CONTEXT');
                    return output;
                });
            },
        };
    }
    // The in-flight invocation retains its binding. Discovery cannot
    // re-advertise the foreground turn's consumed delegation.
    const discoverable = (name: string) => inScope(name) && !spentReviews.has(catalog[name]);
    state.set(result.ToolSearch ?? result, { active, allowed: discoverable, current });
    const rows = Object.entries(result)
        .filter(([name]) => name !== 'ToolSearch')
        .map(
            ([name, item]) =>
                recordOf(item) ??
                describe(
                    name.startsWith('plugin--') ? name.split('--')[1] : '',
                    name,
                    { name, description: item.description, inputSchema: item.inputSchema?.jsonSchema ?? {} },
                    name.startsWith('plugin--') ? 'plugin' : 'builtin',
                    panelBuiltins.has(catalog[name]) ? (name === 'CollabSearch' ? 'SEARCH' :
                        ['CollabReview','CollabContext','CollabRead','CollabReadWorkspace'].includes(name) ? 'READ' :
                        ['CollabComment','CollabWorkspaceComment','CollabUpload'].includes(name) ? 'CREATE' :
                        ['CollabChecklist','CollabSetPolicy'].includes(name) ? 'UPDATE' : 'EXECUTE') : undefined
                )
        );
    let index: LocalIndex | undefined;
    const activate = (names: string[]) => {
        if (process.env.ALMA_MCP_ACTIVATION === 'off') return;
        for (const name of names.slice(0, 3)) if (allowed(name) && discoverable(name)) active.add(name);
    };
    scope.discovery = {
        rows,
        allowed: name => current() && discoverable(name),
        activate,
        search: input => {
            index ??= new LocalIndex(rows, scope);
            // No yield between checking the scope and filtering the snapshot.
            const live = current();
            const answer = index.search(input, name => live && discoverable(name) &&
                (!panelAlternatives.get(catalog[name])?.preferNative || !!input.server?.length || input.query.trim().toLowerCase() === name.toLowerCase()),
                budget.bytes, process.env.ALMA_MCP_ACTIVATION === 'off' ? 0 : budget.count);
            activate(answer.tools.map(t => t.id));
            return answer;
        },
    };
    return { catalog: result, allowed, summary: result.ToolSearch && process.env.ALMA_MCP_SUMMARY !== 'off' ?
        summary(rows.filter(row => !panelAlternatives.get(catalog[row.apiName])?.preferNative)) : '' };
}

export function mainScope(
    catalog: Catalog,
    threadId: string,
    workspace: string,
    servers: readonly string[],
    pinned: readonly string[],
    current: () => boolean,
    approve: (record: RecordInfo, ...args: Parameters<NonNullable<Grant['approve']>>) => Promise<boolean>
): Scope {
    const grants = new Map<string, Grant>();
    for (const [name, item] of Object.entries(catalog)) {
        const r = recordOf(item);
        if (!r || (!servers.includes(r.server) && !pinned.includes(name))) continue;
        // Unknown third party effects require an explicit one-shot decision, even in auto mode.
        grants.set(r.key, {
            revision: r.revision,
            effect: {},
            target: args => JSON.stringify(args).length <= 4096,
            approve: (args, signal) => approve(r, args, signal),
        });
    }
    return { principal: threadId, role: 'main', workspace, policyRevision: 'node-v1', grants, current, audit: entry => console.info('[MCP decision]', entry) };
}

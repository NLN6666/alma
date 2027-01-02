import { jsonSchema } from 'ai';
import { fromJSONSchema } from 'zod';
import { createHash } from 'node:crypto';
import panelSpecs from '../server-go/internal/paneltools/catalog.json';
import reviewSpecs from '../server-go/internal/paneltools/review.json';
import panelInstructions from '../server-go/internal/paneltools/instructions.json';
import { advisorEnabled, panelAlternatives, panelBuiltins, panelEnabled, spentReviews } from './mcp-stage';
import { invocation } from './mcp-policy';

const specs = { ...panelSpecs, ...reviewSpecs };

type Host = {
    isConnected(): boolean;
    request(op: string, body: unknown, signal?: AbortSignal): Promise<{ status: number; body: unknown }>;
};

type PanelBinding = {
    ref: string;
    tools: string[];
    endpoint?: string;
    account?: string;
    project?: string;
    scope?: string;
    projects?: string[] | null;
    task?: string;
    initial?: string;
    production?: boolean;
    advisorModel?: string;
};

function parsePanelBinding(raw: unknown, production: boolean): PanelBinding | undefined {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return;
    const body = raw as Record<string, unknown>;
    const { ref, tools, endpoint, account, project, scope, projects, task } = body;
    if (typeof ref !== 'string' || !ref ||
        (body.production !== undefined && typeof body.production !== 'boolean') ||
        (body.production === true) !== production ||
        !Array.isArray(tools) || !tools.includes('CollabContext') ||
        tools.some(name => typeof name !== 'string' || !Object.hasOwn(specs, name))) return;
    for (const key of ['endpoint', 'account', 'project', 'scope', 'task', 'initial', 'advisorModel']) {
        if (body[key] !== undefined && typeof body[key] !== 'string') return;
    }
    // An empty list from the Go desktop is JSON null. Neither shape grants membership.
    if (projects != null && (!Array.isArray(projects) || projects.some(id => typeof id !== 'string'))) return;
    if (production && (!account || !endpoint || new Set(tools).size !== tools.length ||
        (scope !== 'workspace' && (scope !== 'node' || !project || !task)) ||
        tools.some(name => {
            const toolScope = specs[name as keyof typeof specs].scope;
            return toolScope === 'workspace' ? scope !== 'workspace' : toolScope !== 'both' && scope !== 'node';
        }))) return;
    return body as PanelBinding;
}

function projectRead(name: string) {
    return name === 'CollabSearch' || name === 'CollabReadWorkspace';
}

function isInitiallyActive(name: string, scope: string | undefined, initial: string | undefined, ordinaryProduction: boolean): boolean {
    if (ordinaryProduction && (scope === 'node' ? name === 'CollabRead' || projectRead(name) : name === 'CollabReadWorkspace')) return true;
    if (initial === undefined) return name === 'CollabContext' || name === 'CollabSearch';
    return name === initial && (scope === 'node'
        ? name === 'CollabReview' || name === 'CollabRead' || name === 'CollabContext'
        : scope === 'workspace' && name === 'CollabSearch');
}

// Covers a lost host socket after a successful desktop write.
const uncertain = new Map<string, { scope: string; busy: boolean }>();
const initialReads = new WeakSet<object>();
const productionInstructions = new WeakMap<object, string>();

async function boundProductionReview(
    request: (tool: string, args: unknown) => ReturnType<Host['request']>,
    activeModel: typeof import('./collab-production').activeCollabModel,
    advisor: string,
    signal: AbortSignal,
    valid: () => boolean
) {
    try {
        const selected = await activeModel(advisor, signal);
        if (!selected || !valid()) return 'SCOPE_DENIED';
        const reply = await request('CollabReview', {});
        const snapshot = reply.body as { ticket?: unknown; advisorModel?: unknown; evidence?: unknown } | null;
        if (reply.status !== 200 || !valid() || typeof snapshot?.ticket !== 'string' || !snapshot.ticket ||
            snapshot.advisorModel !== advisor || typeof snapshot.evidence !== 'string') return 'SCOPE_DENIED';
        const check = async (phase: 'before' | 'after') => {
            if (!valid()) return false;
            const checked = await request('review-check', { ticket: snapshot.ticket, phase });
            return checked.status === 200 && (checked.body as { valid?: unknown } | null)?.valid === true && valid();
        };
        const { runProductionReview } = await import('./collab-advisor');
        if (!(await check('before'))) return 'SCOPE_DENIED';
        const result = await runProductionReview(advisor, snapshot.evidence, signal, selected.revision);
        if (!result) return 'SCOPE_DENIED';
        return (await check('after')) && (await activeModel(advisor, signal))?.revision === selected.revision && valid()
            ? { source: 'Advisor', report: result.report }
            : 'STALE_CONTEXT';
    } catch {
        return 'SCOPE_DENIED';
    }
}

// Only host-discovered items surviving the caller's boundary filter qualify.
export function initialPanelReads(catalog: Record<string, any>) {
    return Object.keys(catalog).filter(name => initialReads.has(catalog[name]) && panelBuiltins.get(catalog[name]) === name);
}

export function nativePanelInstructions(catalog: Record<string, any>): string {
    for (const name of ['CollabReview', 'CollabRead', 'CollabReadWorkspace', 'CollabContext', 'CollabSearch']) {
        const item = catalog[name];
        if (panelBuiltins.get(item) === name) return productionInstructions.get(item) ?? '';
    }
    return '';
}

export async function discoverPanel(
    host: Host,
    thread: string,
    workspaceId: string,
    model: string,
    signal: AbortSignal,
    catalog?: Record<string, any>,
    pinned: readonly string[] = [],
    production?: { advisorAllowed(model: string): boolean }
) {
    const tools: Record<string, any> = {};
    const prod = production && await import('./collab-production');
    const enabled = prod ? prod.productionPanelEnabled : panelEnabled;
    if (!thread || !workspaceId || !model || !enabled() || !host.isConnected() || signal.aborted) return tools;
    if (prod && (!(await prod.activeCollabModel(model, signal)) || !enabled() || signal.aborted)) return tools;
    const base = { thread, workspaceId, model, action: 'native' };
    const response = await host.request('collab', { ...base, tool: 'catalog', args: null, ref: '' }, signal);
    if (response.status !== 200 || signal.aborted || !enabled()) return tools;
    const binding = parsePanelBinding(response.body, !!prod);
    if (!binding) return tools;
    const advisor = binding.advisorModel ?? '';
    const advisorCurrent = () => !!prod && !!advisor && advisor === prod.advisorSelection() && !!production?.advisorAllowed(advisor);
    const reviewAuthorized = binding.tools.includes('CollabReview') && (prod
        ? binding.scope === 'node' && binding.initial === 'CollabReview' && advisorCurrent() &&
          !!(await prod.activeCollabModel(advisor, signal)) && advisorCurrent()
        : advisorEnabled());
    if (!enabled() || !host.isConnected() || signal.aborted) return tools;
    const ref = binding.ref;
    const reviewUnavailable = !!prod && (binding.initial === 'review-unavailable' || binding.initial === 'CollabReview' && !reviewAuthorized);
    const initial = reviewUnavailable ? 'CollabContext' : binding.initial;
    const ordinaryProduction = !!prod && !reviewUnavailable && initial !== 'CollabReview';
    const nodeProject = ordinaryProduction && binding.scope === 'node' && binding.tools.includes('CollabSearch') && binding.tools.includes('CollabReadWorkspace');
    const instruction = !prod ? '' : reviewUnavailable ? panelInstructions.reviewUnavailable : initial === 'CollabReview'
        ? panelInstructions.review : binding.scope === 'workspace' ? panelInstructions.workspace : nodeProject ? panelInstructions.nodeProject : panelInstructions.node;
    const methods: Record<string, string> = {
        CollabRead: 'get_task',
        CollabReadWorkspace: 'get_task',
        CollabStartTask: 'start_task',
        CollabSubmit: 'submit_task',
        CollabWorkspaceSubmit: 'submit_task',
        CollabComment: 'comment_task',
        CollabWorkspaceComment: 'comment_task',
        CollabChecklist: 'set_checklist_item',
    };
    const blocked = new Map<string, number>();
    if (catalog && binding.endpoint && binding.account) {
        for (const [name, item] of Object.entries(catalog)) {
            const a = item?.[Symbol.for('alma.panelAuthority')]?.();
            if (
                a &&
                a.workspace === workspaceId &&
                a.account === binding.account &&
                createHash('sha256').update(a.url).digest('hex') === binding.endpoint &&
                Object.values(methods).includes(a.method)
            ) {
                const equivalent = a.method === 'get_task' ? 'CollabReadWorkspace' : a.method === 'comment_task' ? 'CollabWorkspaceComment' : '';
                const copy = { ...item };
                panelAlternatives.set(copy, {
                    preferNative:
                        !pinned.includes(name) &&
                        binding.scope === 'workspace' &&
                        Array.isArray(binding.projects) &&
                        binding.projects.includes(a.project) &&
                        binding.tools.includes(equivalent),
                    blocked: args => {
                        const target = args as { projectId?: string; taskId?: string; nodeId?: string };
                        return blocked.has(JSON.stringify([a.method, target?.projectId ?? a.project, target?.taskId ?? target?.nodeId]));
                    },
                });
                catalog[name] = copy;
            }
        }
    }
    // The map belongs to one desktop reference in one turn. Do not retain
    // a settled response or reuse an approval. Refresh prevents joining older
    // reads; only writes invalidate results already in flight.
    type Flight = { request: ReturnType<Host['request']>; controller: AbortController; waiters: number };
    const pending = new Map<string, Flight>();
    let generation = 0;
    for (const name of binding.tools) {
        if (name === 'CollabReview' && !reviewAuthorized) continue;
        if (binding.scope === 'node' && projectRead(name) && !ordinaryProduction) continue;
        const spec = specs[name as keyof typeof specs];
        const validate = fromJSONSchema(spec.inputSchema as Parameters<typeof fromJSONSchema>[0]);
        const read = ['CollabReview', 'CollabContext', 'CollabSearch', 'CollabRead', 'CollabReadWorkspace'].includes(name);
        const item = {
            description: spec.description,
            inputSchema: jsonSchema(spec.inputSchema as Parameters<typeof jsonSchema>[0]),
            async execute(input: unknown) {
                const call = invocation.getStore();
                const current = () => call?.name === name && call.bound?.() && !signal.aborted && !call.signal?.aborted && host.isConnected() && enabled();
                if (!current()) throw Error('SCOPE_DENIED');
                const parsed = validate.safeParse(input);
                if (!parsed.success) return 'SCOPE_DENIED';
                const args = parsed.data;
                const target = args as { project?: string; task?: string };
                if (binding.scope === 'node' && projectRead(name) && target.project !== binding.project &&
                    !(name === 'CollabSearch' && target.project === undefined)) return 'SCOPE_DENIED';
                const route = JSON.stringify([methods[name], binding.project ?? target.project, name === 'CollabReadWorkspace' ? target.task : binding.task ?? target.task]);
                if (methods[name]) blocked.set(route, (blocked.get(route) ?? 0) + 1);
                if (name === 'CollabReview') {
                    if (binding.scope !== 'node' || binding.initial !== name) return 'SCOPE_DENIED';
                    if (prod) {
                        const valid = () => !!current() && advisorCurrent();
                        if (!valid() || spentReviews.has(item)) return 'SCOPE_DENIED';
                        spentReviews.add(item);
                        const reviewSignal = call?.signal ? AbortSignal.any([call.signal, signal]) : signal;
                        return boundProductionReview(
                            (tool, args) => host.request('collab', { ...base, ref, tool, args }, reviewSignal),
                            prod.activeCollabModel, advisor, reviewSignal, valid
                        );
                    }
                    const { runLocalReview } = await import('./advisor-local');
                    const root = process.env.ALMA_G3_ROOT;
                    const live = process.env.ALMA_ADVISOR_LIVE;
                    const valid = () => !!current() && root === process.env.ALMA_G3_ROOT && live === process.env.ALMA_ADVISOR_LIVE && advisorEnabled();
                    if (!valid() || spentReviews.has(item)) return 'SCOPE_DENIED';
                    spentReviews.add(item);
                    const reply = await host.request('collab', { ...base, ref, tool: name, args }, call?.signal ?? signal);
                    if (reply.status !== 200 || !valid()) return 'SCOPE_DENIED';
                    const report = await runLocalReview(reply.body, call?.signal ?? signal, valid);
                    return valid() ? report : 'STALE_CONTEXT';
                }
                const intent = read
                    ? ''
                    : createHash('sha256')
                          .update(JSON.stringify([thread, workspaceId, name, Object.entries(args as object).sort(([a], [b]) => a.localeCompare(b))]))
                          .digest('hex');
                const scope = JSON.stringify([model, binding.scope, binding.endpoint, binding.account, binding.project, binding.task]);
                const lookup = uncertain.get(intent);
                const guard = lookup ?? { scope, busy: true };
                if (lookup) {
                    if (lookup.scope !== scope) return 'SCOPE_DENIED';
                    if (lookup.busy || (name !== 'CollabWorkspaceComment' && name !== 'CollabWorkspaceSubmit')) return 'OUTCOME_UNKNOWN';
                    if (
                        !binding.account ||
                        !binding.endpoint ||
                        binding.scope !== 'workspace' ||
                        !Array.isArray(binding.projects) ||
                        !target.project ||
                        !binding.projects.includes(target.project)
                    )
                        return 'SCOPE_DENIED';
                    guard.busy = true;
                } else if (!read) {
                    const { requestToolApproval } = await import('./tool-approval');
                    const decision = await requestToolApproval({
                        source: 'mcp',
                        threadId: thread,
                        abortSignal: signal,
                        title: name,
                        message: JSON.stringify(args),
                        type: 'danger',
                        timeoutMs: 120000,
                    });
                    if (!decision.approved || !current()) throw Error('SCOPE_DENIED');
                    if (uncertain.has(intent)) return 'OUTCOME_UNKNOWN';
                    uncertain.set(intent, guard);
                }
                const refresh = (args as { refresh?: unknown } | null)?.refresh === true;
                if (!read) generation++;
                if (!read || refresh) pending.clear();
                const at = generation;
                const key =
                    read && !refresh && process.env.ALMA_COLLAB_REUSE === '1' && args && typeof args === 'object' && !Array.isArray(args)
                        ? JSON.stringify([name, Object.entries(args).sort(([a], [b]) => a.localeCompare(b))])
                        : '';
                let flight = key ? pending.get(key) : undefined;
                if (!flight) {
                    const controller = new AbortController();
                    const route = lookup ? { tool: 'result', resultFor: name } : { tool: name };
                    const request = host.request('collab', { ...base, ref, ...route, args }, controller.signal);
                    flight = { request, controller, waiters: 0 };
                    if (key) pending.set(key, flight);
                }
                flight.waiters++;
                const waiter = call?.signal ?? signal;
                let onAbort!: () => void;
                const cancelled = new Promise<{ status: number; body: unknown }>(resolve => {
                    onAbort = () => resolve({ status: 504, body: null });
                });
                waiter.addEventListener('abort', onAbort, { once: true });
                if (waiter.aborted) onAbort();
                let reply;
                try {
                    reply = await Promise.race([flight.request, cancelled]);
                } finally {
                    waiter.removeEventListener('abort', onAbort);
                    if (--flight.waiters === 0) {
                        if (key && pending.get(key) === flight) pending.delete(key);
                        if (waiter.aborted) flight.controller.abort();
                    }
                    if (!read) {
                        guard.busy = false;
                        generation++;
                        pending.clear();
                    }
                }
                if (read && at !== generation) return 'STALE_CONTEXT';
                if (!current() || reply.status >= 500) return read ? 'STALE_CONTEXT' : 'OUTCOME_UNKNOWN';
                if (lookup) {
                    if (reply.status === 403) return 'SCOPE_DENIED';
                    const proof = reply.body as { source?: string; reconciled?: boolean; tool?: string } | null;
                    if (reply.status !== 200 || proof?.source !== 'CollabPanel' || proof.tool !== name || proof.reconciled !== true) return 'OUTCOME_UNKNOWN';
                }
                if (intent) uncertain.delete(intent);
                if (reply.status === 428) return 'APPROVAL_REQUIRED';
                if (reply.status === 422) return 'OPERATION_FAILED';
                if (reply.status === 409) return 'STALE_CONTEXT';
                if (reply.status !== 200) return 'SCOPE_DENIED';
                const remaining = (blocked.get(route) ?? 1) - 1;
                if (remaining) blocked.set(route, remaining);
                else blocked.delete(route);
                return reply.body;
            },
        };
        panelBuiltins.set(item, name);
        if (instruction) productionInstructions.set(item, instruction);
        if (isInitiallyActive(name, binding.scope, initial, ordinaryProduction)) initialReads.add(item);
        tools[name] = item;
    }
    return tools;
}

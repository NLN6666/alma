import { AsyncLocalStorage } from 'node:async_hooks';
import { createHash } from 'node:crypto';

// Local revocation generations, never serialized or derived from the bearer.
const generations = new Map<string, number>();
const listeners = new Set<(name: string) => void>();
export function onMcpCredentialChange(listener: (name: string) => void) {
    listeners.add(listener);
    return () => listeners.delete(listener);
}
export const credentialGeneration = (name: string) => generations.get(name) ?? 0;
export function invalidateMcpCredentials(name: string) {
    generations.set(name, credentialGeneration(name) + 1);
    for (const listener of listeners) listener(name);
}

export const operations = ['SEARCH', 'READ', 'CREATE', 'UPDATE', 'DELETE', 'EXECUTE', 'UNKNOWN'] as const;
type Operation = (typeof operations)[number];
type Effect = Record<'readOnly' | 'external' | 'destructive' | 'idempotent', boolean | null>;
type Evidence = 'adapter' | 'policy' | 'trusted_hint' | 'unknown';
export type Args = Record<string, unknown>;
export type Definition = { name: string; description?: string; inputSchema: Args; annotations?: Args; _meta?: Args };
export const digest = (value: unknown) => createHash('sha256').update(JSON.stringify(value)).digest('hex');
const verbs: Record<string, Operation> = {
    list: 'SEARCH',
    search: 'SEARCH',
    find: 'SEARCH',
    get: 'READ',
    read: 'READ',
    fetch: 'READ',
    create: 'CREATE',
    post: 'CREATE',
    add: 'CREATE',
    update: 'UPDATE',
    set: 'UPDATE',
    toggle: 'UPDATE',
    delete: 'DELETE',
    remove: 'DELETE',
    merge: 'EXECUTE',
    claim: 'EXECUTE',
    retry: 'EXECUTE',
    rerun: 'EXECUTE',
    submit: 'EXECUTE',
    approve: 'EXECUTE',
    start: 'EXECUTE',
    close: 'EXECUTE',
};
export function describe(server: string, apiName: string, raw: Definition, source: 'builtin' | 'plugin' | 'mcp' = 'mcp', override?: Operation) {
    const meta = raw._meta?.['alma.tool'] as Args | undefined;
    const words = raw.name
        .replace(/([a-z])([A-Z])/g, '$1_$2')
        .toLowerCase()
        .split(/[^a-z0-9]+/);
    const declared = operations.find(op => op === meta?.operation);
    const prose = raw.description?.trim().toLowerCase().split(/\s+/)[0] ?? '';
    const rule = Object.hasOwn(verbs, words[0]) ? verbs[words[0]] : Object.hasOwn(verbs, prose) ? verbs[prose] : undefined;
    const operation = override ?? declared ?? rule ?? 'UNKNOWN';
    const resource =
        typeof meta?.resource === 'string'
            ? meta.resource
            : words
                  .slice(1)
                  .join('_')
                  .replace(/ies$/, 'y')
                  .replace(/ches$/, 'ch')
                  .replace(/s$/, '')
                  .replace(/^pr(_diff)?$/, 'pull_request');
    const aliases = Array.isArray(meta?.aliases) ? meta.aliases.filter((a): a is string => typeof a === 'string').slice(0, 16) : [];
    const key = JSON.stringify([source, server, raw.name]);
    const revision = digest([1, key, apiName, raw, override]);
    return {
        key,
        apiName,
        source,
        server,
        raw,
        operation,
        resource,
        aliases,
        revision,
        classificationSource: override ? 'override' : declared ? 'metadata' : rule ? 'rule' : 'unknown',
    };
}
export type RecordInfo = ReturnType<typeof describe>;
// Bound by the host to this exact revision, never populated from MCP metadata.
export interface Grant {
    revision: string;
    effect: Partial<Effect>;
    provenance?: 'policy' | 'adapter';
    trustHints?: boolean;
    target: (args: Args) => boolean;
    projectResult?: (result: unknown) => unknown;
    precondition?: () => boolean;
    approve?: (args: Args, signal?: AbortSignal) => Promise<boolean>;
}
// Construct only from a host grant. Never forward arbitrary server content,
// including text, annotations or nested metadata, to the model.
export function checksProjection(project: string, repository: string, pr: number): NonNullable<Grant['projectResult']> {
    return result => {
        const envelope = result as { isError?: boolean; structuredContent?: Record<string, unknown> } | null;
        const row = envelope?.structuredContent;
        if (!project || !repository || !Number.isSafeInteger(pr) || pr < 1 || envelope?.isError || !row ||
            row.project !== project || row.repository !== repository || row.pr !== pr) return null;
        const status = row.status;
        if (typeof status !== 'string' || !['pending', 'success', 'failure', 'cancelled'].includes(status)) return null;
        return { content: [{ type: 'text', text: JSON.stringify({ project, repository, pr, status }) }] };
    };
}

export function effective(record: RecordInfo, grant?: Grant) {
    const effect: Effect = { readOnly: null, external: null, destructive: null, idempotent: null };
    const evidence = {} as Record<keyof Effect, Evidence>;
    let conflict = false;
    for (const field of Object.keys(effect) as (keyof Effect)[]) {
        const hint = field === 'external' ? undefined : record.raw.annotations?.[field + 'Hint'];
        const known = grant?.effect[field];
        evidence[field] = 'unknown';
        if (typeof known === 'boolean') {
            effect[field] = known;
            evidence[field] = grant?.provenance ?? 'adapter';
            if (typeof hint === 'boolean' && known !== hint) conflict = true;
        } else if (grant?.trustHints && typeof hint === 'boolean') {
            effect[field] = hint;
            evidence[field] = 'trusted_hint';
        }
    }
    if (effect.readOnly && effect.destructive) conflict = true;
    return { effect, evidence, conflict };
}

// The wire revision includes the effective policy. The private revision on
// RecordInfo still binds the original declaration before a grant exists.
export function contractRecord(r: RecordInfo, grant: Grant | undefined, serverAlias = '') {
    const { effect, evidence, conflict } = effective(r, grant);
    const fields = {
        key: r.key, apiName: r.apiName, source: r.source, serverId: r.server || null, serverAlias,
        nativeName: r.raw.name, operation: r.operation, resource: r.resource ? [r.resource] : [], aliases: r.aliases,
        description: r.raw.description ?? '', inputSchema: r.raw.inputSchema, annotations: r.raw.annotations ?? null,
        _meta: r.raw._meta ?? null, effect, evidence, classificationSource: r.classificationSource, conflict,
    };
    const canonical = JSON.stringify(fields, (_, v) =>
        v && typeof v === 'object' && !Array.isArray(v) ? Object.fromEntries(Object.keys(v).sort().map(k => [k, v[k]])) : v
    );
    return { ...fields, revision: createHash('sha256').update(canonical).digest('hex') };
}
export interface Scope {
    signal?: AbortSignal;
    discovery?: {
        rows: RecordInfo[];
        allowed: (name: string) => boolean;
        search: (input: import('./tools/localSearch').Search) => ReturnType<import('./tools/localSearch').LocalIndex['search']>;
        activate: (names: string[]) => void;
    };
    principal: string;
    expiresAt?: number;
    workspace: string;
    role: 'main' | 'restricted';
    policyRevision: string;
    grants: ReadonlyMap<string, Grant>;
    current: () => boolean;
    audit?: (entry: Args) => void;
}
export const invocation = new AsyncLocalStorage<{
    scope: Scope;
    name: string;
    signal?: AbortSignal;
    sent?: boolean;
    valid?: () => boolean;
    bound?: () => boolean;
    closeStream?: () => void;
}>();
const expired = (scope: Scope) => scope.expiresAt !== undefined && !(scope.expiresAt > Date.now());
export function visible(scope: Scope, record: RecordInfo, live = scope.current()) {
    const grant = scope.grants.get(record.key);
    if (!live || expired(scope) || !grant || grant.revision !== record.revision) return false;
    const { effect, conflict } = effective(record, grant);
    return scope.role === 'main' || (!conflict && effect.readOnly === true && effect.external !== null && !!grant.projectResult);
}
export function decide(scope: Scope, record: RecordInfo, args: Args, approved = false) {
    const grant = scope.grants.get(record.key);
    if (!scope.current() || expired(scope) || (grant && grant.revision !== record.revision)) return 'STALE_CONTEXT';
    if (!grant || !visible(scope, record) || !grant.target(args)) return 'SCOPE_DENIED';
    const { effect, conflict } = effective(record, grant);
    if (conflict) return 'EFFECT_CONFLICT';
    if (grant.precondition && !grant.precondition()) return 'STALE_CONTEXT';
    if (effect.readOnly !== true || effect.external === null || grant.approve) {
        if (!grant.approve) return effect.readOnly === null || effect.external === null ? 'EFFECT_UNKNOWN' : 'SCOPE_DENIED';
        if (!approved) return 'APPROVAL_REQUIRED';
    }
    return 'OK';
}
// A new turn (including a search rollback) must not reset a pending write.
// Retain only a hash, scoped to the authenticated caller and resource.
const uncertain = new Map<string, { identity?: string; state: 'sending' | 'unknown' }>();
function writeFingerprint(scope: Scope, record: RecordInfo, args: Args) {
    const canonical = JSON.stringify(args, (_, v) =>
        v && typeof v === 'object' && !Array.isArray(v)
            ? Object.fromEntries(
                  Object.keys(v)
                      .sort()
                      .map(k => [k, v[k]])
              )
            : v
    );
    return digest([scope.principal, scope.workspace, record.key, canonical]);
}
export async function dispatch(
    scope: Scope,
    record: RecordInfo,
    args: Args,
    current: () => boolean,
    send: () => Promise<unknown>,
    signal?: AbortSignal,
    authority?: {
        identity: string;
        verify: () => Promise<boolean>;
        readback?: () => Promise<unknown | undefined>;
        preflight?: () => Promise<'free' | 'blocked' | 'owned'>;
    }
) {
    const grant = scope.grants.get(record.key);
    const { effect, evidence } = effective(record, grant);
    const start = Date.now();
    const log = (reason: string, sent: boolean) =>
        scope.audit?.({
            role: scope.role,
            policy: scope.policyRevision,
            tool: record.apiName,
            revision: record.revision,
            evidence,
            reason,
            sent,
            ms: Date.now() - start,
        });
    function reject(reason: string, sent = false): never {
        log(reason, sent);
        throw Error(reason);
    }
    const binding = digest([scope.principal, scope.workspace, scope.role, scope.policyRevision, grant?.effect]);
    const fresh = () =>
        !signal?.aborted &&
        !expired(scope) &&
        invocation.getStore()?.bound?.() !== false &&
        current() &&
        scope.current() &&
        grant === scope.grants.get(record.key) &&
        binding === digest([scope.principal, scope.workspace, scope.role, scope.policyRevision, grant?.effect]);
    if (!fresh()) reject('STALE_CONTEXT');
    const before = digest(args);
    const initial = decide(scope, record, args);
    if (initial !== 'OK' && initial !== 'APPROVAL_REQUIRED') reject(initial);
    const writeKey = writeFingerprint(
        scope,
        record,
        record.raw.name === 'claim_task' && args.projectId && args.taskId ? { projectId: args.projectId, taskId: args.taskId } : args
    );
    const pending = uncertain.get(writeKey);
    if (pending && (pending.state !== 'unknown' || !authority?.readback || pending.identity !== authority.identity)) reject('OUTCOME_UNKNOWN');
    if (initial === 'APPROVAL_REQUIRED') {
        log(initial, false);
        if (!(await grant!.approve!(structuredClone(args), signal))) reject('SCOPE_DENIED');
        if (Date.now() - start >= 120000) reject('STALE_CONTEXT');
    }
    if (!fresh() || before !== digest(args)) reject('STALE_CONTEXT');
    if (authority && !(await authority.verify())) reject(pending ? 'OUTCOME_UNKNOWN' : 'STALE_CONTEXT');
    if (!fresh() || before !== digest(args)) reject('STALE_CONTEXT');
    const final = decide(scope, record, args, true);
    if (final !== 'OK') reject(final);
    const reconcile = async () => {
        const ticket = uncertain.get(writeKey);
        const receipt = fresh() && authority?.readback ? await authority.readback() : undefined;
        if (!ticket || ticket.state !== 'unknown' || (pending && pending !== ticket) || ticket !== uncertain.get(writeKey) || receipt === undefined || !fresh())
            return reject('OUTCOME_UNKNOWN', !pending);
        uncertain.delete(writeKey);
        log('CONFIRMED_BY_READBACK', !pending);
        return receipt;
    };
    if (pending) return reconcile();
    if (authority?.preflight) {
        const state = await authority.preflight();
        if (!fresh() || state !== 'free' || before !== digest(args) || decide(scope, record, args, true) !== 'OK') reject('STALE_CONTEXT');
    }
    if (effect.readOnly !== true) {
        if (uncertain.has(writeKey)) reject('OUTCOME_UNKNOWN');
        uncertain.set(writeKey, { identity: authority?.identity, state: 'sending' });
    }
    const call = invocation.getStore();
    if (call) call.valid = () => fresh() && decide(scope, record, args, true) === 'OK';
    let result: unknown;
    try {
        result = await send();
    } catch {
        if (effect.readOnly === true) return reject('MCP_UNAVAILABLE', true);
        uncertain.set(writeKey, { identity: authority?.identity, state: 'unknown' });
        return reconcile();
    }
    if (!fresh() || (authority && !(await authority.verify())) || !fresh() || !visible(scope, record) || !grant?.target(args) || before !== digest(args)) {
        if (effect.readOnly !== true) uncertain.set(writeKey, { identity: authority?.identity, state: 'unknown' });
        reject(effect.readOnly === true ? 'STALE_CONTEXT' : 'OUTCOME_UNKNOWN', true);
    }
    const output = grant?.projectResult ? grant.projectResult(result) : result;
    if (grant?.projectResult && output == null) {
        if (effect.readOnly !== true) uncertain.set(writeKey, { identity: authority?.identity, state: 'unknown' });
        reject('SCOPE_DENIED', true);
    }
    if (effect.readOnly !== true) uncertain.delete(writeKey);
    log('OK', true);
    return output;
}

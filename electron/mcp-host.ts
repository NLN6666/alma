import { databaseService } from './database-sqlite';
import { providerRegistry } from './plugins/providerRegistry';
import { filterToolsByProjectBoundary } from './projectCard';
import { requestToolApproval } from './tool-approval';
import { credentialGeneration, digest } from './mcp-policy';
import { bindCatalog, mainScope, recordOf } from './mcp-turn';
import { CODING_CORE } from './tools/activeToolSet';

type Thread = ReturnType<typeof databaseService.getThreadById>;

// The fingerprint never leaves this closure. A project may change its
// allow-list without changing workspace ID or becoming unrestricted.
function revision(thread: Thread, providerId: string, servers: string[]) {
    if (!thread) return;
    const ws = thread.workspaceId ? databaseService.getWorkspaceById(thread.workspaceId) : null;
    if (thread.workspaceId && (!ws || ws.archivedAt)) return;
    const plugin = providerRegistry.isPluginProvider(providerId);
    const owner = plugin ? null : databaseService.getProviderByIdFromDatabaseOnly(providerId);
    if (!plugin && !owner?.enabled) return;
    const credentials = servers.map(name => {
        const token = databaseService.getMCPOAuthTokenByServerId(name);
        return [name, credentialGeneration(name), token?.clientId, token?.resourceUrl, token?.scope, token?.accessToken, token?.expiresAt];
    });
    return digest([
        thread.id,
        thread.workspaceId,
        thread.model,
        thread.tools,
        ws?.id,
        ws?.path,
        ws?.projectConfig,
        credentials,
        providerId,
        plugin ? providerRegistry.snapshot().gen : null,
        owner?.copilotAccountId,
        owner?.baseURL,
        owner?.apiKey,
        owner?.keyRoutes,
    ]);
}

export function bindMainTurn(
    catalog: Record<string, any>,
    thread: Thread,
    providerId: string,
    signal: AbortSignal,
    chosen: readonly string[] | null,
    servers: readonly string[],
    initial: readonly string[] | undefined,
    headless: boolean
) {
    const threadId = thread?.id ?? '';
    const pinned = chosen ?? [];
    const sources = [
        ...new Set(
            Object.entries(catalog).flatMap(([name, item]) => {
                const record = recordOf(item);
                return record && (chosen ? pinned.includes(name) : servers.includes(record.server)) ? [record.server] : [];
            })
        ),
    ];
    const original = revision(thread, providerId, sources);
    let revoked = !original;
    const current = () => {
        if (!revoked) revoked = signal.aborted || revision(databaseService.getThreadById(threadId), providerId, sources) !== original;
        return !revoked;
    };
    const scope = mainScope(catalog, threadId, thread?.workspaceId ?? '', chosen ? [] : servers, pinned, current, async (record, args, abortSignal) => {
        const permitted = () => current() && !!filterToolsByProjectBoundary({ [record.apiName]: catalog[record.apiName] }, threadId)?.[record.apiName];
        if (!permitted()) return false;
        const decision = await requestToolApproval({
            source: 'mcp',
            threadId,
            abortSignal,
            timeoutMs: 120000,
            type: 'danger',
            title: 'MCP · ' + record.apiName,
            message:
                'Unverified effects. This call may change data or send it externally.\n' +
                JSON.stringify({ server: record.server, method: record.raw.name, args }),
        });
        return decision.approved && permitted();
    });
    scope.signal = signal;
    const active = new Set((initial ?? []).filter(n => !recordOf(catalog[n]) || pinned.includes(n)));
    if (!chosen && !headless) for (const name of CODING_CORE) if (Object.hasOwn(catalog, name)) active.add(name);
    const bound = bindCatalog(catalog, scope, active);
    return { ...bound, active };
}

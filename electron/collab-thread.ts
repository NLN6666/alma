import { createHmac, randomBytes, timingSafeEqual } from 'node:crypto';
import { panelEnabled, productionPanelMode } from './mcp-stage';
import { iabNativeHost } from './iab-native-host';

// A thread id is public metadata, not authorization. Bind the local shell
// to its spawning thread without giving it the desktop's panel credentials.
const key = randomBytes(32);

export function collabThreadProof(thread: string): string {
    return createHmac('sha256', key).update(thread).digest('hex');
}

export function mainCollabProof(thread: string): string {
    return process.env.ALMA_COLLAB_CLI === 'off' || panelEnabled() ? '' : collabThreadProof(thread);
}

export async function dispatchCollabCLI(thread: unknown, proof: unknown, body: Record<string, unknown>) {
    if (!isCollabCaller(thread, proof)) return { status: 403, body: { error: '需要在已关联的 Alma 对话内执行。' } };
    if (body?.action === 'native' || Object.keys(body ?? {}).some(k => k !== 'action' && k.toLowerCase() === 'action'))
        return { status: 403, body: { error: 'SCOPE_DENIED' } };
    if (productionPanelMode() && (await import('./collab-production')).productionPanelNativeOnly())
        return { status: 403, body: { error: 'SCOPE_DENIED' } };
    return iabNativeHost.request('collab', { ...body, thread });
}

export function isCollabCaller(thread: unknown, proof: unknown): thread is string {
    return (
        typeof thread === 'string' &&
        !!thread &&
        typeof proof === 'string' &&
        /^[a-f0-9]{64}$/.test(proof) &&
        timingSafeEqual(Buffer.from(collabThreadProof(thread)), Buffer.from(proof))
    );
}

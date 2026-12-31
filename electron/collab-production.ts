import { createHash } from 'node:crypto';
import { databaseService } from './database-sqlite';
import { isImageOnlyModelName } from './image-model-name';
import { productionPanelMode } from './mcp-stage';
import { parseModelString } from './model-utils';
import { providerRegistry } from './plugins/providerRegistry';
import type { GenerateChatResponseOptions } from './chat-turn-context';

export const CODEX_COLLAB_PROVIDER = 'plugin:openai-codex-auth:openai-codex';
const directProviders = new Set([
    'openai', 'anthropic', 'google', 'openrouter', 'deepseek', 'aihubmix', 'azure', 'moonshot',
    'zai-coding-plan', 'kimi-coding-plan', 'opencode-go', 'ollama', 'volcengine', 'custom',
]);

function settings(): Record<string, unknown> | null {
    try {
        const row = databaseService.getSettings();
        if (!row) return {};
        const value = JSON.parse(row.settingsData);
        return value && typeof value === 'object' && !Array.isArray(value) ? value : null;
    } catch {
        return null;
    }
}

type CollabOptions = { nativeEnabled?: unknown; advisorEnabled?: unknown; advisorModel?: unknown };

export function foregroundCollabTurn(userRole: string | undefined, opts?: GenerateChatResponseOptions): boolean {
    return userRole === 'user' && !opts?.botId && !opts?.roomThreadId && !opts?.readOnly && !opts?.noTools &&
        !opts?.regenerate && !opts?.retryOfMessageId && opts?.userMessageMetadata?.automated !== true &&
        !Object.hasOwn(opts?.userMessageMetadata ?? {}, 'cronRunId') && !Object.hasOwn(opts?.userMessageMetadata ?? {}, 'cronAttemptId') &&
        (!opts?.source || opts.source === 'app');
}

function options(): CollabOptions | null {
    const current = settings();
    if (current === null) return null;
    const value = current.collabAgent;
    if (value === undefined) return {};
    return value && typeof value === 'object' && !Array.isArray(value)
        ? value as CollabOptions : null;
}

export function productionPanelEnabled(): boolean {
    return productionPanelMode() && options()?.nativeEnabled === true;
}

export function productionPanelNativeOnly(): boolean {
    if (!productionPanelMode()) return false;
    const configured = options();
    return configured === null || (configured.nativeEnabled !== undefined && configured.nativeEnabled !== false);
}

export function advisorSelection(): string {
    if (!productionPanelMode() || process.env.ALMA_ADVISOR_DELEGATE === '0') return '';
    const configured = options();
    return configured?.nativeEnabled === true && configured.advisorEnabled === true && typeof configured.advisorModel === 'string'
        ? configured.advisorModel
        : '';
}

export function pluginProviderModelsKey(providerId: string): string {
    return `plugin-provider-models:${providerId}`;
}

function enabledModel(models: unknown, id: string): boolean {
    return Array.isArray(models) && models.some(m => (typeof m === 'string' ? m : m?.id) === id);
}

export async function activeCollabModel(key: string, signal: AbortSignal) {
    if (!key || key.trim() !== key || signal.aborted) return null;
    const parsed = parseModelString(key);
    if (!parsed || isImageOnlyModelName(parsed.modelId)) return null;
    const { providerId, modelId } = parsed;
    try {
        if (providerId === CODEX_COLLAB_PROVIDER) {
            if (process.env.ALMA_LOCAL_MODELS_ONLY === '1') return null;
            const registered = providerRegistry.get(providerId);
            const revision = providerRegistry.snapshot().gen;
            const modelsKey = pluginProviderModelsKey(providerId);
            if (!registered || !enabledModel(settings()?.[modelsKey], modelId) || (await registered.definition.isAuthenticated()) !== true ||
                signal.aborted || process.env.ALMA_LOCAL_MODELS_ONLY === '1' ||
                providerRegistry.snapshot().gen !== revision || !enabledModel(settings()?.[modelsKey], modelId)) return null;
            return { ...parsed, revision };
        }
        if (providerId.startsWith('plugin:')) return null;
        const provider = databaseService.getProviderByIdFromDatabaseOnly(providerId);
        if (provider?.enabled !== true || !directProviders.has(provider.type) || !enabledModel(provider.models, modelId)) return null;
        // Fence changes to the selected row, including endpoint and credentials.
        const revision = createHash('sha256').update(JSON.stringify(provider)).digest('hex');
        return { ...parsed, revision };
    } catch {
        return null;
    }
}

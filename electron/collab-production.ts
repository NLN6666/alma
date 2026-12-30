import { createHash } from 'node:crypto';
import { databaseService } from './database-sqlite';
import { isImageOnlyModelName } from './image-model-name';
import { productionPanelMode } from './mcp-stage';
import { parseModelString } from './model-utils';
import { providerRegistry } from './plugins/providerRegistry';

const codex = 'plugin:openai-codex-auth:openai-codex';
const directProviders = new Set([
    'openai', 'anthropic', 'google', 'openrouter', 'deepseek', 'aihubmix', 'azure', 'moonshot',
    'zai-coding-plan', 'kimi-coding-plan', 'opencode-go', 'ollama', 'volcengine', 'custom',
]);

function settings(): Record<string, unknown> {
    try {
        const row = databaseService.getSettings();
        return row ? JSON.parse(row.settingsData) ?? {} : {};
    } catch {
        return {};
    }
}

function options() {
    return settings().collabAgent as { nativeEnabled?: unknown; advisorEnabled?: unknown; advisorModel?: unknown } | undefined;
}

export function productionPanelEnabled(): boolean {
    return productionPanelMode() && options()?.nativeEnabled === true;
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
        if (providerId === codex) {
            if (process.env.ALMA_LOCAL_MODELS_ONLY === '1') return null;
            const registered = providerRegistry.get(providerId);
            const revision = providerRegistry.snapshot().gen;
            const modelsKey = pluginProviderModelsKey(providerId);
            if (!registered || !enabledModel(settings()[modelsKey], modelId) || (await registered.definition.isAuthenticated()) !== true ||
                signal.aborted || providerRegistry.snapshot().gen !== revision || !enabledModel(settings()[modelsKey], modelId)) return null;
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

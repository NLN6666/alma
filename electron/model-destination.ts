// Mirrors providers.LocalModelsOnly. Keep this separate from general web
// requests: the same server can still talk to a collaboration panel.
export const localModelMessage = 'Local models only: use a loopback HTTP model endpoint';

export function requireDirectModel(type: string): void {
    if (process.env.ALMA_LOCAL_MODELS_ONLY === '1' && ['acp', 'plugin', 'copilot', 'claude-subscription'].includes(type)) {
        throw new Error(localModelMessage);
    }
}

export function localModelEndpoint(url: URL): boolean {
    return ['http:', 'https:'].includes(url.protocol) && !url.username && !url.password && ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname);
}

// Check the final SDK URL, not just the provider row (a missing base URL
// often means a hosted default). Never replay a POST across a redirect.
export function modelFetch(send: typeof fetch): typeof fetch {
    return async (input, init) => {
        if (process.env.ALMA_LOCAL_MODELS_ONLY !== '1') return send(input, init);
        const url = new URL(input instanceof Request ? input.url : input);
        if (!localModelEndpoint(url)) throw new Error(localModelMessage);
        return send(input instanceof Request ? input : url.href, { ...init, redirect: 'error' });
    };
}

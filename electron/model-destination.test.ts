import { afterEach, describe, expect, it, vi } from 'vitest';
import { localModelMessage, modelFetch, requireDirectModel } from './model-destination';

describe('isolated model server', () => {
    afterEach(() => {
        vi.unstubAllEnvs();
    });

    it('stops before dispatch even after the local endpoint goes down', async () => {
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
        const send = vi.fn<typeof fetch>().mockRejectedValue(new Error('connection refused'));
        const request = modelFetch(send);
        await expect(request('http://127.0.0.1:1234/v1', { redirect: 'follow' })).rejects.toThrow('connection refused');
        expect(send).toHaveBeenCalledWith('http://127.0.0.1:1234/v1', { redirect: 'error' });
        for (const target of ['https://cloud.invalid', 'http://localhost.example', 'http://127.0.0.1@cloud.invalid', 'http://192.168.1.2:11434']) {
            await expect(request(target)).rejects.toThrow(localModelMessage);
        }
        await expect(request(new Request('https://cloud.invalid'))).rejects.toThrow(localModelMessage);
        expect(send).toHaveBeenCalledTimes(1);
        for (const type of ['plugin', 'acp', 'copilot', 'claude-subscription']) {
            expect(() => requireDirectModel(type)).toThrow(localModelMessage);
        }
    });

    it('leaves ordinary instances alone', async () => {
        vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '');
        const send = vi.fn<typeof fetch>().mockResolvedValue(new Response('ok'));
        await modelFetch(send)('https://cloud.invalid');
        expect(send).toHaveBeenCalledWith('https://cloud.invalid', undefined);
    });
});

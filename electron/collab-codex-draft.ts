import { randomUUID } from 'node:crypto';
import { streamText } from 'ai';
import express from 'express';
import { activeCollabModel, CODEX_COLLAB_PROVIDER } from './collab-production';
import { runInLlmSession } from './llm-session';
import { ALMA_RETRY_ATTEMPTS_HEADER } from './network-hints';
import { DESKTOP_TEAM_MODEL_HEADER } from './origin-guard';
import { isLoopbackAddress } from './update-native-host';

const maxReplyBytes = 3200;
const loopbackHost = /^(?:127\.0\.0\.1|\[::1\]|localhost)(?::\d+)?$/i;
const errorBody = { error: 'Codex draft unavailable' };
let modelModule: Promise<typeof import('./ai-model')> | undefined;

type DraftInput = { model: string; system: string; text: string; limit: number };

function boundedText(value: unknown, bytes: number): value is string {
    return typeof value === 'string' && Buffer.byteLength(value) <= bytes && value.trim().length > 0;
}

function validDraft(input: unknown): input is DraftInput {
    if (!input || typeof input !== 'object' || Array.isArray(input)) return false;
    const fields = input as Record<string, unknown>;
    return Object.keys(fields).length === 4 && boundedText(fields.model, 256) &&
        fields.model.trim() === fields.model && boundedText(fields.system, 4096) && boundedText(fields.text, 128 << 10) &&
        typeof fields.limit === 'number' && Number.isSafeInteger(fields.limit) && fields.limit > 0 && fields.limit <= 1024;
}

export function registerCollabCodexDraft(app: express.Application) {
    // Authenticate the transport and bound the encoded JSON before parsing it.
    const parse = express.json({ limit: '800kb', inflate: false });
    app.post('/api/collab/codex/draft', (req, res, next) => {
        res.set('Cache-Control', 'no-store');
        if (!isLoopbackAddress(req.socket.remoteAddress) || !loopbackHost.test(req.headers.host ?? '') ||
            req.headers.origin !== undefined || req.headers['sec-fetch-site'] !== undefined || req.headers['sec-fetch-mode'] !== undefined ||
            req.headers[DESKTOP_TEAM_MODEL_HEADER] !== 'codex' || !req.is('application/json')) {
            return res.status(403).json(errorBody);
        }
        parse(req, res, err => {
            if (err) res.status(err.status === 413 ? 413 : 400).json(errorBody);
            else next();
        });
    }, async (req, res) => {
        if (!validDraft(req.body)) return res.status(400).json(errorBody);
        const cancel = new AbortController();
        res.once('close', () => cancel.abort());
        const result = await runCollabCodexDraft(req.body, cancel.signal);
        if (!cancel.signal.aborted) return result ? res.json(result) : res.status(503).json(errorBody);
    });
}

export async function runCollabCodexDraft(input: DraftInput, signal: AbortSignal): Promise<{ text: string; used: number } | null> {
    const cancel = new AbortController();
    const abortSignal = AbortSignal.any([signal, cancel.signal, AbortSignal.timeout(30_000)]);
    const key = `${CODEX_COLLAB_PROVIDER}:${input.model}`;
    try {
        const selected = await activeCollabModel(key, abortSignal);
        if (!selected) return null;
        const { getAIModelByProviderId } = await (modelModule ??= import('./ai-model'));
        const sessionId = `collab-codex-draft:${randomUUID()}`;
        const current = async () => !abortSignal.aborted &&
            (await activeCollabModel(key, abortSignal))?.revision === selected.revision && !abortSignal.aborted;
        if (abortSignal.aborted) return null;
        const model = await getAIModelByProviderId(selected.providerId, selected.modelId, { usage: false, sessionId, isolated: true });
        if (!model || !(await current())) return null;
        return await runInLlmSession(sessionId, async () => {
            const result = streamText({
                model,
                system: input.system,
                prompt: input.text,
                abortSignal,
                maxRetries: 0,
                maxOutputTokens: input.limit,
                headers: { [ALMA_RETRY_ATTEMPTS_HEADER]: '0' },
                providerOptions: { openai: { store: false } },
                onError: () => {}, // Never log provider errors that can contain credentials or the prompt.
            });
            let text = '';
            let bytes = 0;
            for await (const part of result.fullStream) {
                if (part.type === 'error' || part.type === 'abort' || part.type === 'tool-call') {
                    cancel.abort();
                    return null;
                }
                if (part.type !== 'text-delta') continue;
                bytes += Buffer.byteLength(part.text);
                if (bytes > maxReplyBytes) {
                    cancel.abort();
                    return null;
                }
                text += part.text;
            }
            text = text.trim();
            if (!text || (await result.finishReason) !== 'stop') return null;
            // Charge the reserved ceiling if the provider omits usage; its
            // reported total includes reasoning, not only the visible draft.
            const used = (await result.totalUsage).outputTokens ?? input.limit;
            if (!Number.isSafeInteger(used) || used < 1 || used > input.limit || !(await current())) return null;
            return { text, used };
        });
    } catch {
        return null;
    } finally {
        cancel.abort();
    }
}

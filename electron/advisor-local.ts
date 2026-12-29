import { createOpenAICompatible } from '@ai-sdk/openai-compatible';
import { request } from 'node:http';
import { reviewEvidence } from './advisor';
import format from '../server-go/internal/iabhost/review-format.json';

const instance = 'alma-g3-2c4a93798';
const endpoint = 'http://127.0.0.1:1234/v1';

// Never inherit global fetch, proxy, provider headers, cookies or redirects.
function localInference(main: boolean): typeof fetch {
    return async (url, init) => {
        if (!process.env.ALMA_G3_ROOT || String(url) !== endpoint + '/chat/completions' || typeof init?.body !== 'string') throw Error('SCOPE_DENIED');
        const body = JSON.parse(init.body);
        if (body.model !== instance || body.stream) throw Error('SCOPE_DENIED');
        if (!main && !body.tools?.length) body.response_format = format;
        const payload = JSON.stringify({ ...body, reasoning_effort: 'none', temperature: 0, parallel_tool_calls: false });
        if (process.env.ALMA_G3_TRACE === 'synthetic') console.info('G3_INPUT ' + payload);
        return new Promise<Response>((ok, fail) => {
            const req = request(
                {
                    hostname: '127.0.0.1',
                    port: 1234,
                    path: '/v1/chat/completions',
                    method: 'POST',
                    agent: false,
                    signal: init.signal ?? undefined,
                    headers: { 'content-type': 'application/json' },
                },
                res => {
                    const parts: Buffer[] = [];
                    res.on('data', buf => parts.push(buf))
                        .on('error', fail)
                        .on('end', () => {
                            try {
                                const text = Buffer.concat(parts).toString();
                                if (res.statusCode !== 200 || JSON.parse(text).model !== instance) throw Error('LOCAL_MODEL_UNAVAILABLE');
                                ok(new Response(text, { headers: { 'content-type': 'application/json' } }));
                            } catch {
                                fail(Error('LOCAL_MODEL_UNAVAILABLE'));
                            }
                        });
                }
            );
            req.on('error', fail)
                .setTimeout(30000, () => req.destroy(Error('LOCAL_TIMEOUT')))
                .end(payload);
        });
    };
}

export function localReviewer(main = false) {
    return createOpenAICompatible({ name: 'alma.local', baseURL: endpoint, fetch: localInference(main) }).chatModel(instance);
}
export async function runLocalReview(body: unknown, signal: AbortSignal, valid: () => boolean) {
    const ticket = (body as { ticket?: string })?.ticket;
    if (!ticket || !process.env.ALMA_G3_ROOT) return 'SCOPE_DENIED';
    try {
        return await reviewEvidence(ticket, localReviewer(), signal, valid);
    } catch (e) {
        return e instanceof Error && e.message === 'STALE_CONTEXT' ? 'STALE_CONTEXT' : 'SCOPE_DENIED';
    }
}

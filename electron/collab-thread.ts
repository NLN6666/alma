import { createHmac, randomBytes, timingSafeEqual } from 'node:crypto';

// A thread id is public metadata, not authorization. Bind the local shell
// to its spawning thread without giving it the desktop's panel credentials.
const key = randomBytes(32);

export function collabThreadProof(thread: string): string {
    return createHmac('sha256', key).update(thread).digest('hex');
}

export function isCollabCaller(thread: unknown, proof: unknown): thread is string {
    return typeof thread === 'string' && !!thread && typeof proof === 'string' && /^[a-f0-9]{64}$/.test(proof)
        && timingSafeEqual(Buffer.from(collabThreadProof(thread)), Buffer.from(proof));
}

import { CLI_OUTPUT_MAX, type CliRunner } from './board/issues';

export class ReadError extends Error {}

// Node 24 supplies the original numeric lexeme. IDs must never pass through a rounded JS number.
export function parse(text: string): unknown {
    return JSON.parse(text, (_key, value, context?: { source: string }) => {
        if (typeof value !== 'number') return value;
        if (!context && !Number.isSafeInteger(value)) throw new ReadError('invalid');
        return context?.source ?? String(value);
    });
}

export function readerCli(cmd: 'gt' | 'gh', signal: AbortSignal, run: CliRunner) {
    return async (args: string[]) => {
        signal.throwIfAborted();
        const result = await run(cmd, args, { signal, storedLogin: true });
        signal.throwIfAborted();
        if (result.missing) throw new ReadError('missing');
        if (result.code !== 0) {
            const msg = result.stderr;
            if (/\b429\b|rate limit/i.test(msg)) throw new ReadError('limit');
            if (/\b401\b|not logged in|gh auth login/i.test(msg) || result.code === 4) throw new ReadError('login');
            if (/\b40[34]\b|not found|forbidden/i.test(msg)) throw new ReadError('denied');
            if (/unknown (flag|command|JSON field)/i.test(msg)) throw new ReadError('unsupported');
            throw new ReadError('offline');
        }
        if (result.stdout.length >= CLI_OUTPUT_MAX) throw new ReadError('large');
        return result.stdout;
    };
}

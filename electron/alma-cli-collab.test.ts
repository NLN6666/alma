import { execFile } from 'node:child_process';
import { createServer } from 'node:http';
import path from 'node:path';
import { promisify } from 'node:util';
import { expect, it } from 'vitest';

const cli = path.resolve('bin/alma');
const run = promisify(execFile);

it('discovers linked-task commands offline, without requiring conversation credentials', async () => {
    for (const flag of ['--help', '-h', 'help']) {
        const { stdout } = await run(process.execPath, [cli, 'collab', flag], { env: { ...process.env, ALMA_API_URL: 'http://127.0.0.1:1' } });
        expect(stdout).toContain('alma collab read');
        expect(stdout).toContain('alma collab projects');
        expect(stdout).toContain('alma collab exec');
        expect(stdout).toContain('alma collab submit VERSION');
        expect(stdout).toContain('untrusted_data.attachments');
    }
});

it('reads the linked task through the local thread-bound bridge', async () => {
    const server = createServer(async (req, res) => {
        let body = '';
        for await (const chunk of req) body += chunk;
        if (req.url !== '/api/iab/collab' || req.method !== 'POST' || req.headers['x-alma-thread-id'] !== 'local-test' ||
            req.headers['x-alma-collab-proof'] !== 'fixture' || JSON.parse(body).action !== 'read') res.writeHead(403);
        res.end(JSON.stringify({ untrusted_data: { attachments: [{ name: 'report.pdf' }] } }));
    });
    await new Promise<void>(resolve => server.listen(0, '127.0.0.1', resolve));
    try {
        const address = server.address();
        if (!address || typeof address === 'string') throw new Error('No port');
        const { stdout } = await run(process.execPath, [cli, 'collab', 'read'], { env: { ...process.env,
            ALMA_API_URL: `http://127.0.0.1:${address.port}`, ALMA_THREAD_ID: 'local-test', ALMA_COLLAB_PROOF: 'fixture' } });
        expect(JSON.parse(stdout).untrusted_data.attachments[0].name).toBe('report.pdf');
    } finally {
        server.close();
    }
});

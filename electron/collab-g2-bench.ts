import { once } from 'node:events';
import { channel } from 'node:diagnostics_channel';
import { createServer } from 'node:http';
import { createHash } from 'node:crypto';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { resolve } from 'node:path';
import { WebSocketServer } from 'ws';
import { collabThreadProof, isCollabCaller } from './collab-thread';
import { iabNativeHost } from './iab-native-host';
import { discoverPanel } from './collab-native';
import { bindCatalog, mainScope } from './mcp-turn';

const run = promisify(execFile);
async function bench() {
    const [group, runId, scenario = 'attachments'] = process.argv.slice(2);
    const fields =
        scenario === 'same'
            ? Array(8).fill('attachments')
            : scenario === 'independent'
              ? ['description', 'dependencies', 'comments', 'attachments']
              : [scenario];
    const native = group === 'B2' || group === 'B3';
    const warm = runId === 'warm';
    const started = performance.now();
    let http = 0, cli = 0, shell = 0, children = 0;
    channel('tracing:child_process.spawn:start').subscribe(event => {
        const { process: child } = event as { process: { spawnfile: string; spawnargs: string[] } };
        children++;
        if (child.spawnargs?.includes(resolve('bin/alma'))) cli++;
        if (/(?:^|[\\/])(?:sh|bash|cmd|powershell|pwsh)(?:\.exe)?$/i.test(child.spawnfile)) shell++;
    });
    const server = createServer(async (req, res) => {
        http++;
        let data = '';
        for await (const chunk of req) data += chunk;
        const thread = req.headers['x-alma-thread-id'];
        if (
            req.url !== '/api/iab/collab' ||
            req.method !== 'POST' ||
            !isCollabCaller(thread, req.headers['x-alma-collab-proof']) ||
            JSON.parse(data).action !== 'read'
        ) {
            res.writeHead(403).end();
            return;
        }
        const reply = await iabNativeHost.request('collab', { action: 'read', thread });
        res.writeHead(reply.status, { 'content-type': 'application/json' }).end(JSON.stringify(reply.body));
    });
    const ws = new WebSocketServer({ server });
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const address = server.address();
    if (!address || typeof address === 'string') throw Error('no port');
    const connected = once(ws, 'connection');
    const flag = group === 'B3' ? '1' : '0';
    const executable = native ? resolve('g2-host.test.exe') : resolve('node_modules/.g2-baseline', group, 'desktop.test.exe');
    const child = run(executable, ['-test.run=^TestCollabSavedEdgeTurn$', '-test.v'], {
        env: {
            ...process.env,
            G2_HOST_PORT: String(address.port),
            ALMA_COLLAB_REUSE: flag,
            ALMA_COLLAB_PARALLEL: flag,
            G2_WORKSPACE: scenario === 'projects' ? '1' : '0',
        },
        timeout: 475000,
        maxBuffer: 4 << 20,
    });
    try {
        const [socket] = await Promise.race([
            connected,
            child.then(() => {
                throw Error('desktop exited before connecting');
            }),
        ]);
        iabNativeHost.attach(socket);
        process.env.ALMA_G1_GATE_EVIDENCE = 'shared/mcp-p0/g1-pass.json';
        process.env.ALMA_COLLAB_NATIVE = native ? '1' : '0';
        process.env.ALMA_COLLAB_REUSE = flag;
        const tools = await discoverPanel(iabNativeHost, 'bound', 'workspace', 'test:m', new AbortController().signal);
        const scope = mainScope(
            tools,
            'bound',
            'workspace',
            [],
            [],
            () => true,
            async () => false
        );
        const { catalog } = bindCatalog(tools, scope, new Set(['CollabContext', 'CollabSearch']));
        if (native && !['projects', 'context'].includes(scenario)) scope.discovery!.search({ query: 'CollabRead', type: 'builtin' });
        const setupMs = performance.now() - started;
        for (let i = warm ? -1 : 0; i < (warm ? 200 : 1); i++) {
            const before = performance.now(),
                h = http,
                c = cli, sh = shell, procs = children;
            let projection = '',
                rejected = 0;
            let bytes = 0,
                ok = false;
            try {
                const output = await Promise.allSettled(
                    fields.map(async field => {
                        let result;
                        if (native)
                            result =
                                field === 'context'
                                    ? await catalog.CollabContext.execute({})
                                    : field === 'projects'
                                      ? await catalog.CollabSearch.execute({})
                                      : await catalog.CollabRead.execute({ field });
                        else {
                            const { stdout } = await run(process.execPath, [resolve('bin/alma'), 'collab', 'read'], {
                                env: {
                                    ...process.env,
                                    ALMA_API_URL: 'http://127.0.0.1:' + address.port,
                                    ALMA_THREAD_ID: 'bound',
                                    ALMA_COLLAB_PROOF: collabThreadProof('bound'),
                                },
                                timeout: 10000,
                            });
                            result = JSON.parse(stdout);
                        }
                        bytes += Buffer.byteLength(JSON.stringify(result));
                        if (field === 'projects') {
                            const items = native ? result.untrusted_data?.untrusted_data : result.untrusted_data;
                            if (items?.[0]?.name !== 'Public sibling') throw Error('wrong workspace');
                            return items.map((item: { projectId: string; name: string }) => [item.projectId, item.name]);
                        }
                        const view = native ? result.untrusted_data : result;
                        const data = native ? view : view.untrusted_data;
                        if (view?.version !== '2') throw Error('wrong version');
                        if (field === 'context') return [view.version, view.state, view.dueAt];
                        if (!Object.hasOwn(data, field)) throw Error('missing field');
                        return [view.version, field, data[field]];
                    })
                );
                rejected = output.filter(x => x.status === 'rejected').length;
                ok = rejected === 0;
                if (ok)
                    projection = createHash('sha256')
                        .update(JSON.stringify(output.map(x => (x.status === 'fulfilled' ? x.value : null))))
                        .digest('hex');
            } catch (error) {
                console.error(group, runId, i, error instanceof Error ? error.message.slice(0, 180) : 'failed');
            } finally {
                if (i >= 0)
                    console.log(
                        JSON.stringify({
                            group,
                            runId,
                            i,
                            setupMs,
                            ms: performance.now() - before,
                            ok,
                            rejected,
                            projection,
                            bytes,
                            cli: cli - c,
                            shell: shell - sh,
                            children: children - procs,
                            http: http - h,
                        })
                    );
            }
        }
    } finally {
        ws.clients.forEach(s => s.close());
        ws.close();
        server.close();
        const { stdout } = await child;
        for (const line of stdout.split(/\r?\n/))
            if (line.includes('host op=')) console.log(JSON.stringify({ host: line.slice(line.indexOf('host op=')), group, runId }));
        if (!stdout.includes('PASS')) throw Error('desktop failed');
    }
}
bench().catch(e => {
    console.error(e);
    process.exitCode = 1;
});

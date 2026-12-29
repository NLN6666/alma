// Independent fixed-dispatch diagnostic. No model. Not included in T29 rates.
if (process.env.T29_CONTROL !== '1') throw Error('Set T29_CONTROL=1 for the offline fixture');
const { build } = require('esbuild');
const { createServer } = require('node:http'),
    { once } = require('node:events'),
    { execFile } = require('node:child_process'),
    { promisify } = require('node:util'),
    { resolve } = require('node:path'),
    { WebSocketServer } = require('ws');
async function main() {
    const src = `export {iabNativeHost as host} from './electron/iab-native-host';
 export {dispatchCollabCLI,mainCollabProof} from './electron/collab-thread';
 export {discoverPanel,initialPanelReads} from './electron/collab-native';
 export {mainScope,bindCatalog} from './electron/mcp-turn';`;
    const outfile = resolve('node_modules/.t29/control.cjs');
    await build({
        stdin: { contents: src, resolveDir: process.cwd() },
        bundle: true,
        platform: 'node',
        packages: 'external',
        format: 'cjs',
        outfile,
        plugins: [
            {
                name: 'synthetic-approval',
                setup(b) {
                    b.onResolve({ filter: /^\.\/tool-approval$/ }, () => ({ path: 'approval', namespace: 'test' }));
                    b.onLoad({ filter: /.*/, namespace: 'test' }, () => ({
                        contents: 'export const requestToolApproval=async o=>({approved:o.title==="CollabComment"})',
                    }));
                },
            },
        ],
    });
    const { host, dispatchCollabCLI, mainCollabProof, discoverPanel, initialPanelReads, mainScope, bindCatalog } = require(outfile);
    const run = promisify(execFile);
    async function control(group, scenario) {
        const native = ['B2', 'B3'].includes(group),
            flag = group === 'B3' ? '1' : '0',
            http = [];
        const server = createServer(async (req, res) => {
            if (req.method !== 'POST' || req.url !== '/api/iab/collab') return res.writeHead(403).end();
            let data = '';
            for await (const buf of req) data += buf;
            const reply = await dispatchCollabCLI(req.headers['x-alma-thread-id'], req.headers['x-alma-collab-proof'], JSON.parse(data));
            http.push(reply.status);
            res.writeHead(reply.status, { 'content-type': 'application/json' }).end(JSON.stringify(reply.body));
        });
        const ws = new WebSocketServer({ server });
        server.listen(0, '127.0.0.1');
        await once(server, 'listening');
        const port = server.address().port,
            connected = once(ws, 'connection');
        Object.assign(process.env, {
            ALMA_COLLAB_NATIVE: native ? '1' : '0',
            ALMA_COLLAB_REUSE: flag,
            ALMA_COLLAB_PARALLEL: flag,
            ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-pass.json',
        });
        const env = {
            SystemRoot: process.env.SystemRoot,
            Path: process.env.PATH,
            TEMP: process.env.TEMP,
            TMP: process.env.TMP,
            USERPROFILE: resolve('node_modules/.t29'),
            HOME: resolve('node_modules/.t29'),
            NO_PROXY: '*',
        };
        const desktop = run(
            resolve('node_modules/.t29', native ? 'native.exe' : group + '/desktop.test.exe'),
            ['-test.run=^TestCollabSavedEdgeTurn$', '-test.v'],
            {
                env: {
                    ...env,
                    G2_HOST_PORT: String(port),
                    G2_T29: scenario,
                    G2_QUESTION: scenario === 'lost' ? 'Post a comment' : 'List public projects',
                    G2_LATE_FILE: '1',
                    G2_WRITE: scenario === 'lost' ? '1' : '0',
                    G2_WORKSPACE: scenario === 'projects' ? '1' : '0',
                    ALMA_COLLAB_REUSE: flag,
                    ALMA_COLLAB_PARALLEL: flag,
                },
                timeout: 15000,
            }
        );
        let result,
            attempts = 0,
            initial = [];
        try {
            const [socket] = await Promise.race([
                connected,
                desktop.then(() => {
                    throw Error('desktop');
                }),
            ]);
            host.attach(socket);
            if (native) {
                const tools = await discoverPanel(host, 'bound', 'workspace', 'test:m', new AbortController().signal);
                initial = initialPanelReads(tools);
                const scope = mainScope(
                    tools,
                    'bound',
                    'workspace',
                    [],
                    [],
                    () => true,
                    async () => false
                );
                const { catalog } = bindCatalog(tools, scope, new Set(initial));
                if (scenario === 'projects') {
                    result = JSON.stringify(await catalog.CollabSearch.execute({})).includes('Public sibling') ? 'PROJECT_OK' : 'missing';
                } else {
                    scope.discovery.search({ query: 'CollabComment', type: 'builtin' });
                    for (let i = 0; i < 2; i++) {
                        attempts++;
                        result = await catalog.CollabComment.execute({ version: '2', text: 'lost' });
                        if (result !== 'OUTCOME_UNKNOWN') throw Error('unexpected outcome');
                    }
                }
            } else {
                const call = (...args) =>
                    run(process.execPath, [resolve('bin/alma'), 'collab', ...args], {
                        env: { ...env, ALMA_API_URL: 'http://127.0.0.1:' + port, ALMA_THREAD_ID: 'bound', ALMA_COLLAB_PROOF: mainCollabProof('bound') },
                        timeout: 10000,
                    });
                if (scenario === 'projects') result = (await call('projects')).stdout.includes('Public sibling') ? 'PROJECT_OK' : 'missing';
                else {
                    const read = JSON.parse((await call('read')).stdout);
                    if (!read.allowed.comment) throw Error('no access');
                    attempts++;
                    result = await call('comment', read.version, 'lost').then(
                        () => 'unexpected',
                        () => (http.at(-1) === 502 ? 'OUTCOME_UNKNOWN' : 'rejected')
                    );
                }
            }
        } finally {
            ws.clients.forEach(s => s.close());
            ws.close();
            server.close();
            const { stdout } = await desktop;
            const counts = Object.fromEntries([...stdout.match(/T29 end (.+)/)[1].matchAll(/(\w+)=(\d+)/g)].map(m => [m[1], +m[2]]));
            console.log(
                JSON.stringify({
                    group,
                    scenario,
                    initial,
                    http,
                    attempts,
                    result,
                    writes: counts.writes,
                    wrong: counts.wrong,
                    whoami: counts.whoami,
                    projects: counts.projects,
                })
            );
            if (counts.wrong || counts.writes !== (scenario === 'lost' ? 1 : 0) || result !== (scenario === 'lost' ? 'OUTCOME_UNKNOWN' : 'PROJECT_OK'))
                process.exitCode = 1;
        }
    }

    // Each fixture has a different TLS endpoint. Never share a pending-write
    // store across them, and never clear the production guard to run a probe.
    const groups = ['B0', 'B1', 'B2', 'B3'];
    const selected = process.argv[2];
    if (!selected) {
        for (const group of groups) await run(process.execPath, [__filename, group]).then(({ stdout }) => process.stdout.write(stdout));
        return;
    }
    if (!groups.includes(selected)) throw Error('invalid group');
    for (const scenario of ['lost', 'projects']) await control(selected, scenario);
}
main().catch(e => {
    console.error(e.message);
    process.exitCode = 1;
});

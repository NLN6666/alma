import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';

const approvedG1 = '998d6ed8fe9e799ba2c226167807e8281a778cb818260a77700f79e49f0e8679';
export const panelBuiltins = new WeakMap<object, string>();
export const spentReviews = new WeakSet<object>();
export const panelAlternatives = new WeakMap<object, { preferNative: boolean; blocked(args: unknown): boolean }>();
const digest = (text: string) => createHash('sha256').update(text).digest('hex');
const read = (file: string) => readFileSync(file, 'utf8').replaceAll('\r\n', '\n');

const pilotSelectors = ['ALMA_COLLAB_NATIVE', 'ALMA_G3_ROOT', 'ALMA_G1_GATE_EVIDENCE'] as const;
// Reject production after stripping an invalid inherited pilot request, too.
const discardedPilot = new WeakSet<NodeJS.ProcessEnv>();

export function productionPanelMode(env = process.env): boolean {
    return !discardedPilot.has(env) && pilotSelectors.every(key => !Object.hasOwn(env, key)) &&
        (env.ALMA_MCP_SEARCH || 'local') === 'local' && (env.ALMA_MCP_POLICY || 'on') === 'on';
}

function verifyArtifacts(root: string, artifacts: Record<string, string>): boolean {
    const raw = read(resolve(root, 'shared/mcp-g3/dev-migration.json'));
    if (digest(raw) !== '5b59aa2c05ef80c494ce8aab9cae33d02d82e618de7b18634b5c960b430fad38') return false;
    const migrated: Record<string, string> = JSON.parse(raw).artifacts;
    return Object.entries(artifacts).every(([file, hash]) => digest(read(resolve(root, file))) === (migrated[file] ?? hash));
}

export function panelEnabled(env = process.env): boolean {
    const path = env.ALMA_G1_GATE_EVIDENCE;
    if (env.ALMA_LOCAL_MODELS_ONLY !== '1' || env.ALMA_COLLAB_NATIVE !== '1' || !path ||
        (env.ALMA_MCP_SEARCH || 'local') !== 'local' || (env.ALMA_MCP_POLICY || 'on') !== 'on') return false;
    try {
        const raw = read(path);
        if (digest(raw) !== approvedG1) return false;
        const record = JSON.parse(raw);
        return (
            record.runtime.node === process.version &&
            record.runtime.platform === process.platform &&
            record.runtime.arch === process.arch &&
            verifyArtifacts(resolve(dirname(path), '../..'), record.artifacts)
        );
    } catch {
        return false;
    }
}
// The hashes pin the entire approved manifest, including policy and rollback.
export function advisorEnabled(env = process.env): boolean {
    const root = env.ALMA_G3_ROOT;
    if (
        !root ||
        env.ALMA_ADVISOR_DELEGATE !== '1' ||
        env.ALMA_MCP_SEARCH !== 'local' ||
        env.ALMA_MCP_POLICY !== 'on' ||
        !panelEnabled(env) ||
        resolve(env.ALMA_G1_GATE_EVIDENCE!) !== resolve(root, 'shared/mcp-p0/g1-pass.json')
    )
        return false;
    try {
        const pass = read(resolve(root, 'shared/mcp-g2/r8-pass.json'));
        if (digest(pass) !== '3323c57f6ca83f52f9047a3b9f8e17476fe86fbc23e7b41c16407bce9d11202f') return false;
        const record = read(resolve(root, 'shared/mcp-g2/r8/g2-record.json'));
        return (
            digest(record) === JSON.parse(pass).G2.sha256 &&
            verifyArtifacts(root, JSON.parse(record).artifacts)
        );
    } catch {
        return false;
    }
}
export function unavailableInP3(name: string): boolean {
    return /^(?:Collab|Advisor|DelegateAdvisor|AskAdvisor)/i.test(name);
}

export function requireP3Tool(name: string): void {
    if (unavailableInP3(name)) throw Error('GATE_CLOSED');
}

export function registerP3Builtins<T extends Record<string, unknown>>(tools: T): T {
    for (const name of Object.keys(tools)) requireP3Tool(name);
    return Object.preventExtensions(tools);
}

// Drop inherited activation requests before loading plugins or launching
// workers. Status strings are diagnostic only, never proof of acceptance.
export function enforceP3Configuration(env: NodeJS.ProcessEnv) {
    const native = panelEnabled(env);
    if (Object.hasOwn(env, 'ALMA_COLLAB_NATIVE') && !native) discardedPilot.add(env);
    const dropped = [
        ...(native ? [] : ['ALMA_COLLAB_NATIVE']),
        'ALMA_ADVISOR',
        ...(advisorEnabled(env) ? [] : ['ALMA_ADVISOR_LIVE', ...(env.ALMA_ADVISOR_DELEGATE === '0' ? [] : ['ALMA_ADVISOR_DELEGATE'])]),
    ].filter(key => Object.hasOwn(env, key));
    for (const key of dropped) delete env[key];
    return dropped;
}

import { expect, it, vi } from 'vitest';
import { modelFetch, localModelMessage } from './model-destination';
import { execFileSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import { cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { advisorEnabled, panelEnabled, enforceP3Configuration, productionPanelMode } from './mcp-stage';

it('does not reinterpret a stripped pilot selector as a production opt-in', () => {
    const clean = { APP_ROOT: '', VITE_PUBLIC: '' };
    for (const value of ['', '0', '1']) {
        const env = { ...clean, ALMA_COLLAB_NATIVE: value, ALMA_ADVISOR_DELEGATE: '0' };
        expect(productionPanelMode(env)).toBe(false);
        expect(enforceP3Configuration(env)).toEqual(['ALMA_COLLAB_NATIVE']);
        expect(productionPanelMode(env)).toBe(false);
        expect(env.ALMA_ADVISOR_DELEGATE).toBe('0');
    }
    expect(productionPanelMode({ ...clean, ALMA_G3_ROOT: '' })).toBe(false);
    expect(productionPanelMode({ ...clean, ALMA_G1_GATE_EVIDENCE: '' })).toBe(false);
    expect(productionPanelMode({ ...clean, ALMA_MCP_SEARCH: 'legacy' })).toBe(false);
    expect(productionPanelMode({ ...clean, ALMA_MCP_POLICY: 'off' })).toBe(false);
    expect(productionPanelMode(clean)).toBe(true);
});

it('requires the migration for historical evidence and revokes delegation on CLI drift', () => {
    const root = mkdtempSync(join(tmpdir(), 'alma-migration-'));
    const env = {
        ...process.env, ALMA_G3_ROOT: root, ALMA_G1_GATE_EVIDENCE: join(root, 'shared/mcp-p0/g1-pass.json'),
        ALMA_LOCAL_MODELS_ONLY: '1', ALMA_COLLAB_NATIVE: '1', ALMA_MCP_SEARCH: 'local', ALMA_MCP_POLICY: 'on', ALMA_ADVISOR_DELEGATE: '1',
    };
    const copy = (file: string) => cpSync(resolve(file), join(root, file), { recursive: true });
    const lfSha256 = (text: string) => createHash('sha256').update(text.replaceAll('\r\n', '\n')).digest('hex');
    try {
        for (const file of ['shared/mcp-p0', 'shared/mcp-g2', 'server-go/docs', 'server-go/internal/paneltools/catalog.json',
            'electron/collab-t29-control.cjs', 'electron/mcp-g1-replay.sh', 'bin/alma']) copy(file);
        expect(panelEnabled(env)).toBe(false);
        expect(advisorEnabled(env)).toBe(false);
        copy('shared/mcp-g3/dev-migration.json');
        // G1 native panel evidence does not depend on bin/alma, while Advisor
        // must reject the current drifted working-tree CLI.
        const migration = JSON.parse(readFileSync(resolve('shared/mcp-g3/dev-migration.json'), 'utf8')) as {
            base: string;
            artifacts: Record<string, string>;
        };
        const currentCliSha = lfSha256(readFileSync(resolve('bin/alma'), 'utf8'));
        expect(currentCliSha).not.toBe(migration.artifacts['bin/alma']);
        expect(panelEnabled(env)).toBe(true);
        expect(advisorEnabled(env)).toBe(false);
        expect(advisorEnabled({
            ...env,
            ALMA_G3_ROOT: resolve('.'),
            ALMA_G1_GATE_EVIDENCE: resolve('shared/mcp-p0/g1-pass.json'),
        })).toBe(false);

        // Positive control: materialize the exact approved CLI bytes from the
        // manifest's recorded base commit inside the isolated temp copy only.
        const approvedCli = execFileSync('git', ['show', `${migration.base}:bin/alma`], {
            encoding: 'utf8',
            maxBuffer: 32e6,
        });
        expect(lfSha256(approvedCli)).toBe(migration.artifacts['bin/alma']);
        writeFileSync(join(root, 'bin/alma'), approvedCli);
        expect(panelEnabled(env)).toBe(true);
        expect(advisorEnabled(env)).toBe(true);
        expect(advisorEnabled({ ...env, ALMA_LOCAL_MODELS_ONLY: '0' })).toBe(false);
        expect(advisorEnabled({ ...env, ALMA_MCP_SEARCH: 'legacy' })).toBe(false);
        writeFileSync(join(root, 'bin/alma'), 'changed');
        expect(advisorEnabled(env)).toBe(false);
        expect(panelEnabled(env)).toBe(true);
        writeFileSync(join(root, 'electron/mcp-g1-replay.sh'), 'changed');
        expect(panelEnabled(env)).toBe(false);
        expect(advisorEnabled(env)).toBe(false);
    } finally {
        rmSync(root, { recursive: true, force: true });
    }
});

it('blocks a remote endpoint even for the pilot provider and model', async () => {
    vi.stubEnv('ALMA_LOCAL_MODELS_ONLY', '1');
    try {
        const send = vi.fn<typeof fetch>();
        const provider = { id: 'test', baseURL: 'https://cloud.invalid/v1' };
        await expect(modelFetch(send)(provider.baseURL + '/chat/completions', {
            method: 'POST', body: JSON.stringify({ model: 'm' }),
        })).rejects.toThrow(localModelMessage);
        expect(send).not.toHaveBeenCalled();
    } finally {
        vi.unstubAllEnvs();
    }
});

it('C39 rollback restores eligible CLI without overriding explicit disable', () => {
    for (const cli of [undefined, 'off']) {
        const env = { APP_ROOT: '', VITE_PUBLIC: '', ALMA_LOCAL_MODELS_ONLY: '1', ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-record.json', ALMA_COLLAB_NATIVE: '1', ALMA_COLLAB_CLI: cli };
        enforceP3Configuration(env);
        expect(env.ALMA_COLLAB_CLI).toBe(cli);
    }
});

it('C38 accepts only the approved local bundle and closes on rollback', () => {
    const env = { APP_ROOT: '', VITE_PUBLIC: '', ALMA_LOCAL_MODELS_ONLY: '1', ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-pass.json', ALMA_COLLAB_NATIVE: '1', ALMA_ADVISOR: '1' };
    expect(panelEnabled(env)).toBe(true);
    expect(enforceP3Configuration(env)).toEqual(['ALMA_ADVISOR']);
    for (const change of [
        { ALMA_LOCAL_MODELS_ONLY: '' },
        { ALMA_G1_GATE_EVIDENCE: '' },
        { ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-record.json' },
        { ALMA_MCP_POLICY: 'off' },
        { ALMA_MCP_SEARCH: 'legacy' },
        { ALMA_COLLAB_NATIVE: '0' },
    ]) {
        expect(panelEnabled({ ...env, ...change })).toBe(false);
    }
});

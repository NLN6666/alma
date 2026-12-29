import { expect, it } from 'vitest';
import { panelEnabled, enforceP3Configuration } from './mcp-stage';

it('C39 rollback restores eligible CLI without overriding explicit disable', () => {
    for (const cli of [undefined, 'off']) {
        const env = { APP_ROOT: '', VITE_PUBLIC: '', ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-record.json', ALMA_COLLAB_NATIVE: '1', ALMA_COLLAB_CLI: cli };
        enforceP3Configuration(env);
        expect(env.ALMA_COLLAB_CLI).toBe(cli);
    }
});

it('C38 accepts only the approved local bundle and closes on rollback', () => {
    const env = { APP_ROOT: '', VITE_PUBLIC: '', ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-pass.json', ALMA_COLLAB_NATIVE: '1', ALMA_ADVISOR: '1' };
    expect(panelEnabled(env)).toBe(true);
    expect(enforceP3Configuration(env)).toEqual(['ALMA_ADVISOR']);
    for (const change of [
        { ALMA_G1_GATE_EVIDENCE: '' },
        { ALMA_G1_GATE_EVIDENCE: 'shared/mcp-p0/g1-record.json' },
        { ALMA_MCP_POLICY: 'off' },
        { ALMA_MCP_SEARCH: 'legacy' },
        { ALMA_COLLAB_NATIVE: '0' },
    ]) {
        expect(panelEnabled({ ...env, ...change })).toBe(false);
    }
});

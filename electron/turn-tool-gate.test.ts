import { describe, expect, it } from 'vitest';
import { gateChosenTools, toolsChosen } from './turn-tool-gate';

const catalog = Object.fromEntries(
    [
        'ToolSearch',
        'AskUserQuestion',
        'widgetRenderer',
        'widgetReadme',
        'pieChart',
        'barChart',
        'Write',
        'Read',
        'Bash',
        'BashOutput',
        'KillShell',
        'WebSearch',
        'Skill',
    ].map(n => [n, n])
);

describe('turn tool gate', () => {
    it('reads Auto and an absent list as not chosen', () => {
        expect(toolsChosen(['__auto__'])).toBe(false);
        expect(toolsChosen(undefined)).toBe(false);
        expect(toolsChosen([])).toBe(true);
        expect(toolsChosen(['WebSearch'])).toBe(true);
        expect(toolsChosen(['Read', '__auto__'])).toBe(true);
    });

    it('leaves nothing callable when every box is cleared', () => {
        const r = gateChosenTools(catalog, ['ToolSearch', 'AskUserQuestion', 'Write'], { toolKeys: [], skillRequiredTools: [], artifacts: false });
        expect(r).toEqual({ catalog: {}, activeTools: [] });
        expect(r.activeTools).not.toContain('ToolSearch');
        expect(r.activeTools).not.toContain('Write');
    });

    it('does not expand a manual selection through skills or companions', () => {
        const r = gateChosenTools(catalog, [], { toolKeys: ['WebSearch'], skillRequiredTools: ['Bash', 'Skill'], artifacts: false });
        expect(r.catalog).toHaveProperty('WebSearch');
        for (const t of ['Bash', 'BashOutput', 'KillShell', 'Skill']) expect(r.catalog).not.toHaveProperty(t);
        expect(r.catalog).not.toHaveProperty('Write');
        expect(r.activeTools).toContain('WebSearch');
    });

    it('excludes unpicked artifact tools in artifact mode', () => {
        const r = gateChosenTools(catalog, [], { toolKeys: [], skillRequiredTools: [], artifacts: true });
        expect(r.catalog).not.toHaveProperty('Write');
        expect(r.catalog).not.toHaveProperty('ToolSearch');
    });
});

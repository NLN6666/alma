/**
 * A chat that picked its tools by hand (the composer's Tools list, not Auto)
 * gets those tools and nothing more. The catalog used to stay whole so
 * ToolSearch, or a by-name call (deferredToolsCalled), could still load any
 * tool — with every box cleared the model still wrote files with Write
 * (Discord report: "this tool I didn't select, it shouldn't be callable").
 *
 * Display tools also require explicit selection. Prior discovery and
 * ToolSearch cannot extend a manual selection.
 */

const AUTO_TOOL_SELECTION = '__auto__';

/** Whether the turn's tool list was picked by hand (a list, not Auto, not absent). */
export function toolsChosen(toolKeys: readonly string[] | null | undefined): toolKeys is readonly string[] {
    return Array.isArray(toolKeys) && !(toolKeys.length === 1 && toolKeys[0] === AUTO_TOOL_SELECTION);
}

/** The catalog without ToolSearch: a chosen list has nothing for it to find. */
export function dropToolSearch<T>(catalog: Record<string, T> | undefined): Record<string, T> | undefined {
    if (!catalog || !('ToolSearch' in catalog)) return catalog;
    const { ToolSearch: _ts, ...rest } = catalog;
    return rest;
}

/** The catalog and active list cut down to the turn's own tools. */
export function gateChosenTools<T>(
    catalog: Record<string, T>,
    activeTools: readonly string[],
    req: { toolKeys: readonly string[]; skillRequiredTools: readonly string[]; artifacts: boolean; extra?: readonly string[] }
): { catalog: Record<string, T>; activeTools: string[] } {
    const allow = new Set(req.toolKeys);
    allow.delete('ToolSearch');
    const out: Record<string, T> = {};
    for (const [name, tool] of Object.entries(catalog)) {
        if (allow.has(name)) out[name] = tool;
    }
    const active = new Set(activeTools.filter(name => Object.hasOwn(out, name)));
    for (const name of allow) if (Object.hasOwn(out, name)) active.add(name);
    return { catalog: out, activeTools: [...active] };
}

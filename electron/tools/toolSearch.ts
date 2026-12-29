import { tool, zodSchema } from 'ai';
import { z } from 'zod';
import { generateText } from 'ai';
import { getEffectiveToolModel } from '../tool-model';
import { parseModelString } from '../model-utils';
import { getAIModelByProviderId } from '../ai-model';
import { builtInTools } from './builtInTools';
import crypto from 'node:crypto';
import { getPluginToolsInfo, pluginToolIdToApiName } from './pluginTools';
import { invocation, operations } from '../mcp-policy';
import { toolHooksContext } from './toolHooks';
import { searchableBuiltins } from '../turn-skill-gate';

const TOOLSEARCH_CACHE_TTL_MS = 30 * 60 * 1000;

type CachedToolSearch = {
    expiresAt: number;
    value: z.infer<typeof toolSearchOutputSchema>;
};

const caches = new WeakMap<object, Map<string, CachedToolSearch>>();

function stableToolsSnapshotHash(mcpTools: MCPToolInfo[], pluginTools: PluginToolInfo[], builtinNames: string[]): string {
    const payload = {
        mcp: mcpTools,
        plugin: pluginTools,
        builtin: [...builtinNames].sort(),
    };

    return crypto.createHash('sha1').update(JSON.stringify(payload)).digest('hex');
}

function getCachedResult(toolSearchCache: Map<string, CachedToolSearch>, cacheKey: string): z.infer<typeof toolSearchOutputSchema> | undefined {
    const cached = toolSearchCache.get(cacheKey);
    if (!cached) return undefined;
    if (Date.now() > cached.expiresAt) {
        toolSearchCache.delete(cacheKey);
        return undefined;
    }
    return cached.value;
}

function setCachedResult(toolSearchCache: Map<string, CachedToolSearch>, cacheKey: string, value: z.infer<typeof toolSearchOutputSchema>): void {
    if (toolSearchCache.size >= 128) toolSearchCache.clear();
    toolSearchCache.set(cacheKey, {
        expiresAt: Date.now() + TOOLSEARCH_CACHE_TTL_MS,
        value: structuredClone(value),
    });
}

// Tool type enum
const ToolType = z.enum(['builtin', 'mcp', 'plugin', 'all']);

// Input schema for tool search
const toolSearchInputSchema = z.object({
    query: z.string().trim().min(1).max(2048),
    server: z.array(z.string().trim().min(1)).min(1).optional(),
    resource: z.array(z.string().trim().min(1)).optional(),
    operation: z.array(z.enum(operations)).optional(),
    type: ToolType.optional()
        .default('all')
        .describe('Filter by tool type: "builtin" for built-in tools, "mcp" for MCP server tools, "plugin" for plugin-registered tools, or "all" for all'),
    limit: z.number().int().positive().max(50).optional(),
});

// Tool result schema
const toolResultSchema = z.object({
    id: z.string(),
    name: z.string(),
    type: z.enum(['builtin', 'mcp', 'plugin']),
    description: z.string().optional(),
    serverName: z.string().optional(),
    pluginId: z.string().optional(),
    inputSchema: z.any().optional(),
});

// Output schema for tool search
const toolSearchOutputSchema = z.object({
    query: z.string(),
    found: z.number(),
    tools: z.array(toolResultSchema),
    candidates: z.array(toolResultSchema).optional(),
    status: z.string().optional(),
    catalogRevision: z.string().optional(),
    reasoning: z.string().optional(),
    error: z.string().optional(),
});

// Built-in tool descriptions (core tools only — extended capabilities are skills)
const BUILTIN_TOOL_DESCRIPTIONS: Record<string, string> = {
    Bash: 'Run shell commands - useful when user asks to run commands, scripts, or system operations',
    BashOutput: 'Get output from running shell commands - useful for checking command results',
    KillShell: 'Terminate running shell commands - useful when user wants to stop a process',
    Read: 'Read file contents - useful when user mentions specific files or asks about file content',
    Write: 'Create or overwrite files - useful when user asks to create new files',
    Edit: 'Modify files using structured patches - useful when user asks to modify or edit code/files',
    Glob: 'Find files matching glob patterns - useful when user mentions file patterns or asks to find files',
    Grep: 'Search file contents with ripgrep - useful when user asks to search for text in files',
    Task: 'Launch sub-agents for complex multi-step tasks - useful for complex operations requiring multiple steps',
    Skill: 'Invoke skills for extended capabilities (web search, memory, voice, todos, notebooks, etc.)',
    SlashCommand: 'Execute custom slash commands - useful when user types slash commands',
    ToolSearch: 'Search and discover available tools by name or description',
};

interface MCPToolInfo {
    id: string;
    name: string;
    description: string;
    serverName: string;
    inputSchema?: Record<string, unknown>;
}

interface PluginToolInfo {
    id: string;
    name: string;
    pluginId: string;
    description: string;
}

/**
 * Build the tool search prompt
 */
function buildToolSearchPrompt(
    mcpTools: MCPToolInfo[],
    pluginTools: PluginToolInfo[],
    searchType: 'builtin' | 'mcp' | 'plugin' | 'all',
    builtinNames: string[]
): string {
    let toolDescriptions = '';

    // Add built-in tools
    if (searchType === 'builtin' || searchType === 'all') {
        const builtinDescriptions = builtinNames.map(name => `- ${name}: [builtin] ${BUILTIN_TOOL_DESCRIPTIONS[name] || `Built-in tool: ${name}`}`).join('\n');
        toolDescriptions += `Built-in tools:\n${builtinDescriptions}`;
    }

    // Add MCP tools
    if ((searchType === 'mcp' || searchType === 'all') && mcpTools.length > 0) {
        const mcpDescriptions = mcpTools.map(tool => `- ${tool.id}: [MCP:${tool.serverName}] ${tool.description}`).join('\n');
        if (toolDescriptions) {
            toolDescriptions += '\n\n';
        }
        toolDescriptions += `MCP tools:\n${mcpDescriptions}`;
    }

    // Add plugin tools — listed under their CALLABLE (API-safe) name. The internal
    // id ("pluginId.toolName") is not a valid tool name at runtime; returning it
    // made ToolSearch results uncallable and broke dynamic activation (which
    // checks the returned id against the catalog keys).
    if ((searchType === 'plugin' || searchType === 'all') && pluginTools.length > 0) {
        const pluginDescriptions = pluginTools.map(tool => `- ${pluginToolIdToApiName(tool.id)}: [plugin:${tool.pluginId}] ${tool.description}`).join('\n');
        if (toolDescriptions) {
            toolDescriptions += '\n\n';
        }
        toolDescriptions += `Plugin tools:\n${pluginDescriptions}`;
    }

    return `You are a tool search assistant. Your task is to find tools that match the user's search query.

Available tools:
${toolDescriptions}

Based on the search query, select all tools that are relevant. Return your response as a JSON object with:
- "tools": an array of tool IDs that match the search query
- "reasoning": a brief explanation of why these tools were selected

Guidelines:
1. Select tools that semantically match what the user is looking for
2. Include tools that could help accomplish the described task
3. If the query is broad, include multiple relevant tools
4. If no tools match, return an empty array
5. For MCP tools, use the full tool ID (e.g., "serverName__toolName")
6. For plugin tools, use the full tool ID exactly as listed (e.g., "plugin--pluginId--toolName")

Example responses:
- Query "file operations": {"tools": ["Read", "Write", "Edit", "Glob"], "reasoning": "These tools handle file reading, writing, editing, and searching"}
- Query "web scraping": {"tools": ["WebFetch", "WebSearch"], "reasoning": "WebFetch retrieves URL contents, WebSearch finds information online"}
- Query "run scripts": {"tools": ["Bash", "BashOutput"], "reasoning": "Bash executes shell commands, BashOutput retrieves their output"}
- Query "nothing related": {"tools": [], "reasoning": "No tools match this query"}`;
}

export const toolSearchTool = tool({
    description: 'Discover available tools by name or intent. Only tools (not candidates) load next step. Use an exact ID to disambiguate.',
    inputSchema: zodSchema(toolSearchInputSchema),
    outputSchema: zodSchema(toolSearchOutputSchema),
    execute: async input => {
        const parsedInput = toolSearchInputSchema.safeParse(input);
        if (!parsedInput.success) return { query: '', found: 0, tools: [], error: 'INVALID_ARGUMENTS' };
        const { query, type, limit = 20, server } = parsedInput.data;
        const scope = invocation.getStore()?.scope;
        const discovery = scope?.discovery;
        if (process.env.ALMA_MCP_SEARCH !== 'legacy') {
            if (!discovery) return { query, found: 0, tools: [], error: 'SCOPE_DENIED' };
            try {
                return discovery.search(parsedInput.data);
            } catch {
                // Convert an unavailable catalog at the model boundary. Never offer the raw registry.
                return { query, found: 0, tools: [], candidates: [], status: 'SEARCH_UNAVAILABLE', error: 'SEARCH_UNAVAILABLE' };
            }
        }
        if (!scope || !discovery || scope.role !== 'main' || !scope.current()) return { query, found: 0, tools: [], error: 'SCOPE_DENIED' };
        try {
            // Get MCP tools
            const mcpTools = discovery.rows
                .filter(r => r.source === 'mcp' && discovery.allowed(r.apiName) && (!server || server.includes(r.server)))
                .map(r => ({ id: r.apiName, name: r.raw.name, description: r.raw.description ?? '', serverName: r.server, inputSchema: r.raw.inputSchema }));

            // Get plugin tools
            const pluginTools = server ? [] : getPluginToolsInfo().filter(t => discovery.allowed(pluginToolIdToApiName(t.id)));

            // The built-ins the turn can call (ToolSearch itself excluded): a tool left
            // out of the turn's catalog (Skill with skills off) is never offered.
            const builtinNames = server
                ? []
                : searchableBuiltins(Object.keys(builtInTools), toolHooksContext.getContext()?.toolCatalog).filter(n => !discovery || discovery.allowed(n));
            const toolsHash = stableToolsSnapshotHash(mcpTools, pluginTools, builtinNames);
            const cacheKey = crypto
                .createHash('sha256')
                .update(JSON.stringify([parsedInput.data, toolsHash]))
                .digest('hex');
            const cache = caches.get(scope) ?? new Map<string, CachedToolSearch>();
            caches.set(scope, cache);
            const cached = getCachedResult(cache, cacheKey);
            if (cached) {
                discovery.activate(cached.tools.map(t => t.id));
                return structuredClone(cached);
            }
            // Get tool model
            const toolModelResult = await getEffectiveToolModel();
            const toolModelString = toolModelResult.model ?? undefined;

            if (!toolModelString) {
                return {
                    query,
                    found: 0,
                    tools: [],
                    error: 'No tool model configured',
                };
            }

            const parsedModel = parseModelString(toolModelString);
            if (!parsedModel) {
                return {
                    query,
                    found: 0,
                    tools: [],
                    error: 'Invalid tool model format',
                };
            }

            const { providerId, modelId } = parsedModel;

            // Get AI model (handles both database and plugin providers)
            const aiModel = await getAIModelByProviderId(providerId, modelId, { minimalReasoning: true });
            if (!aiModel) {
                return {
                    query,
                    found: 0,
                    tools: [],
                    error: 'Tool model provider not available',
                };
            }

            // Build search prompt
            if (!scope.current() || !mcpTools.every(t=>discovery.allowed(t.id))) return {query,found:0,tools:[],error:'STALE_CONTEXT'};
            const systemPrompt = buildToolSearchPrompt(mcpTools, pluginTools, type, builtinNames);
            const result = await generateText({
                model: aiModel,
                instructions: systemPrompt,
                prompt: `Search query: "${query}"\n\nFind all tools that match this query and return as JSON.`,
            });

            // Parse response
            const responseText = result.text.trim();
            let parsed: { tools?: string[]; reasoning?: string };

            try {
                const jsonMatch = responseText.match(/\{[\s\S]*\}/);
                if (jsonMatch) {
                    parsed = JSON.parse(jsonMatch[0]);
                } else {
                    parsed = JSON.parse(responseText);
                }
            } catch {
                return {
                    query,
                    found: 0,
                    tools: [],
                    error: 'Failed to parse search results',
                };
            }

            // Build result tools with full info
            const selectedToolIds = parsed.tools || [];
            const mcpToolMap = new Map(mcpTools.map(t => [t.id, t]));
            // Index plugin tools by BOTH the callable API name and the internal id —
            // the search model may echo either form.
            const pluginToolMap = new Map(pluginTools.flatMap(t => [[pluginToolIdToApiName(t.id), t] as const, [t.id, t] as const]));
            const results: Array<z.infer<typeof toolResultSchema>> = [];

            const seenResultIds = new Set<string>();
            for (const toolId of selectedToolIds) {
                if (results.length >= limit) break;

                // Check if it's a built-in tool
                if (builtinNames.includes(toolId)) {
                    if (type === 'builtin' || type === 'all') {
                        results.push({
                            id: toolId,
                            name: toolId,
                            type: 'builtin',
                            description: BUILTIN_TOOL_DESCRIPTIONS[toolId],
                        });
                    }
                }
                // Check if it's an MCP tool
                else if (mcpToolMap.has(toolId)) {
                    if (type === 'mcp' || type === 'all') {
                        const mcpTool = mcpToolMap.get(toolId)!;
                        results.push({
                            id: mcpTool.id,
                            name: mcpTool.name,
                            type: 'mcp',
                            description: mcpTool.description,
                            serverName: mcpTool.serverName,
                            inputSchema: mcpTool.inputSchema,
                        });
                    }
                }
                // Check if it's a plugin tool
                else if (pluginToolMap.has(toolId)) {
                    if (type === 'plugin' || type === 'all') {
                        const pluginTool = pluginToolMap.get(toolId)!;
                        results.push({
                            // The CALLABLE name — matches the catalog key, so the model can
                            // invoke it directly and dynamic activation recognizes it.
                            id: pluginToolIdToApiName(pluginTool.id),
                            name: pluginTool.name,
                            type: 'plugin',
                            description: pluginTool.description,
                            pluginId: pluginTool.pluginId,
                        });
                    }
                }
            }

            const dedupedResults = results.filter(r => {
                if (seenResultIds.has(r.id)) return false;
                seenResultIds.add(r.id);
                return true;
            });

            if (!scope.current() || !mcpTools.every(t=>discovery.allowed(t.id))) return {query,found:0,tools:[],error:'STALE_CONTEXT'};
            const finalResult = {
                query,
                found: dedupedResults.length,
                tools: dedupedResults,
            };

            finalResult.tools = finalResult.tools.filter(t => discovery.allowed(t.id)).slice(0, 3);
            finalResult.found = finalResult.tools.length;
            discovery.activate(finalResult.tools.map(t => t.id));
            setCachedResult(cache, cacheKey, finalResult);
            return finalResult;
        } catch {
            return {
                query,
                found: 0,
                tools: [],
                error: 'SEARCH_UNAVAILABLE',
            };
        }
    },
});

// A bridge without a scope-bound search contract must call the Node implementation.

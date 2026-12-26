/**
 * Shared structured task graph & deterministic Mermaid DAG generator.
 *
 * Mirrors server-go/internal/taskgraph/mermaid.go; the canonical scenarios in
 * shared/lib/testdata/task_graph_vectors.json pin both implementations byte-for-byte.
 *
 * IMPORTANT: Compatible with Alma's native MyGo Mermaid parser
 * (desktop-native/internal/app/messages_md_mermaid.go):
 *   - merStatements splits lines on `;` EVEN inside quoted strings
 *   - parseNode ends a quoted label at the first `"`
 * Therefore sanitizeMermaidLabel replaces `;` with `,`, `"` with `'`, strips
 * control newlines to spaces, and escapes brackets/pipes safely.
 */

export type TaskNodeType = 'task' | 'experiment' | 'decision' | 'hypothesis' | 'verification' | 'artifact';
export type TaskNodeStatus = 'pending' | 'in_progress' | 'done' | 'rejected' | 'blocked' | 'invalidated' | 'superseded';
export type TaskEdgeRelation = 'depends_on' | 'derived_from' | 'contradicts' | 'supersedes' | 'verifies';

export interface TaskEvidenceRef {
    id: string;
    kind?: 'archive' | 'file' | 'commit' | 'report' | 'post' | 'url';
    ref: string;
    note?: string;
}

export interface TaskGraphNode {
    graphId: string;
    id: string;
    scope: 'personal' | 'project' | 'swarm' | 'team';
    projectId?: string | null;
    swarmId?: string | null;
    threadId?: string | null;
    agentId?: string | null;
    type: TaskNodeType;
    title: string;
    status: TaskNodeStatus;
    expect?: string | null;
    actual?: string | null;
    summary?: string | null;
    evidence: TaskEvidenceRef[];
    revision: number;
    allowPromotion: boolean;
    needsReverify?: boolean;
    updatedBy?: string | null;
    createdAt: string;
    updatedAt: string;
}

export interface TaskGraphEdge {
    graphId: string;
    fromNodeId: string;
    toNodeId: string;
    relation: TaskEdgeRelation;
    note?: string | null;
    createdAt: string;
}

export interface TaskGraphSnapshot {
    graphId: string;
    scope?: string;
    projectId?: string | null;
    swarmId?: string | null;
    revision: number;
    nodes: TaskGraphNode[];
    edges: TaskGraphEdge[];
    changedNodes?: TaskGraphNode[];
}

export const VALID_NODE_TYPES = new Set<string>(['task', 'experiment', 'decision', 'hypothesis', 'verification', 'artifact']);
export const VALID_NODE_STATUSES = new Set<string>(['pending', 'in_progress', 'done', 'rejected', 'blocked', 'invalidated', 'superseded']);
export const VALID_EDGE_RELATIONS = new Set<string>(['depends_on', 'derived_from', 'contradicts', 'supersedes', 'verifies']);

/**
 * Sanitizes text for inclusion inside a quoted Mermaid node/edge label so
 * MyGo's native parser (and standard Mermaid.js) never mis-splits a line.
 */
export function sanitizeMermaidLabel(raw: string | null | undefined, maxLen = 72): string {
    if (!raw) return '';
    let s = String(raw)
        .replace(/[\r\n\t]+/g, ' ')
        .replace(/;/g, ',')
        .replace(/"/g, "'")
        .replace(/\|/g, '/')
        .replace(/\[/g, '(')
        .replace(/\]/g, ')')
        .replace(/\{/g, '(')
        .replace(/\}/g, ')')
        .replace(/\s+/g, ' ')
        .trim();
    if (s.length > maxLen) {
        s = `${s.slice(0, maxLen - 1)}…`;
    }
    return s;
}

/** Converts an arbitrary node id to a safe Mermaid node identifier. */
export function merSafeId(id: string): string {
    const cleaned = String(id || '')
        .trim()
        .replace(/[^A-Za-z0-9_-]/g, '_');
    if (!cleaned) return 'node';
    if (!/^[A-Za-z0-9_]/.test(cleaned)) return `n_${cleaned}`;
    return cleaned;
}

function formatNodeLine(node: TaskGraphNode): string {
    const sid = merSafeId(node.id);
    const title = sanitizeMermaidLabel(node.title, 48) || sid;
    const metaParts: string[] = [node.status];
    if (node.agentId) {
        metaParts.push(`@${sanitizeMermaidLabel(node.agentId, 24)}`);
    }
    if (node.evidence && node.evidence.length > 0) {
        metaParts.push(`ev:${node.evidence.length}`);
    }
    if (node.needsReverify) {
        metaParts.push('!reverify');
    }
    const label = `"${sanitizeMermaidLabel(node.id, 24)} · ${title}<br/>${metaParts.join(' · ')}"`;
    if (node.status === 'done') {
        return `    ${sid}([${label}])`;
    }
    if (node.status === 'rejected' || node.status === 'invalidated') {
        return `    ${sid}{{${label}}}`;
    }
    if (node.type === 'decision' || node.type === 'verification') {
        return `    ${sid}{${label}}`;
    }
    return `    ${sid}[${label}]`;
}

function formatEdgeLine(edge: TaskGraphEdge): string {
    const from = merSafeId(edge.fromNodeId);
    const to = merSafeId(edge.toNodeId);
    switch (edge.relation) {
        case 'depends_on':
            // Topological flow: prerequisite (to) --> dependent (from)
            return `    ${to} --> ${from}`;
        case 'derived_from':
            return `    ${to} -->|derived| ${from}`;
        case 'verifies':
            return `    ${to} -->|verify| ${from}`;
        case 'contradicts':
            return `    ${from} -.->|contradicts| ${to}`;
        case 'supersedes':
            return `    ${from} ==>|supersedes| ${to}`;
        default:
            return `    ${to} --> ${from}`;
    }
}

/**
 * Generates deterministic Mermaid flowchart TD text from structured graph rows.
 * Nodes and edges are sorted so identical database state always produces
 * identical Mermaid output.
 */
export function renderTaskGraphMermaid(nodes: TaskGraphNode[], edges: TaskGraphEdge[]): string {
    if (!nodes || nodes.length === 0) return '';
    const sortedNodes = [...nodes].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    const nodeIds = new Set(sortedNodes.map(n => n.id));
    const sortedEdges = [...(edges || [])]
        .filter(e => nodeIds.has(e.fromNodeId) && nodeIds.has(e.toNodeId))
        .sort((a, b) => {
            if (a.relation !== b.relation) return a.relation < b.relation ? -1 : 1;
            if (a.fromNodeId !== b.fromNodeId) return a.fromNodeId < b.fromNodeId ? -1 : 1;
            return a.toNodeId < b.toNodeId ? -1 : a.toNodeId > b.toNodeId ? 1 : 0;
        });

    const lines: string[] = ['flowchart TD'];
    for (const n of sortedNodes) lines.push(formatNodeLine(n));
    for (const e of sortedEdges) lines.push(formatEdgeLine(e));
    return lines.join('\n');
}

/**
 * Renders the compact LLM working-memory block injected into Swarm prompts,
 * delta wakes, and project working memory views.
 */
export function formatTaskGraphContext(
    snapshot: TaskGraphSnapshot,
    opts?: { sinceRevision?: number; cliPrefix?: string; maxChars?: number }
): string {
    if (!snapshot.nodes || snapshot.nodes.length === 0) return '';
    const cli = opts?.cliPrefix || (snapshot.swarmId ? 'alma swarm' : 'alma graph');
    const counts: Record<string, number> = {};
    for (const n of snapshot.nodes) {
        counts[n.status] = (counts[n.status] ?? 0) + 1;
    }
    const countSummary = Object.entries(counts)
        .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
        .map(([k, v]) => `${k}:${v}`)
        .join(' ');

    const lines: string[] = [
        `## Task Graph (${snapshot.graphId}, rev ${snapshot.revision}, ${countSummary})`,
        '',
        '```mermaid',
        renderTaskGraphMermaid(snapshot.nodes, snapshot.edges),
        '```',
    ];

    const rejected = [...snapshot.nodes]
        .filter(n => n.status === 'rejected' || n.status === 'invalidated')
        .sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    if (rejected.length > 0) {
        lines.push('', 'Rejected / invalidated paths (do not retry blindly):');
        for (const n of rejected) {
            const detail = n.actual || n.summary || n.expect || n.title;
            const evIds = n.evidence.map(e => e.id).filter(Boolean);
            const evSuffix = evIds.length > 0 ? ` [evidence: ${evIds.join(', ')}]` : '';
            lines.push(`- ✗ ${n.id} (${n.title}): ${sanitizeMermaidLabel(detail, 140)}${evSuffix}`);
        }
    }

    if (opts?.sinceRevision !== undefined && opts.sinceRevision > 0) {
        const delta = (snapshot.changedNodes ?? snapshot.nodes.filter(n => n.revision > opts.sinceRevision!)).sort((a, b) =>
            a.id < b.id ? -1 : a.id > b.id ? 1 : 0
        );
        if (delta.length > 0) {
            lines.push('', `Updated since rev ${opts.sinceRevision}: ${delta.map(n => `${n.id}(${n.status})`).join(', ')}`);
        }
    }

    const reverify = snapshot.nodes.filter(n => n.needsReverify).sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    if (reverify.length > 0) {
        lines.push('', `Needs re-verification: ${reverify.map(n => n.id).join(', ')}`);
    }

    lines.push('', `Inspect node evidence with \`${cli} evidence <nodeId>\`. Update state with \`${cli} node <nodeId> ...\`.`);

    let out = lines.join('\n');
    if (opts?.maxChars && out.length > opts.maxChars) {
        out = `${out.slice(0, opts.maxChars - 1)}…`;
    }
    return out;
}

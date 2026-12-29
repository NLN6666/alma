import { digest, type RecordInfo, type Scope, type operations } from '../mcp-policy';

export type Search = {
    query: string;
    type?: 'all' | 'mcp' | 'builtin' | 'plugin';
    server?: string[];
    resource?: string[];
    operation?: (typeof operations)[number][];
    limit?: number;
};
const vocabulary: Record<string, string> = {
    task: '任务 卡片',
    get_task: '任务详情 任务 详情',
    list_tasks: '任务列表',
    search_tasks: '找卡片 搜索任务',
    claim: '领取 认领',
    submit: '送审 提交',
    start: '启动 开始',
    delivery: '交付 交付包',
    pr: '合并请求 合入申请',
    get_pr: '合并请求 详情',
    list_prs: '查找 待审核 合并请求',
    diff: '差异 对比',
    check: '检查 检查结果 ci',
    rerun: '重跑 重新运行 重新执行 流水线',
    merge: '合并 head',
    log: '日志',
    comment: '评论',
    post: '添加 发表',
    dependency: '前置 依赖',
    attachment: '附件',
    due_date: '截止 日期',
    title: '名字 标题 重命名',
    item: '清单 打勾',
    issue: '缺陷 工单 问题',
    close: '关闭 关掉',
    approve: '审查 通过',
    reviewer: '审查人',
    tree: '目录结构',
    branch: '分支',
    delete: '删除 移除',
    tag: '版本标签 release 标签',
    file: '文件',
    run: '运行 workflow',
    project: '项目',
    get_project: '项目 摘要',
    list_projects: '公开 workspace 项目',
    member: '成员 人员',
    people: '成员 人员',
    policy: '策略',
    create: '创建 新建 发个',
    list: '列出 有哪些 列表',
    search: '搜索 找',
    get: '读取 查看',
    release: '发布说明',
    blame: '修改人',
    fork: '分叉',
    license: '授权条款',
    patch: '补丁',
    milestone: '里程碑',
    repo: '仓库',
    board: '看板',
    progress: '完成度 进度',
    event: '变更 动态',
    owner: '负责',
    estimate: '估时',
    risk: '风险',
    priority: '优先级',
    label: '标签',
    team: '团队',
    budget: '预算',
    calendar: '日程',
    sprint: '迭代',
    activity: '活跃度',
};
export const norm = (s: string) => s.normalize('NFKC').trim().toLowerCase();
export function tokens(s: string) {
    const out: string[] = [];
    for (const m of s.normalize('NFKC').matchAll(/[a-zA-Z0-9_-]+|\p{Script=Han}+/gu)) {
        const word = m[0];
        if (/\p{Script=Han}/u.test(word)) {
            const chars = Array.from(word);
            if (chars.length === 1) out.push(word);
            for (let i = 1; i < chars.length; i++) out.push(chars[i - 1] + chars[i]);
        } else {
            const parts = word
                .replace(/([a-z])([A-Z])/g, '$1_$2')
                .toLowerCase()
                .split(/[_-]+/)
                .filter(Boolean);
            if (parts.length > 1) out.push(norm(word));
            for (const part of parts)
                out.push(
                    part
                        .replace(/ies$/, 'y')
                        .replace(/ches$/, 'ch')
                        .replace(/([^s])s$/, '$1')
                );
        }
    }
    return out;
}
function document(r: RecordInfo) {
    const names = new Set([r.raw.name, r.resource, ...tokens(r.raw.name), ...tokens(r.resource)]);
    const aliases = [...names].map(k => (Object.hasOwn(vocabulary, k) ? vocabulary[k] : '')).join(' ');
    const tf = new Map<string, number>();
    const words = tokens([r.apiName, r.raw.name, r.server, r.resource, ...r.aliases, aliases, r.raw.description?.slice(0, 1024)].join(' '));
    for (const word of words) tf.set(word, (tf.get(word) ?? 0) + 1);
    return {
        r,
        tf,
        length: words.length,
        bytes: Buffer.byteLength(JSON.stringify({ name: r.apiName, description: r.raw.description, parameters: r.raw.inputSchema })),
    };
}
export function summary(rows: RecordInfo[]) {
    const servers = new Map<string, Set<string>>();
    for (const r of rows)
        if (r.source === 'mcp') {
            const tags = servers.get(r.server) ?? new Set();
            tags.add(r.operation);
            if (/^[a-z0-9_]{1,40}$/.test(r.resource)) tags.add(r.resource);
            servers.set(r.server, tags);
        }
    return [...servers]
        .map(([server, tags]) => JSON.stringify(server.slice(0, 64)) + ' ' + [...tags].join(' ').slice(0, 180))
        .join('\n')
        .slice(0, 1536);
}
const byKey = (a: RecordInfo, b: RecordInfo) => Buffer.compare(Buffer.from(a.key), Buffer.from(b.key));
export class LocalIndex {
    private docs: ReturnType<typeof document>[];
    private cache = new Map<string, string[]>();
    readonly revision: string;
    constructor(
        rows: RecordInfo[],
        private scope: Scope,
        private aliases: Record<string, string> = {}
    ) {
        this.docs = rows.map(document);
        this.revision = digest(['bm25-v1', 1.2, 0.75, rows.map(r => r.revision), aliases, scope.principal, scope.workspace, scope.role, scope.policyRevision]);
    }
    search(input: Search, allowed: (name: string) => boolean, budget = 32768, maxLoad = 3) {
        const { query, type = 'all', limit = 5 } = input;
        const q = norm(query);
        const empty = (status: string) => ({ query, found: 0, tools: [], candidates: [], status, catalogRevision: this.revision });
        if (!this.scope.current()) return empty('STALE_CONTEXT');
        if (!q || !Number.isInteger(limit) || limit < 1 || limit > 50) return empty('INVALID_ARGUMENTS');
        let docs = this.docs.filter(({ r }) => (type === 'all' || r.source === type) && allowed(r.apiName));
        if (input.server) {
            const servers = new Set(docs.filter(d => d.r.source === 'mcp').map(d => d.r.server));
            const wanted = new Set<string>();
            for (const s of input.server) {
                const matches = servers.has(s) ? [s] : [...servers].filter(name => this.aliases[name] === s);
                if (matches.length !== 1) return { ...empty(matches.length ? 'AMBIGUOUS_SERVER' : 'NO_MATCH'), servers: matches };
                wanted.add(matches[0]);
            }
            docs = docs.filter(d => wanted.has(d.r.server) && d.r.source === 'mcp');
        }
        let exact = docs.filter(({ r }) => norm(r.apiName) === q);
        if (/^[a-z0-9_-]+__[a-z0-9_-]+$/.test(q) && exact.length !== 1) return empty('NO_MATCH');
        if (!exact.length && input.server?.length) exact = docs.filter(({ r }) => norm(r.raw.name) === q);
        const key = digest([
            this.revision,
            docs.map(d => d.r.key),
            q,
            type,
            limit,
            ...[input.operation, input.resource, input.server].map(a => [...new Set(a?.map(norm))].sort()),
        ]);
        let ids = this.cache.get(key);
        if (!ids) {
            const terms = new Set(tokens(query));
            const average = docs.reduce((sum, d) => sum + d.length, 0) / (docs.length || 1) || 1;
            const scores = docs.map(() => 0);
            for (const term of terms) {
                const n = docs.filter(d => d.tf.has(term)).length;
                if (!n) continue;
                const idf = Math.log(1 + (docs.length - n + 0.5) / (n + 0.5));
                docs.forEach((d, i) => {
                    const f = d.tf.get(term) ?? 0;
                    scores[i] += (idf * f * 2.2) / (f + 1.2 * (0.25 + (0.75 * d.length) / average));
                });
            }
            const max = Math.max(0, ...scores) || 1;
            const ranked = docs
                .map(({ r }, i) => {
                    const resource = input.resource?.some(v => norm(v) === norm(r.resource));
                    const score = scores[i] / max + (resource ? 0.2 : 0) + (input.operation?.includes(r.operation) ? 0.1 : 0);
                    return { r, score, hit: scores[i] > 0 || resource };
                })
                .filter(d => d.hit)
                .sort((a, b) => b.score - a.score || byKey(a.r, b.r));
            ids = (exact.length === 1 ? exact : ranked).map(d => d.r.apiName);
            if (this.cache.size >= 128) this.cache.clear();
            this.cache.set(key, ids);
        }
        if (!ids.length) return empty('NO_MATCH');
        const byName = new Map(docs.map(d => [d.r.apiName, d]));
        const hits = ids.slice(0, limit).map(id => byName.get(id)!);
        const ambiguous = exact.length !== 1 && ids.some(id => id !== ids![0] && byName.get(id)!.r.raw.name === hits[0].r.raw.name);
        const weak =
            this.scope.role === 'restricted' &&
            /合并(?!请求)|领取|认领|重跑|重新执行|提交|送审|修改|删除|创建|备用服务|\b(?:merge|claim|rerun|delete|create|update|submit)\b/i.test(q);
        const project = q.match(/(?:项目|project)\s*([a-z0-9_-]+)/i)?.[1];
        if (weak || (this.scope.role === 'restricted' && project && project !== norm(this.scope.workspace))) return empty('SCOPE_DENIED');
        const items = hits.map(({ r }) => ({
            id: r.apiName,
            name: r.raw.name,
            type: r.source,
            serverName: r.server || undefined,
            description: r.raw.description?.slice(0, 160),
        }));
        const generic = /^(?:get|read|list|search|create|update|delete|查看|读取|搜索|列出|创建|更新|删除)$/i.test(q);
        if (generic && !exact.length) return { query, found: items.length, tools: [], candidates: items, catalogRevision: this.revision, status: 'WEAK_MATCH' };
        let count = 0;
        for (const d of hits) {
            if (
                ambiguous ||
                count >= Math.min(3, maxLoad) ||
                budget < d.bytes ||
                ids.some(id => id !== d.r.apiName && byName.get(id)!.r.raw.name === d.r.raw.name)
            )
                break;
            budget -= d.bytes;
            count++;
        }
        return {
            query,
            found: items.length,
            tools: items.slice(0, count),
            candidates: items.slice(count),
            catalogRevision: this.revision,
            status: ambiguous ? 'AMBIGUOUS_TOOL' : count ? 'OK' : maxLoad ? 'OVER_BUDGET' : 'DISCOVERY_ONLY',
        };
    }
}

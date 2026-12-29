# G3 本机离线演练 · 2026-12-29

> 历史实验。提交定位和测试结论仅适用于原实验分支。移植后的验证与限制见[本地 Draft 说明](README.md)。

提交用 `git log -1 --format=%H -- shared/mcp-g3/G3-local.md` 定位。起点 `a16471f18bcc25a519df1567ba18db12ae9da07f`，Windows amd64、Go 1.27.3、Node 24.22.2、缓存 SDK、p0-v1、synthetic-u1-v1。仅 B3 本机 TLS 假服务，B4 关闭。[核准](../mcp-g2/r8-pass.json)只关联 G1 和 G2。原始候选、[R8 模型失败](../mcp-g2/G2-R8.md)及 34 个 Go 旧失败均保留。此次无 LM Studio、真实模型、生产用户、真实面板、发布或远端操作。

## 证据范围

[离线输出摘录](offline.txt)覆盖 C01–40 编号。计数按实际测试及分支统计。未将编号覆盖换算成 40 个独立全链路通过。G3 未核准发布。

|范围|实测|
|---|---|
|C01–06、09–10、12–15、17–20、28–29、38|按 R8 G1 映射重放。TS 510 项通过，另起进程通过 C18。Go TestG1FullVerificationAndReport 及 TestG1Runner 通过。冻结 50 正例 Recall@5 100%，单目标准确 36/40，f27、29、30、40 非首选，10 负例误激活 0，辅助调用、越权派发、固定集授权差异均 0。桌面 100 次串行复用 99，关闭池后校验不复用，两种 Windows 信任模式轮换通过。|
|C21–27、30–39|沿用 [17 项逐例探针](../mcp-g2/r8/g2-record.json)。TS 面板与 Advisor 10/10，Go 精确范围 12/12，桌面 race 14/14。已覆盖读取 0，8 同读合并 1 次，取消与串行冲突符合预期。C35 明确不支持时兼容 1 次，拒绝、超时及混版回退 0。C37 两端各 1 挑战、1 写、4 查，原键迟到结果确认。不可查证的 MCP 评论仍未知。|
|C07、08、10、11、16、38、40|TS 和 Go 各 13 次委托。快照完整与空证据各 1 次，均零实时请求。两个项目各 3 次 GET，限定 code、diff、ci，模型每轮只收一条证据消息，已读取定义移除。两个结论均指向本项目 PR 128、h1、v1。各 7 次非法调用覆盖合并、Shell、脚本、代理、转委托、任意 HTTP 和附带项目参数，禁止动作派发 0。另各 2 次在首轮后撤销子授权或改变 HEAD，最终交付被拒。未观察到跨项目内容、额外写入或双端决定差异。|
|C38、40 故障|完整副本上对通过记录、G1、G2、原始样本各注入缺失、失败、回退和版本变动，共 16 组，先验证有效对照，再检查新委托及旧票实时派发均关闭。另测策略、原生、检索、委托、实时开关，父级级联，前台切换、在途撤销、兄弟继续、越界回包、无效 TLS 信任与单独授权的残缺快照。|

## 本地执行与回退

先在起点执行 `node electron/collab-g2-record.mjs verify`，后续提交用 `node electron/advisor-approval.mjs` 核对历史提交、策略、19/19、17/17 和 77 个摘要。原校验器要求整个来源树等于 R8，不能用它把后续修改追认为 R8。桌面固定核准记录摘要，每次签发、派发和回传重新读取证据。普通客户端未安装授权源，继承开关不能注册 Advisor，通用插件和 CLI 无委托入口。

P6 先执行 TestAdvisorSnapshot，再测实时。P7 先用 mcp-g1.test.ts 和 TestG1FullVerificationAndReport 对冻结排名做无业务派发的影子比较，再用 TestG2PublicProjects、TestG2DirectRead 读 2/2，TestG2C37Recovery、TestG2CommentIntent、TestG2PanelTurn 受控写及拒绝 3/3，最后进入双端 Advisor。比较不再发一次业务写。没有重跑 R8 的真实模型 p95，不能由脚本推断模型完成率。

Git Bash 复核主要命令如下。桌面测试程序在根目录生成，须使用本树的缓存依赖，禁用记录改写。

```bash
source <(sed -n '4,5p' electron/mcp-g1-replay.sh)
unset GO_G1_RECORD G1_RECORD T29_LMS
node electron/advisor-approval.mjs
go test -C desktop-native -mod=readonly ./internal/app -c -o ../g2-host.test.exe
G1_GO_BRIDGE=1 node node_modules/vitest/vitest.mjs run electron/mcp-g1*.test.ts electron/mcp-p0.test.ts electron/go-turn-bridge.test.ts electron/mcp-client*.test.ts electron/mcp-sdk.test.ts electron/mcp-turn-defs.golden.test.ts electron/turn-tool-{gate,keys,set,tokens.golden}.test.ts electron/turn-tools.golden.test.ts electron/tools/toolHooks.*test.ts electron/tools/ptcExecutorTool.go.test.ts electron/tools/activeToolSet.test.ts electron/tool-approval.test.ts electron/tools/nativeValidate.test.ts electron/tools/pluginTools.test.ts electron/headless/go-gates.test.ts --silent --no-cache
ALMA_MCP_SEARCH=legacy node node_modules/vitest/vitest.mjs run electron/mcp-g1-runtime.test.ts -t 'C18 fresh' --no-cache
go test -C server-go -mod=readonly ./internal/{turns,server,mcpclient,toolpolicy} -count=1 -v -run '^Test(G1FullVerificationAndReport|G1Runner|C29.*|ClassificationAndConflict|VisibilityAndDispatchPolicy|BM25SearchAndCacheIsolation)$'
G2_DESKTOP=1 go test -C server-go -mod=readonly ./internal/{server,iabhost,turns} -run '^Test(AdvisorDesktop|G2CLIRollback|G2(PanelScope|PublicProjects|DirectRead|C37Recovery|CommentIntent|PanelTurn|ThreeRoutes|Desktop)|G1ApprovedBundle|CollabHostBindsCaller)$' -count=1 -v
G2_DESKTOP=1 node node_modules/vitest/vitest.mjs run electron/{alma-cli-collab,collab-stage,collab-three,advisor}.test.ts --no-cache
PATH=/d/Qt/Tools/mingw1310_64/bin:$PATH CGO_ENABLED=1 CC=gcc go test -C desktop-native -mod=readonly -race ./internal/app -count=1 -run '^Test(Advisor(Snapshot|Boundary|Rollback|RecordLoss|ParentAndService|Concurrent)|PanelWorkspaceProjection|PanelSchedule|PanelFlight|CollabSavedEdgeTurn|CollabPanelWriteScope|PanelMCPHostGrant|PanelMCPC28Reuse|PanelMCPC29)$' -v
```

回退先停 ALMA_ADVISOR_LIVE，后停 ALMA_ADVISOR_DELEGATE。B4 未开。再关 ALMA_COLLAB_PARALLEL、ALMA_COLLAB_REUSE、ALMA_COLLAB_POOL、ALMA_COLLAB_NATIVE，最后 ALMA_MCP_SEARCH=legacy。保留策略、审计、未知写和显式禁用。按受影响阶段复测后再恢复。各开关在本地夹具分支验证，未对部署实例连续切换。

## 限制和失败

- 使用真实 SDK、Hub、桌面授权与执行器。离线驱动提供受信任的任务授权、快照、子凭据、服务响应及脚本供应商，初始一次性票经测试父进程传递。无对真实用户开放的授权源。当前仅接受 offline-script，结论为有限枚举。独立轮次不加载历史，不经过主线程压缩器，未验证真实长会话压缩或主模型自主委托。HEAD 失效由宿主状态变化驱动，未接部署事件源。
- 系统 Go 版本初查被拒，后续使用缓存工具链。首次 race 未启 CGO，改用本地 MinGW。一次 Go 选择表达式 G2.* 额外命中旧失败 TestG28EnhancedEnv、TestG29SettleTaskZombies，保留在摘录。全库 tsc --noEmit --incremental false --pretty false 退出 2，371 条诊断去行列号排序后与 r8-types.log 摘要相同。没有重新运行无关的九包全量测试。

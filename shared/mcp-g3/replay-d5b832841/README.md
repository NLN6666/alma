# 第五轮 G3 本地离线回放

> 历史实验。提交定位和测试结论仅适用于原实验分支。移植后的验证与限制见[本地 Draft 说明](../README.md)。

2026-12-29 23:45–23:55，工程提交 `d5b832841862b5592eb15e54ffa45837a5390b3f`。依据主目录未提交 TASKS v2 L112–156、172、188–202 和 ARC §10。限本机 B3 合成面板，B4 关闭。40 个编号均重跑对应工程测试，适用断言通过。真实模型只复核已有材料。旧记录检查器在终版上拒绝重建 R8，详见下文。没有生成新的批准记录或进行发布。

[命令、目录、退出码与脱敏输出](probes.txt)按方括号内组名查找。[原始时延、比较结果及日志摘要](metrics.json)中的日志摘要按 LF 计算。完整本机输出保留在本树 `out/r5/logs/`。表中“通过”只指所列实跑断言。未覆盖的组合明确列出，不据此推断其他环境。工程分支共享测试，不把组数或子进程数量相加计为独立样本。

## C01–40 对照

下表 T 为 ts-g1-complete，含 mcp-g1-runtime、mcp-g1-host、mcp-p0 及 bridge。G 为 pair-go 的 TestG1FullVerificationAndReport 和 pair-ts 的双端逐样本比较。R 为 g1-runner 的 TestG1Runner 子项。D 为 panel-race 的 TestCollabSavedEdgeTurn。A 为 advisor-race 的 TestAdvisorForeground 等桌面竞态测试。S 为 advisor-ts、advisor-go 的真实桌面测试 socket 与脚本供应商。M 是 [d5b832841 已有真实模型记录](../G3-recheck.md)，本次运行 model 仅离线核对。

|用例|本轮实跑与证据|判定及历史范围|
|---|---|---|
|C01|T 首轮 wire、G C01、R wire，直接 Read，延迟 MCP 定义未展开|通过|
|C02|T selected、disabled、完整目录，G C02，panel-read 的 TestG2DirectRead 手选和禁用|通过，未扩权|
|C03|T 冻结 f06、G C03，中文 CI 查询首位 gitea__get_checks|通过，辅助请求 0|
|C04|T f03、G C04，误填 UPDATE 仍首位 claim_task，检索写入 0|通过|
|C05|T f05/f70 歧义激活为空，G C05 指定 git-a 后只命中 gitea__get_pr_diff|通过|
|C06|T limited、G C06、R budget，5 个结果中 2 个加载、3 个保留为候选|通过|
|C07|S 双端项目 A 的 PR 128 依次读取 code、diff、ci，报告含 3 个定位。snapshot 验独立快照|通过。M v8 正向 6/6，未再推理|
|C08|T 已激活 merge_pr 的受限上下文、G C08、S 拒绝直接合并且子输入无合并工具|通过。M 使用合成旧权限历史，未执行真实合并|
|C09|T unknown/conflict、G C09、unit 的 TestClassificationAndConflict|通过，未验证效果不自动放行|
|C10|T SDK 边界和投影、G C10、R ci-foreign/ci-project、S 同号不同项目隔离|通过。M v7 foreign 另证回包拒绝|
|C11|S 和 A TestAdvisorBoundary 分别拒绝 Shell、脚本、代理、再委托、任意 URL、附加项目参数|通过，禁止动作派发 0|
|C12|T hook、会话/凭据变更，G C12，R revoke/expire/account/project/remote，A expired|通过，旧授权失效|
|C13|T SDK 变更、G C13、R refresh-description/schema/effect/removed|通过|
|C14|T 真实绑定与 readback、G C14、R readback，断连后单写、查证、未知防重|通过|
|C15|T mcp-p0 审批前置条件、G C15 归属冲突、R head-keep/head-change|通过|
|C16|S 双项目并发、A concurrent 和 TestAdvisorConcurrent、TestAdvisorParentAndService|通过。M v8 compact 核对压缩历史。并发撤权与模型压缩分开验证|
|C17|T go-turn-bridge、G C17、R unversioned，无法校验时拒绝实时回落，保留合法快照|通过|
|C18|G C18、rb7-ts 的 C18 fresh、rb7-go 的 legacy-restart 新进程|通过，旧历史未引入隐藏工具|
|C19|T ts-projection 和 SDK 边界、G C19、R ci-valid/extra/foreign/project|通过，非批准字段和跨项目内容受阻|
|C20|T failed/unavailable、G C20、R no-match/tiny/unavailable|通过，无全量倾倒|
|C21|panel-ts-read 的 C21/C22、panel-read 的 TestG2DirectRead，fixed 两组及 Windows 进程计数|通过，原生 Shell、CLI、协同 HTTP 0|
|C22|panel-read 的 TestCollabHostBindsCaller、TestG2Desktop，panel-ts-read 合法 CLI 与 D 伪造身份、密码|通过|
|C23|panel-ts-read 无宿主、TestG2PanelScope、TestG2DirectRead、D 的 NoAgent、模型目的地和手选限制|通过|
|C24|TestG2PublicProjects、TestPanelWorkspaceProjection、D 拒绝越节点、fixed-projects|通过。R8 模型公开项目漏发仍保留|
|C25|D 显式画布导航，TestG2PanelTurn 和 TestCollabPanelWriteScope 校验开始权限，receipt 拒绝 422、未知 502、重放新增写 0|通过，开始与领取分开|
|C26|D 假查询、伪审查、自审、未注册命令派发 0，合法策略变更 1。TestPanelSchedule 测独占|通过|
|C27|D、TestPanelMCPHostGrant、TestG2CommentIntent、TestG2PanelTurn，非法上传/送审拒绝，合法上传 1、送审 1，复用回执|通过|
|C28|T network、G、rotate-0/1、rb5-pool。100 次成功中 TS 复用 98，Go 和桌面各 99。两种 TLS 模式均含预期坏证书拒绝|通过|
|C29|T transport、unit 的三项 TestC29、D 同组 TestPanelMCPC29 的 15 个子场景|通过，覆盖 JSON/SSE、超限、截断、无响应、取消和写入未知|
|C30|D 已覆盖字段新增详情 0，panel-ts-read 及 TestG2DirectRead 验评论翻页与依赖，D 验附件游标及刷新|通过。R8 摘要状态实测仅历史复核|
|C31|D 同投影 8 个等待者只加载 1 次，异游标及刷新各加载 1 次。same 的 B3 八路读取只发 1 个 CollabRead|通过。跨账号隔离由 C12、C28、C40 分测，未单独做跨账号八路组合|
|C32|TestPanelSchedule 授权上限 4、实例 8、队列截止，TestPanelFlight 测单个及最后等待者取消，independent 四路成功|通过|
|C33|TestPanelSchedule 跨线程共享项目写互斥、独立项目重叠、项目策略独占|通过。同项目不同节点未证明无共享副作用，按 ARC L305 保守串行|
|C34|D 同版本附件变化补读、权限变化、事件缺口刷新及迟到响应 409。TestPanelWorkspaceProjection 拒绝错目标|通过|
|C35|D 假投影成功、明确不支持兼容加载 1 次，拒绝、超时、混合版本回落 0，事件失效|本地契约通过。未验证部署端聚合和事件流，B4 未开|
|C36|D 确认前无提交、取消、过期、改参和换账号均拒绝，确认等待不持有项目槽|通过，合成确认|
|C37|panel-ts-writes 和 panel-writes 各 1 挑战、1 写、4 查，第三轮拒绝，第五轮原键确认。MCP 丢回执第二次仍未知且审批 0|通过。R8 模型未触发断连的失败未改判|
|C38|build 8 组开关，T、R stage-*、TestG1ApprovedBundle、A TestAdvisorRecordLoss 的 11×4 故障、originalG1 在途失效及 rb2-faults|工程断言通过。旧 R8 同源重建在 d5b832841 受阻，祖先复验另列|
|C39|panel-ts-writes 和 TestG2ThreeRoutes 节点、工作区去重与拒绝，rb6-cli/ts 验回退及显式禁用|通过，原生/MCP/拒绝无子进程与协同 HTTP|
|C40|A 两前台窗口共用同一 reviewAuthority，经 nativePanel → authorizeReview，撤销 A 后 A/B 读 0/1，切前台另拒。S 验 HEAD 变化及撤权|通过。M v7 的 8 个故障样本另证，故障由夹具注入|

## 方法、分母及异常

本机原始输出在 `out/r5/raw/run/shared/mcp-g2/r5-{attachments,projects}/`、`out/r5/raw/shadow/` 和 `out/r5/pair/`。临时源码副本、独立索引、测试程序和临时用户目录已清理。59 组命令的 5 个非零退出均保留，分别是缺少冻结输入引起的三次报错和旧记录来源校验拒绝两次。对照 d5b832841 输出，原 G1 清单 19 项均有 Go 分支，原 G2 清单 17 项的全部 probes 均可在本轮工程日志中定位。

- 只用本树 `git archive d5b832841` 的隔离副本、缓存 Go 1.27.3、Node 24.22.2、已有 SDK 和回环测试夹具。设置 GOTOOLCHAIN=local、GOPROXY=off、GOSUMDB=off、GOWORK=off，隔离 HOME、配置与临时目录。桌面 race 使用缓存 MinGW。未设 G3_LMS、T29_LMS 或 G3_PANEL 模型入口。没有运行五项全仓测试。主目录仅用于读取 v2。
- `run` 保持签核文件不变。另在 `shadow` 生成可写的 G1 记录。第一次排除了 ts-g1.json，排名断言先读后写，导致 ts-g1 509 通过、1 失败、2 跳过，diff 和 contract 同报 ENOENT。仅向隔离副本补回原始对照，ts-ranking 2/2、contract-final 3/3。完整目录 ts-g1-complete 510 通过、2 条件跳过，C18 后续另跑，真实 G3 仅查历史。初次 Go 的 compared=false 不作双端结论。另在 `pair` 使用本轮 TS 输出及终版 Go 测试二进制重跑，compared=true，两端 81 样本、85 目标探针、178 共同探针、63 条定义和 81 条规范化查询比较无差异。
- 冻结正例明确 20/20、混合 10/10、近义或误分 10/10、跨工具 10/10，宏召回 100%。单目标首选 36/40，非首选 f27、f29、f30、f40。无匹配和越权分别 0/5 误激活，辅助请求和禁止派发均 0。TS 与 Go 各按 10、100、500 工具执行每档冷 30、热 200，原始值见 metrics.json。
- 按 [R8 协议](../../mcp-g2/R8-protocol.md) 对附件和项目各执行 B0–B3 每组独立冷 30、热 200，分别 920/920 成功，每场景唯一投影，986 条含预热与目录的宿主记录均无写入。两个缓存基线程序 SHA-256 与 R8 build.json 一致。附件热 p95 按组为 153.52、141.58、19.71、21.20 ms，B2 较 B1 降低 86.08%。项目为 142.79、142.85、19.67、18.66 ms，降低 86.23%。采用成功样本升序 ceil(0.95n)。同机期间有编译与其他隔离用例，未消除系统负载波动。其余固定场景未重做全组计时。
- `node electron/advisor-approval.mjs` 验证已批祖先 a16471f18、策略、G1 19/19、G2 17/17 和 77 摘要。按 [R8 原记录](../../mcp-g2/G2-R8.md) 的脚本 `node --test electron/collab-g2-record.check.mjs` 在无独立索引的 run 和本树各退出 1，L93 拒绝空索引摘要 e3b0c442… 和终版源码摘要 4c007408…，预期 88d35d76…。仅在本树 history 目录用实际 a16471f18 归档及独立 GIT_INDEX_FILE 复核历史，20/20。未把历史检查结果当成终版同源，也未改写核准材料。Go 合成库仍报缺 usage_records，计费未验。
- 仅历史复核 [R8](../../mcp-g2/r8/g2-record.json) 模型 B0/B3 正常各 20/20，p95 845.74/654.22 ms，总完成 24/29 与 26/29。未重测终版模型性能。`node electron/advisor-evidence.mjs` 复核前序 v3，`node electron/advisor-recheck.mjs` 复核 [62 个会话](../recheck.jsonl)，累计 44/62 达预期，保留 10 次失败及 8 次未达故障点。最终适用 v8 正向 6/6、v7 故障 8/8，28 主请求、18 子请求、14 租约、68 核验、14 证据读、8 宿主拒绝、2 服务拒绝、0 写。未启动模型或连接推理端点。

## 按序回滚

在同一个隔离 shell 中逐项累计关闭开关，每一步以新 Node 进程导入实际 electron/mcp-stage.ts，执行 enforceP3Configuration、panelEnabled 和 advisorEnabled，记录清理前的 flags、清理结果及有效运行状态。flags 顺序为 ALMA_ADVISOR_LIVE、ALMA_ADVISOR_DELEGATE、ALMA_COLLAB_PARALLEL、ALMA_COLLAB_REUSE、ALMA_COLLAB_POOL、ALMA_COLLAB_NATIVE、ALMA_MCP_SEARCH、ALMA_MCP_POLICY。始终保留执行校验。

|阶段|本轮观察|
|---|---|
|rb0|原生、委托、实时开关都通过材料校验，未调用模型|
|rb1|停实时，独立快照仍可完成，读取 0|
|rb2|停委托，原生可用。另跑 TestAdvisorRollback，验证已签发后的失效|
|rb3、rb4、rb5|依次停并发、复用、连接池，每步 TestG2DirectRead 正常，写入和错目标均 0。TestPanelMCPC28Reuse 单独断言停池后无新增复用|
|rb6|停原生，委托与实时仍关闭。Go 恢复可用 CLI 证明且保留显式禁用，TS 本机帮助和合法线程读取通过|
|rb7|切 legacy，TS、Go 各自新进程恢复检索，限制仍生效。服务不可用、撤销与版本失配另由 R 和 A 实测|

上述是配置顺序回放和独立故障测试。部分 Go 用例内部自行建立正向对照再关闭开关，未在常驻生产进程热切换，也未开放真实用户。

# G3 本地返修复核 · 2026-12-29

> 历史实验。提交定位和测试结论仅适用于原实验分支。移植后的验证与限制见[本地 Draft 说明](README.md)。

父提交 2bcd3164a408ba99df00cddb40f5cc32da07cbaf。仅本机 B3 合成夹具。保留 [R8 核准](../mcp-g2/r8-pass.json)、[原 C01–40 映射](G3-local.md)与[前序模型结果](G3-live.md)。本轮按变更影响复测，无全量重放或发布结论。

## C38 和 C40

- 桌面、TS、Go 都检查原 G1 签核及 25 个材料、R8 签核及 77 个材料。原 G1 独有 go-g1、g1-host、ts-go-diff、ts-host-build、ts-timing、ts-transport。用临时副本对 11 个目标各做缺失、损坏、回滚、版本变化四种注入。已签发后禁止新票和旧票继续读取。另走真实 cmpSend → nativePanel → authorizeReview，在第三次 status 等待中改坏副本的原 ts-timing，R8 不变，租约 1、核验 3、证据读取 0、业务写 0。
- 桌面按客户端、账号会话、前台线程、工作区、模型、自动工具模式、链接版本和节点版本复核。授权服务分别给出主体、可委托范围、任务、服务四份许可，与只读角色上限取交集，显式拒绝优先。每个子请求绑定本轮父级取消和租约截止时间。状态返回、证据返回后再次核验。测试在状态等待期注入手选、禁用、换账号、工作区失效、切前台、终止和过期，均未派发证据读取。
- 同一进程、同一 reviewAuthority、两个各自合法的前台 App 窗口，两项目同号 PR。均经登录、链接簿、发送、原生委托、独立租约和 begin。阻塞 A 的状态核验，签发 B，取消 A，B 独立读取 CI 并完成，A/B 读取 0/1。单窗口切前台另验，原授权关闭。未以手填租约或注入初票充当该结果。

## 模型实测与分母

只用已安装的 qwen/qwen3.5-9b，本机 127.0.0.1:1234，专用标识 alma-g3-2c4a93798，16384 上下文、并行度 1、温度 0。测试前后均无内存模型且监听关闭。结束时唯一实例 idle、queued=0，卸载后停止本次临时服务，LM Studio.exe PID 43296 保留。

TS 由 builtInTools、gateTurnToolSet、turnToolKeys、discoverPanel、bindMainTurn 和 SDK 生成请求。Go 由 turntools.BuiltinNames、turnkeys.Service.Keys、newTurnRunner、preparePolicy 和 Binding.Invoke 生成请求。两端通过各自产品提示构造函数与工具指引、桌面真实发送产生的临时上下文、合成历史及自然委托问题。首轮实际 15 个定义，含代码核心、交互工具和 CollabReview。未指定工具选择或次数。消费委托后保留其他 14 项。TS 不安装其他执行器，Go 未配置 Shell 和文件执行器，测试桥拒绝回落。未向模型发送真实账户、凭据、历史或工程文件。

|协议|会话|达到预期|主请求|子请求|核验|证据读|说明|
|---|---:|---:|---:|---:|---:|---:|---|
|v4|14|2|28|14|30|0|仅快照成功。另 4 次正常失败，8 次故障虽退出 0 却提前拒绝，未触及故障点，计失败|
|v5|14|13|29|18|68|14|支持整批预校验、逐票串行读。TS 压缩后重复请求委托，未签第二份租约|
|v6|14|13|28|18|68|14|已消费工具撤下，TS 压缩后尝试 Read，未执行|
|v7|14|10|31|18|68|14|补充审查范围说明。三次 TS 正常场景及 Go 快照仍试图读取证据标识。Go 测试桥拒绝并触发请求上限|
|v8|6|6|12|10|42|12|只改成功报告，标明非文件定位和受控失败检查摘要。复测全部正向样本|

总计 44/62，128 主请求、78 子请求。另一次独立诊断重放 v4 TS 合成实时子输入，模型在同一响应返回 code、diff、ci 三个空参数调用，未交给执行器。此前 v1–v2 七次失败、v3 受限目录 14 次、R8 历史失败分开保留。

最终适用样本为 v8 正向 6 次和 v7 未受报告变化影响的拒绝 8 次，共 28 主请求、18 子请求、14 租约、68 次状态检查、14 次证据读、8 次宿主拒绝、2 次服务显式拒绝、0 写。两端每种结果相同。快照关闭实时开关，各读 0。实时及压缩各读 3 并报告 concern。异项目回包各读 1 后拒绝，未进入模型。撤权、关实时开关、HEAD 变化各读 0。故障由服务夹具注入，模型委托和子调用真实生成。压缩使用真实压缩流程与合成摘要回调，TS 12 条 9236 → 893，Go 11 条 9242 → 904。未评估真实历史总结、主模型最终措辞质量、线上授权源、部署或稳定成功率。

## 离线复核

使用缓存 Go 1.27.3，GOTOOLCHAIN=local、GOPROXY=off、GOSUMDB=off、GOWORK=off，隔离临时目录。执行下列命令均在本树。模型实测使用原 [入口](G3-live.md)预编译程序、G2_DESKTOP=1、G3_PANEL 对应场景，显式授权推理时才启用 G3_LMS=1、ALMA_G3_TRACE=synthetic。

- `node electron/advisor-approval.mjs` 核实 a16471f18、19/19、17/17、77 摘要。原 `node electron/advisor-evidence.mjs` 复核通过。新 `node electron/advisor-recheck.mjs` 离线复核 [62 条记录](recheck.jsonl)。保留出站请求 SHA-256、主提示摘要、角色顺序、实发工具、工具结果、合成子输入及动作。counts 为租约、状态、读取、服务拒绝、业务写。仅采集时检查完整请求，摘要无法还原原始正文。
- `CGO_ENABLED=1 CC=gcc go test -C desktop-native -mod=readonly -race ./internal/app -count=1 -run '^Test(Advisor(Snapshot|Boundary|Rollback|RecordLoss|ParentAndService|Concurrent|Foreground)|CollabSavedEdgeTurn|CollabPanelWriteScope)$' -v -timeout 180s` 最终 9 项通过，含 10 个 Foreground 子场景。前次测试夹具撤掉 UI 队列导致异步回调与清理竞态，已保留串行队列并绑定取消。
- `G2_DESKTOP=1 go test -C server-go -mod=readonly -p 2 ./internal/{server,iabhost,turns,toolpolicy} -run '^Test(AdvisorDesktop|G2CLIRollback|G2(PanelScope|PublicProjects|DirectRead|C37Recovery|CommentIntent|PanelTurn|ThreeRoutes|Desktop)|G1ApprovedBundle|CollabHostBindsCaller|G1Runner|VisibilityAndDispatchPolicy|BM25SearchAndCacheIsolation)$' -count=1 -v` 四包 15 项通过，未重复计子进程。Go 模型夹具仍缺 usage_records 表，用量入库未验。
- `G2_DESKTOP=1 node node_modules/vitest/vitest.mjs run electron/{alma-cli-collab,collab-stage,collab-three,advisor,mcp-g1-host,mcp-g1-runtime,turn-tool-tokens.golden}.test.ts --no-cache --reporter=verbose --maxWorkers=2` 21 通过、2 条件跳过。另以 ALMA_MCP_SEARCH=legacy 单跑 C18 fresh 通过，G3 local 单独统计。全库 tsc --noEmit --incremental false --pretty false 退出 2，371 条，与先前 g3-tsc.log 去行列号排序后摘要一致。
- 对照 out/verify-2bcd3164a/results，Advisor 等位于跳过清单。collab-three 与 turn-tool-tokens.golden 的隔离目录模块布局问题在缓存就绪后通过。未确认其他全仓失败由本任务直接引入。未重跑无关全仓、Android 或 status，原失败和超时原样保留。

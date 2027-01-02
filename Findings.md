# 重要发现

2026-12-26 17:45 · AD-DOC 对照 Alma `61c7c7f56` 与 CollabPanel `6fff4ce`，确认正式 PR 同步依赖当前提交，现有审核摘要未覆盖 head 与 CI，MCP 每次写入另生成命令键。[契约草案](Agent-Colb-REQ.md#contract)提出送审前绑定、冻结证据和稳定操作 ID，均待实现。

2026-12-26 18:49 · AD0–AD1 实测发现：
- Gitea `29.0.0+dev-528-g1cfcd00880` 的 `/branch_protections/{branch}` 仅允许管理员令牌访问（管理员 200 / 协作者 403），CollabPanel 已按 `Unverified` 降级并在 `Merged` 策略下强制指定处理人且暂停自动操作。
- CollabPanel `ContractCases.cs:71` 要求所有 `Commands.All` 命令（`IPlatformRoleCommand` 除外）均使用 `AuditPolicy.BusinessWrite`；`DeliveryPolicyView` 与 `OperationResultView` 在 MCP 出口必须改用 `WireJson.Options` 才能保留 64 位整数十进制字符串。
- 真实 PostgreSQL 验证中修复了三处实现问题：`PgAutomatedDelivery.cs` 可空参数误用 `AddWithValue(Param(...))` 导致 `InvalidCastException`、`ProjectService.cs` 未将 `BindExecutionGrant`/`RevokeExecutionGrant` 列入 `ProjectView` 前置分支、`ProjectEndpoints.cs` 的 `OperationResult` 路由已兼容 `type` 与 `operationType` 查询参数。
- 授权校验 `actions_exceed_grant` 正确阻断了未覆盖策略全部 `allowedActions` 的分身授权绑定。

2026-12-26 · AD2–AD6 实测发现与修复：
- AD2–AD4：`ClaimTaskExecutionWrite` 原 SQL 误引不存在的 `collab.task_cycle_gates`/`from_node_id`，已改为 `collab.task_execution_cycles`/`predecessor_id` 并重置会签；`ReadDeliveryEvidenceAsync` 需在响应前显式调用 `CommitDeliveryEvidenceAsync` 提交写回；`collab_avatar_runner.go` 在提交后重试（如丢失 PR 创建回执）应校验 `HEAD == CommitSHA` 且工作树干净。
- AD5–AD6（CollabPanel）：
  - `collab.task_submission_files` 无 `position` 列，附件查询须按 `r.created_at, r.id` 排序；`TaskActivityView` 时间字段为 `At`；`WireJson.Options` 将 `long`（含 `RevisionAttachmentView.Size`）序列化为十进制字符串（Go 端使用 `json.Number`）。
  - 真实联调捕获两处后端缺陷并已修复：`ProjectAutomatedDelivery.cs` `ValidatePolicyInput` 原先在已绑定 Gitea 仓库的项目内对非代码任务（`Files`/`Link`/`Text`）误传 `binding?.Id`/`RepositoryId` 导致 `non_code_task_forbids_repository_fields`；`ProjectAutomatedExecution.cs` `CompareFrozenWithProbe` 原先漏传 `live.Merged`/`MergeResultSha`/`MergedAt`/`Url`、`policy.EnvironmentId` 与 `probedDeployments`，导致 `Merged`/`Deployed` 任务在 `review.approve` 时被误判失效返回 `409`（`ProjectService.cs` 现于 `ApproveReview` 锁外预探测部署）。
- AD5–AD6（Alma）：
  - `ReconcileAndStep` 需在 `resume_execution` 之前检测正式驳回（否则 `Paused -> Preparing` 会触发 `EXECUTION_STATE_CONFLICT`）；对 `REVISION_LIMIT`/`non_code_failure:*` 应持久锁存暂停且优先展示服务端 `BlockedReasons[0]`；未合并同 PR 修订须保留 `PullNumber`/`PullBindingID`、维护 `BoundHeadSHA` 并以 `BaseSHA = HeadSHA` 发起快进重绑定。
  - `McpRoutes` 按令牌限流（`CallsPerMinute=60`、`WritesPerMinute=20`），多阶段 E2E 须分阶段分配独立非管理令牌；`GiteaRepositoryPolicy` 要求 `Gitea:Url` 为 HTTPS 而回环 HTTP 走 `Gitea:ApiUrl`；`compose.dev.yml` 清理时需提供插值环境变量以避免网络泄漏（`all predefined address pools have been fully subnetted`）。
  - 生产未配置外部 CD 来源（`Deployment:ApiUrl`/`Deployment:TokenFile`/`Deployment:Projects`）时，`Deployed` 策略严格默认关闭并返回 `409 POLICY_CONFLICT`。

2026-12-26 22:01 · PR1-2：合成记忆丢失限制字段、固定倍数候选集漏召回；分身仅手动单步且运行时无法及时撤权，部分外部操作未检查意图落盘结果。

2026-12-26 22:15 · SLEEP-LINEAGE：合成只复制当时的元数据，没有指向原记忆的 derived_from 边；归档后否决上游任务无法触达新记忆。

2026-12-27 15:19 · DEV-3127：同一依赖下 tsc --noEmit 在 main、dev、合并树分别报 382、386、386 项。按文件、错误码和首行消息去除行列号后，合并树没有超出两个父分支的诊断。全仓类型检查仍未通过。

2026-12-27 15:35 · P9-DEV：原 9c40e4fa6 的安装包未包含另一工作树未提交的 P9。旧客户端含 collab-web、alma:collab，不含 collabNativePane。原生迁移须同时保留 dev 项目分身，并在 Go 懒启动路由表中登记协作接口。

2026-12-27 16:02 · P9-GT：缺少 gt 与 OAuth 404 独立。部署实例的普通登录 GET 返回 405，原生 start 和 complete 均为 404；本地 CollabPanel 注册这两条路由的变更尚未提交。CLI 不代替协作账号授权。

2026-12-28 00:23 · P10：关联原先只保存关系并切换会话，不提供任务读取通道。原生控制必须校验对话、工作区、项目、授权和模型策略。整条拖动改期须先更新截止，再单独更新计划开始；后者失败时前者已生效。Windows 定向 Vitest 有 3 项未通过（不可写路径、进程清理、CLI 帮助）；Go turns 包构建通过，测试受非 Windows 用例编译阻塞。

2026-12-28 09:41 · P10-WS：从历史打开对话时没有临时授权。发送前须重验持久绑定和模型限制；对话禁用标志不能随任务解绑删除。公开项目访问仍由服务端按本人权限判定。

2026-12-28 09:59 · P11-ROOM：个人房间目标会调度自己的工具和会话；项目只映射目标和成员，不向私人线程转发邀请。项目调用按输出 token 预留，不能核算个人美元预算，已设该限额的对象不派发。Relay 通道接收不等于业务完成，以独立授权快照为准。

2026-12-28 10:46 · P11-OWNER：仅在桌面读取映射不能阻止服务端派发。两端须使用同一 ALMA_SWARM_FILE，启动目标前配置映射。SQLite project_binding 保留任务归属；已经由私人运行领取的任务不接管。回写丢失响应后核实持久完成状态，不重复执行。
2026-12-28 11:33 · COLLAB-LAYOUT：MyGo 的 LineHeight 使用倍数，固定行高须用 FixedLineHeight；文本域悬浮应命中实际段落选区，避免行尾空白误触。项目主滚动区和任务抽屉的 MaxY 独立，返回测试改为先确认可达非零偏移，再验证精确恢复。
2026-12-28 11:54 · CANVAS-OVERVIEW：切换抽屉时更换画布父容器会丢失释放事件，已保留容器并在无按键移动时终止手势。项目外添加新账号的服务端接口仅允许至少两位账号前缀，不能用项目内名单的本地搜索代替。
2026-12-28 12:33 · COLLAB-EDITOR：已有正文的 Gitea 引用摘要不是候选目录，须按输入查询 suggestions 和 paths。node.update 未提供附件或提醒字段表示保留，显式空列表才会移除最后一项；已用序列化及重开草稿测试覆盖。
2026-12-28 14:44 · CLUSTER-ROOMS：任务讨论原来把在线设备也按普通成员过滤，空搜索时只显示自己及已选项。现在直接显示有任务权限的设备，普通成员仍要搜索。跨设备房间须更新协作服务器及参与端，旧服务器保留任务邀请。
2026-12-28 14:58 · LINK-CHECK：无 Git 远端列表可能是目录没有 .git，也可能是仓库没有远端。原核验卡片提前返回没有阻止下方对话操作，现按已保存的有效绑定显示对话区域。
2026-12-30 00:14 · MCP-DRAFT · 回放脚本脱敏及 dev CLI 差异使原门禁摘要失配，原批准提交也不在新分支祖先中。原生协同与 Advisor 保持关闭。
2026-12-30 00:29 · MCP-PR4 · 记忆和网页适配器仍调用无授权记录的三参数 callTool，导致拒绝；改用设置绑定的单次读取，Go 桥核对快照和连接，普通工具仍拒绝无授权调用。批准材料未更新。
2026-12-30 00:33 · MCP-PR4 · Go 默认网页路径不经 Node 桥。只手选 WebSearch 或 WebFetch 时，底层 MCP 名不在本轮目录；改为校验内建工具、设置、禁用项及连接快照，不授予模型直接调用权。
2026-12-30 00:47 · MCP-GATE · 旧 R8 不在 dev 祖先链中，回放脚本与 CLI 摘要不符。迁移单独绑定导入点及 1cce255b27 基线，保留历史材料。测试模型名不证明目的地，必须启用本机模型策略；工作区夹具按后端实际策略核验 localOnly，仍拒绝伪造。
2026-12-30 12:20 · MCP-PROD · 正式审查使用已登录的任务、项目策略和 Gitea PR 数据，不依赖实验 review-lease。公开目标仓库不能证明来源分支也公开。Codex 插件没有普通提供商 SQL 行，独立模型须保留完整键。Windows 可写入 /dev/null/no/turn.json，ACP 的不可写路径断言失败；electron/server.ts 对比 f6d169f389 的 62 条类型诊断代码、标记及源语句相同。
2026-12-30 12:49 · ADVISOR-WATCH · 房间增量可能混有历史发言，审阅仅传独立的人类当轮问题。并发顾问工具调用按校验后的参数去重，防止相同写入重复执行。定向类型检查中 electron/server.ts 仍有原先的 62 条诊断。
2026-12-30 12:50 · ADVISOR-WATCH · 更正：Go 路径原先也拦截重复读取。现与 Node 一致，Read、Glob、Grep 按顾问独立计数，写入及 MCP 仍跨顾问防重。turns、server 的 TestAdvisor 定向补测通过。
2026-12-30 14:25 · COLLAB-WS · 仅关联工作区时原先只提示列公开项目，未标明绑定项目，还误指向单任务工具 CollabRead。索引须从 workspace-agent 的 project 操作取得，不能使用交互式快照绕过公开级别与本机推理限制。管理工作树和交给 AI 的 Git 探测缺少无控制台启动标志。
2026-12-31 09:48 · COLLAB-ALL · 已安装桌面和双后端与 0ed11497d2 一致，原生开关开启。默认「全部」以完整内置列表发送，选取门禁会移除 ToolSearch；原生授权却只接受自动模式。命令行查询被拒绝，帮助输出不代表成功读取。验证应覆盖空线程设置继承全部、已保存全选及不带 ToolSearch 的真实目录形态。
2026-12-31 11:45 · COLLAB-CURSOR · CollabRead 的 before="0" 通过工具校验，但面板 ProjectEndpoints 要求省略首页游标或提供正数版本；原先的 400 被读取链映射为 SCOPE_DENIED。依赖来自有效边，不应返回提交历史游标。
2026-12-31 12:20 · COLLAB-AUTH · Codex 登录不能代替协作面板登录。任务用 CollabRead，工作区用 CollabSearch、CollabReadWorkspace。会话写入走 /api/workspace-agent，受公开策略和账号权限约束，不回退人工命令接口；请求工具名不等于执行成功。
2026-12-31 13:15 · P13 · 面板 WireJson 以十进制字符串传递 Int64。撤回或项目文件取消公开会提升历史修订，客户端从当前可见起点重新同步；移除目标须同时核对目标席位代次。中继只提示重读，不是消息回执。
2026-12-31 13:21 · COLLAB-NOTIFY · 协同面板 SSE 仅表示收件箱或网站公告有变更，重连首帧也会触发。通知只有节点 ID、没有评论或公告 ID；任务提及定位评论区，项目公告仅按唯一标题定位，否则显示公告区。会话不落盘，启动后需登录才开始同步。
2026-12-31 14:34 · CENTER-LIVE · 旧项目 Relay 的设备配对和注册凭证不再使用。新客户端从当前登录会话订阅；离线重试不重发写入，项目通知不授予 Bot 执行权。
2026-12-31 14:53 · CENTER-LIVE · 团队切换曾重置管理视图里的输入框，导致未发送文本和文件引用丢失。草稿改按团队及本次入组记录保存在内存，失去席位或断开即清理。
2026-12-31 15:39 · CENTER-REFS · 服务端能力标记缺失时不发送引用。长历史下会话列必须限制在父行高度内；重试保持原引用与版本。上传会先发布到目标任务，移除引用不会删除该附件。
2026-12-31 18:46 · CENTER-REFS · 附件能下载不代表可以分享。按知识库来源、任务和依赖范围复核，拒绝受限交付、评审文件；对公开 Gitea 发布项目资料另核实项目所有者权限。
2026-12-31 19:18 · CENTER-QUICK · 团队 @ 在当前团队查人，在默认项目查文件并交错排序；# 只查已绑定 Gitea。匹配表达式留在本地，选中后复核权限和版本，切换团队取消旧查询。
2026-12-31 19:36 · CENTER-COLON · 旧面板缺少团队姓名字段时，只有管理名单中可见的账号或设备名可匹配；普通成员完整账号名搜索需同步升级 Center。
2026-12-31 19:51 · TEAM-MANAGE · 个人 Bot 只继承显式指定且启用的兼容 BYOK 模型，不推断私聊默认值；模型变更需重新确认。主机属于项目，资料和发布权限按团队、设备与 Bot 单独限制。远程调用须验证引用原文及访问范围，私有提交和评审资料不外发。
2026-12-31 20:03 · TEAM-MODELS · 更正 TEAM-MANAGE：全局继承只使用 chat.defaultModel 或旧版 defaultModel，不取私聊/最近使用的模型。Codex 桥在本机但推理仍属远程；供应商与含冒号的完整模型名一起复核。
2026-12-31 20:20 · TEAM-REPLY · 心跳与同步共用前台忙状态，会反复改变编辑器、撤回和已读按钮的显示。分离后台请求与前台操作后，两种作者协议下连续三轮无变化心跳的聊天像素一致。旧 Center 仅在已授权派生消息和原文唯一 Bot 引用同时匹配时恢复署名。
2027-01-01 19:18 · TEAM-READ · 累计游标无法区分跳读。新版 Center 返回连续游标及额外区间；旧版只确认连续部分，避免把跳过的消息标成已读。
2027-01-01 19:44 · PANEL-SCOPE · 全选仍缺少项目工具源于任务与工作区目录互斥。现按已绑定项目提供只读查询。额外旧试点 TestG2PanelTurn 仍期待 start_task，而基线已返回 task.start（实收 HTTP 200、viaAgent=true）。
2027-01-02 10:17 · PANEL-CURSOR · CollabSearch 首次请求传 cursor="0" 时，桌面把它当作缺少版本号的续页游标拒绝。仅将精确的 "0" 视为首页，保留其他校验。
2027-01-02 10:23 · PANEL-REFRESH · refresh 曾递增整个项目版本，导致同期只读响应被错误判为过期。改为仅隔离本轮旧摘要及合并请求，真实更新和写入仍使旧结果失效。

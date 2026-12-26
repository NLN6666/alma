# Alma × CollabPanel · 事件驱动的节点自动交付

**设计草案 v0.1 · 2026-12-26 · AD0–AD6（共 23 项任务）、R01–R18、C01–C14、V01–V11 已完成本地实现与隔离多系统验收（Alma `agent_colb_req` `e98c299b8`/`dcd31e812`/`de9651615`，CollabPanel `feat/automated-delivery-ad0-ad1` `885d9d7`/`a967be5`/`780801f`；生产未配置外部 CD 时 `Deployed` 保持默认关闭 `409 POLICY_CONFLICT`；仅本地功能分支，未合并/未发版/未推送）**

负责人在 CollabPanel 指派任务，成员在 Alma 的开发工作区（ADE）授权本机项目分身。依赖满足后，分身按授权开发、测试和交付。CollabPanel 核对交付证据，另一名有资格的审核人决定是否批准。任务何时解锁仍由原有依赖规则决定。

**首版验收点为 AD4。** 在自部署 Gitea 的一个已绑定仓库中，用一个必交 PR 跑通真实 CI 通过、自动送审、人工批准和下游解锁。AD5 增加有限次修订，AD6 扩展多 PR、合并、部署及非代码自动交付。旧任务默认手动，未通过验收的选项保持关闭。

[基线](#baseline) · [需求](#requirements) · [架构](#architecture) · [跨仓库契约](#contract) · [实施任务](#tasks) · [联调验收](#acceptance) · [待决事项](#open)

<a id="baseline"></a>
## 1. 基线与范围

依据 2026-12-26《Alma × CollabPanel · 事件驱动的节点自动交付》设计增补、[PRD](PRD.md)、[ARC](ARC.md) 和 [P0–P6 任务与验收记录](TASKS.md)。本稿保留原有阶段编号和历史结论。下文除本节明确列出的现状外，新增行为、接口名和数据结构均为拟议设计。此文档不授予访问实例、调用模型、推送、合并或部署的权限。

| 核对基线 | 可复用能力 | 基线尚缺能力与本轮落点 |
| --- | --- | --- |
| Alma `61c7c7f56` | [任务、工作树与对话核对](desktop-native/internal/app/collab_work.go)、[逐项确认](desktop-native/internal/app/collab_work_view.go)、[推送和 PR 回查](desktop-native/internal/app/collab_work_git.go)、[Gitea 读取](electron/gitea-reader.ts) | 独立于窗口的项目授权、调度、执行记录和修订预算。现有 PR 路径把草稿带入原表单，P4 的可选 MCP 凭据只读 → **已完成**（`collab_avatar.go`、`collab_avatar_runner.go`、单项目非管理 `panel:write` 分身凭据） |
| Alma P6-01、P6-02 | [轻量开发](desktop-native/internal/app/collab_dev.go)、[Design 文件交付与回执](desktop-native/internal/app/collab_design_delivery.go) | 将工作树和文件恢复机制接入统一执行周期。保留无 Git、无模型的手动设计交付 → **已完成**（隔离工作树 `collab_avatar_git.go` 与无 Git `collab_avatar_noncode.go` 接入统一执行周期，原手动路径保留） |
| CollabPanel `6fff4ce` | `CollabPanel.Domain/TaskNode.cs`、`WorkflowDag.cs` 已有版本、周期、驳回、重开和依赖传播。`CollabPanel.Application/TaskWorkflow.cs`、`ProjectService.cs` 已校验清单、会签、审核资格和依赖证据 | 缺少设备执行权、修订轮次和交付策略。现有审核摘要未覆盖代码、CI、合并和部署 → **已完成**（`AutomatedDelivery.cs`、`ExecutionStateMachine.cs`、`"ad-review-v1"` 审核摘要覆盖代码/CI/合并/部署） |
| CollabPanel 集成 | `CollabPanel.Api/Mcp/PanelWriteTools.cs` 已有 `start_task`、`submit_task`。`GiteaEndpoints.cs`、`GiteaSyncWorker.cs` 和 `CollabPanel.Infrastructure/PgGiteaSync.cs` 已有验签、去重、定期重读和同步租约 | MCP 每次写入生成新命令键。正式 PR 同步依赖当前提交，文本引用缺少执行归属。同步租约不授予任务执行权 → **已完成**（`operationId` 幂等回执、`collab.task_execution_pulls` 送审前绑定、任务执行租约与 Gitea 同步租约物理隔离） |
| CollabPanel 交付 | `CollabPanel.Application/DeliverableRules.cs` 支持 PR、文件、HTTPS 链接和文本，每次最多 20 个 PR。`CollabPanel.Contracts/Gitea.cs` 提供当前 PR 状态、head 和 CI 摘要 | 需要送审前绑定、完整检查项、实际合并结果、部署来源与冻结快照 → **已完成**（1..20 必交槽位、逐项检查、真实 `merge_commit_sha`、鉴权 `DeploymentClient` 与冻结证据快照） |

CollabPanel 后端路径均相对该仓库 `src/backend/`。现有项目自动化规则通知指定成员。Alma [看板调度](electron/board/board.ts)和[工作树创建](electron/gitService.ts)可供复用，但对话停止、卡片移动、普通评论均不能触发正式交付。P4 两轮人工路径曾使用合成 CI 状态，[历史记录](TASKS.md#61-p4-验收记录)不作为本方案的真实流水线验收证据。

**范围外**　不新增集中式代跑服务，不托管成员模型或 Git 凭据。本方案只观察合并与部署，不执行自动合并或生产发布。禁止代签和自审。GitHub 保留原路径，后续需独立适配。人工 PR 标签和无法核实的外链只能展示，不能充当自动验收证据。

<a id="requirements"></a>
## 2. 产品需求

### 2.1 派发与授权

| 编号 | 使用者与行为 | 必须满足的规则 | 状态 |
| --- | --- | --- | --- |
| R01 | 负责人为节点选手动或允许自动交付 | 明确执行成员、交付类型、验收条件、时机及允许的动作。代码任务还需实例、仓库稳定 ID、目标分支和必需检查。项目模板可预填策略，不能替成员授权 | ✅ 已完成（AD1 / `C01` / `TaskDeliveryPolicySection`） |
| R02 | 负责人预览派发影响 | 显示本人可见的下游节点、有效依赖阈值、ALL/ANY、时间及人工门槛。区分可能受影响与确定解锁。按当前生效的冻结依赖计算，不能泄露隐藏节点 | ✅ 已完成（AD1 / `C01` 影响预览与隐藏节点过滤） |
| R03 | 成员在 ADE 配置个人 BYOK 和本机项目分身 | 选择项目、允许的派发人、设备、受信任工作根目录、可读资料、可写路径、测试命令、模型及服务、费用与时间预算、有效期、修订上限和离开策略。显示实际接收数据的服务和资料范围 | ✅ 已完成（AD1 / MyGo ADE 分身设置与数据接收方预览） |
| R04 | 成员逐项预授权 | 分开控制读取、模型调用、本地修改、测试、提交、推送指定开发分支、创建或复用 PR、上传、首次送审、修订和重交。缺少预授权时转原确认流程。讨论、查看和评论权限不能推导出执行权限 | ✅ 已完成（AD1–AD3 / 四方权限交集与逐项预授权） |
| R05 | 成员暂停、接管或撤销 | 停止新动作，尽力取消在途动作，标明结果未知项。保留工作树、未提交改动、已推送提交和远端结果。恢复前核对身份、范围、预算、执行代次和当前事实 | ✅ 已完成（AD1–AD2 / `C06`·`C07` 暂停/接管/离线即时撤权） |
| R06 | 成员或审核人查看执行过程 | 节点抽屉并列显示业务状态和执行状态、派发人、成员与分身、设备最近在线时间、周期、修订轮次、当前动作、PR 与 SHA、检查、环境、核对时间、阻塞原因和证据。只向有权用户显示相应控制和资料 | ✅ 已完成（AD2–AD6 / 双端执行状态、修订、警告与只读 Mermaid） |

**有效权限**为项目派发范围、成员本机授权、CollabPanel 账号与令牌权限以及实际目标系统权限的交集。每次调用模型及执行写入前重新判断。拒绝、锁定、等待和状态核对均不得触发计费推理。成员允许读取文件不代表允许发送到云端。模型、任务文本、日志、评论和附件均不能改变执行权限。

改变目标分支、仓库绑定、执行成员、授权范围或验收条件，撤权、重开或切换身份时，旧执行凭据失效。同一范围内的正常版本推进需有可验证原因，不能把新版本直接填回旧命令。现有进行中任务限制新增指派人，接管不隐式改变成员名单。

### 2.2 交付条件

| 编号与策略值 | 送审条件 | 明确阻断的情况 | 状态 |
| --- | --- | --- | --- |
| R07 · `ChecksPassed` | 自动代码节点的建议默认项。全部必交 PR 属于本轮、目标正确、已就绪，当前 head 上所有指定检查逐项成功 | 草稿、关闭未合并、未知提交、缺项、失败、等待、跳过、取消、超时、结果不完整或过期 | ✅ 已完成（AD4 / V01–V05） |
| R08 · `Merged` | 满足指定检查，且全部必交 PR 已合入指定目标分支，取得实际合并结果 SHA | 仅关闭、合错分支、只知道 PR 的 head 或无法证明合并结果 | ✅ 已完成（AD6 / 真实 `merge_commit_sha`） |
| R09 · `Deployed` | 满足合并策略，指定环境有成功部署，制品或部署记录能追溯到本轮全部必交版本 | 环境错误、旧制品、无来源、版本关系不明或部署服务不可用 | ✅ 已完成（隔离鉴权 CD 已验 V06/V07；生产未配置时默认关闭 `409 POLICY_CONFLICT`） |
| R10 · `DeliverableReady` | 文件、HTTPS 链接或说明满足节点格式、附件、清单、会签和可机器核验的验收项。无法自动判定的条件交人确认 | 不虚构 PR 或 CI。审核附件与公开评论分别授权，链接内容不能自动扩大读取范围 | ✅ 已完成（AD6 / V11 `Files`·`Link`·`Text` 零 Git 隔离送审） |

检查策略显式区分 `Required` 与 `NoCI`。前者要求非空必需项清单，后者仅在有权者明确配置并记录原因后适用，不能由空列表、查询失败或无运行记录推断。CI 摘要仅用于展示，例如一个成功项和一个被跳过的必需项可能被汇总为通过。

配置时检查交付顺序。若仓库要求平台批准后才能合并，则禁止同时要求合并或部署后才能送审。外部规则无法确认时展示风险并指定处理人，在矛盾排除前暂停相关自动操作。要等部署成功且批准后才放行下游，应使用 `Deployed` 和 `Done` 依赖，并核对 ANY 的其他路径。当前依赖阈值只有 `InReview` 和 `Done`。

### 2.3 执行、修订和审计

| 编号 | 约束 | 状态 |
| --- | --- | --- |
| R11 | 派发、依赖变化、上线或重连只触发重读。仅对本人获派且允许自动执行的 Ready 任务竞争领取。不得使用强制放行，不能抢未指派任务。一个任务同一时刻只有一个有效主执行者 | ✅ 已完成（AD2 / PG 唯一主执行者事务锁） |
| R12 | 领取后建立独立工作树和可追踪的开发分支，核验变更范围及当前快照的实际测试结果。推送前检查授权与远端，禁止强推。创建或复用 PR 后立即登记归属，不能仅按分支名或作者认领 | ✅ 已完成（AD3 / 隔离工作树、快照校验、非强推与 C08 绑定） |
| R13 | 事件只提示重读。旧 head 的成功或失败均不触发本轮动作。陌生提交、来源冲突或不明确的远端结果转人工。CI 失败须按对应运行诊断，基础设施和权限故障不自动改代码 | ✅ 已完成（AD4–AD5 / V03 旧 head 阻断、16 KiB 脱敏日志与故障分类） |
| R14 | 仅从 InProgress 送审。服务端复核策略、清单、会签、任务版本和证据后冻结快照，返回提交 ID。待审期间 head、检查或其他必要证据失效时，阻止旧批准，保留有权者退回入口 | ✅ 已完成（AD4 / C10 冻结快照与待审红转绿锁存失效） |
| R15 | 正式驳回后读取对应提交 ID 的原因、附件及差异，逐项修订，在同一执行周期重交。未合并时更新原 PR，已合并时从最新目标分支开修复 PR 并关联原交付。Gitea 修改请求单列，普通评论不启动修订 | ✅ 已完成（AD5–AD6 / C12·C13 同 PR 快进修订 V05 与合并后修复 PR V06） |
| R16 | 首版建议每个执行周期最多自动修订 2 轮，成员可调低或关闭。CI 修复和正式驳回共用额度。预算不足、范围扩大、要求含糊或轮次耗尽时暂停，展示尝试、差异、失败原因和接管入口。禁止删测试或放宽检查换取通过 | ✅ 已完成（AD5 / V10 0..2 共用额度与 `REVISION_LIMIT` 持久暂停锁存） |
| R17 | 另一名有资格的审核人批准后结束自动修订。启用后续观察时仅更新合并和发布结果，事后故障单独告警，由有权者决定重开或新建任务。执行器不得自行批准、重开或改写已批准记录 | ✅ 已完成（AD6 / V06 批准后失败仅告警不重开 Done） |
| R18 | 记录触发者、授权引用与版本、执行者、操作、前后状态、费用摘要、测试、PR、SHA、审核与修订结果。按当前权限展示，任务视图和 Mermaid 仅读取事实。个人记忆和项目经验回流另行授权 | ✅ 已完成（AD6 / `get_execution_audit` 权限裁剪与脱敏 Mermaid） |

<a id="architecture"></a>
## 3. 架构与数据归属

### 3.1 组件边界

```mermaid
flowchart LR
    subgraph Panel["CollabPanel"]
        Policy[节点策略与 DAG] --> Run[执行归属与租约]
        Run --> Pulls[工作中 PR]
        Pulls --> Evidence[核对与证据快照]
        Evidence --> Review[送审与人工审核]
        Review --> Policy
    end
    subgraph Alma["成员本机 Alma"]
        Grant[本地授权与预算] --> Runner[执行器与操作记录]
        Runner --> Dev[独立工作树与测试]
        Runner --> Model[获准的 BYOK 模型调用]
    end
    subgraph Repo["Gitea 与部署服务"]
        PR[分支与 PR] --> CI[检查与合并结果]
        CI --> CD[部署与制品]
    end
    Policy -->|通知后重读| Runner
    Runner -->|领取与续租| Run
    Dev -->|成员身份推送| PR
    Runner -->|登记关联| Pulls
    Runner -->|请求送审| Evidence
    PR -->|事件提示| Pulls
    CI -->|受权查询| Evidence
    CD -->|受权查询| Evidence
```

- **CollabPanel** 负责业务状态、有效依赖、权限、执行归属、策略、仓库事实投影、证据、审批及审计。沿用 Contracts → Domain / Application → Infrastructure → Api 分层。既有前端任务抽屉和项目模板提供策略编辑与证据查看，独立浏览器和 Alma 内嵌页共用。
- **Alma** 的 `desktop-native/` MyGo 负责成员设置、确认、接管和本地进度。建议由本机 `alma-server`（`electron/`）承载与窗口生命周期分离的调度和恢复，`shared/` 存放本仓共享协议。复用现有 Skill、CLI、模型、Git 及测试能力。禁止新增内置模型工具、恢复 Electron 壳或让网页桥直接执行命令。浏览器端不能冒充已绑定设备。
- **Gitea 与部署服务** 分别提供仓库、PR、检查、合并、制品和环境事实。成员身份执行 Git 写入。CollabPanel 的仓库同步身份只用于获准的核对，不代成员推送。模型只参与开发、诊断和修订，确定性程序负责授权、状态迁移、等待和重试。

### 3.2 两类状态及三个计数

| 业务变化 | 自动执行状态与动作 |
| --- | --- |
| Locked 或未获授权 | 仅显示等待原因。`WaitingAuthorization` 可只存在本机，不创建运行、不计费 |
| Ready → InProgress | 原子领取成功后进入 `Claimed → Preparing → Developing → Testing`。失败方只读取现有执行 |
| InProgress | `Publishing → WaitingCI`，按策略继续 `WaitingMerge → WaitingDeployment`。非代码交付从准备、验证直接到 `Submitting` |
| InProgress → InReview | `Submitting → WaitingReview`。结果未知时先核实提交 ID，禁止第二次盲交 |
| InReview → InProgress | 仅正式驳回进入 `Revising → Testing`。不再次开始。CI 代码失败也可从 `WaitingCI` 进入 `Revising` |
| InReview → Done | `Completed`。允许只读观察，禁止恢复自动修订 |
| Done → InProgress | 人工重开已产生新周期。旧授权绑定和租约失效，重新核对后显式接续，不再调用开始 |
| 暂停、离线、撤销或接管 | `Paused` 保留进度，`Revoked` 终止旧执行资格。接续必须由服务端签发有效代次，不能复活旧代次 |

- `executionCycle` 由 TaskNode 在开始或重开时增加。`executionId` 标识本次执行记录。接管、重连和驳回均不能额外增加业务周期。
- `revisionRound` 从 0 开始，首次进入一次自动修订前原子占用 1 轮。重复事件、重复请求和恢复同一轮不重复扣减。一个周期内接管或换设备不清零。另按实际调用记录费用和用时。
- `submissionId` 标识一次正式送审。首交和每次重交各有新 ID。CI 修复可能发生在首次送审前，因此修订轮次与正式交付次数独立。

### 3.3 记录与约束

以下是逻辑实体，物理表名和迁移在 AD0 核定。尽量扩展原有存储。

| 所属方 | 记录 | 关键约束 |
| --- | --- | --- |
| Panel | 节点策略、派发版本 | 每次有效修改留版本。授权引用不能包含密钥。旧节点缺省为手动 |
| Panel | 执行、租约、修订和事件 | 每任务最多一个有效主执行者。记录项目、任务、周期、派发成员、分身、设备、代次、到期、最近心跳、操作及阻塞原因。租约与 Gitea 同步工作租约分离 |
| Panel | 工作中 PR | 按实例、仓库稳定 ID、PR 号和执行归属关联，记录目标、head、创建者、来源、必交位置及被修复的原提交。正式交付前即可同步 |
| Panel | 检查、合并、部署投影 | 可更新的最新事实，含来源、版本、完整性、核对时刻及错误。网络失败保留历史展示并标注过期 |
| Panel | 交付快照、审核与命令回执 | 以提交 ID 关联不可变证据，保留每次审核及原始关系。现有项目事件、操作幂等与强制审计同事务提交 |
| Alma | 项目分身授权 | 按本机配置档、Panel 实例、用户、项目、设备隔离。只保存密钥引用，令牌和模型密钥不进入页面桥、项目文件或团队审计 |
| Alma | 运行进度、外部操作、用量 | 记录工作树、分支、基准提交、测试快照、已消耗预算、稳定操作 ID、预期效果与确认结果。重启先核实再调度 |

### 3.4 并发、离线和回退

1. **领取**　在 CollabPanel 现有锁顺序下重验账号、指派、权限、策略、版本和门槛。同一事务完成开始、归属、首个租约、事件、审计和回执。唯一性冲突由失败方重读，成功响应丢失时按原操作查询。
2. **续租**　以服务端时间为准。续租不增加代次，接管、撤销、租约失效后的重新授予必须使旧代次无效。每条执行写命令核验当前主体和代次。原有手动或通用 MCP 写路径也需检查活跃执行冲突，显式接管后再写。审批、撤权和暂停不依赖旧设备配合。
3. **断线**　本机失去有效执行资格或不能核对授权时停止新动作，服务端继续核对仓库事实。重连按“当前身份与权限 → 已有执行 → 未知操作 → 最新任务及远端 → 下一步”恢复。禁止迁移到其他成员或批量重放旧命令。
4. **远端边界**　Panel 无法撤销独立 Git 凭据或撤回已发出的网络请求。Alma 每次外部写前重验，接管后核实在途结果。若要求 Gitea 直接拒绝旧设备写入，需验证仓库侧限制或短期凭据。未验证前不得承诺此保证。
5. **兼容与关闭**　先发布增量契约，再接消费方，最后按项目和能力启用。关闭后停止新增自动动作，核实在途写入，保留证据及工作树，允许人工接管。旧客户端不得通过旧路径跳过已生效的策略或重新批准过期证据。

<a id="contract"></a>
## 4. 跨仓库接口契约草案 v1

### 4.1 协议和身份

**契约所有者为 CollabPanel.Contracts。** 下表给出逻辑操作名、字段和语义。已有 `/mcp` 使用独立 Bearer Agent 凭据。新增操作的传输映射和契约样例在 AD0 冻结。管理、人工审批及接管走现有受保护的人类会话命令。不得把管理能力随执行令牌下发。Alma 用显式版本适配器消费契约，双方以同一组合成请求、响应和错误样例做兼容测试。

| 项目 | 约定 |
| --- | --- |
| 协议 | `schemaVersion=1`，JSON 使用 camelCase。GUID 用 UUID 字符串，时间用 UTC RFC 3339。外部仓库 ID、PR 号和运行号在新增跨端 DTO 中用十进制字符串，提交用完整 SHA。已有接口保留原类型，适配时不得丢失 64 位精度 |
| 身份 | MCP 读需 `panel:read`，执行写还需 `panel:write`、本人单项目凭据、账号当前业务权限与有效执行授权。服务端从认证上下文取得成员身份，不信任请求体自报用户。`deviceId` 和 `agentId` 只用于定位，须验证设备绑定，不能单独作为认证证明 |
| 范围 S | `projectId, taskId`。服务端实例由已核对的连接确定，不接受正文指定任意服务地址。项目列表操作只需 `projectId` |
| 版本 V | `expectedVersion, policyVersion, assignmentVersion`。`expectedVersion` 是任务版本。策略和派发版本必须与授权范围一致。普通进度变化经重读并核实原因后产生新意图 |
| 写入 W | `operationId` 为调用方在发起前持久化的 UUID。服务端按主体、作用域、操作类型和操作 ID 检查规范化请求摘要。相同键及内容返回原回执，不同内容拒绝。重放前仍核实读取权限，旧回执不恢复执行资格 |
| 执行 E | `executionId, executionCycle, leaseGeneration, deviceId`。由服务端核验当前持有者、周期、代次、有效期及凭据关系。续租和执行进度使用 `expectedExecutionVersion` 做并发控制，与频繁变化的业务版本分离 |
| 成功结果 | 写操作返回 `operationId`、资源标识、受影响的新版本和 `serverTime`。执行响应另含 `executionVersion, state, revisionRound`。服务端生成的 `requestId` 用于排查单次请求，不作为幂等键 |
| 失败结果 | `code, requestId, retryable`，按权限附 `currentVersion, blockedReasons[], retryAfter`。未知结果优先查询，`retryable` 不能授权盲重放。遇到未知协议、能力或枚举值，关闭受影响的自动路径，保留手动入口 |

现有命令 `start_task` 返回任务版本，`submit_task` 返回提交 ID。当前 `get_task` 的历史视图不能完整定位每次历史提交和全部 PR。新增执行操作需复用原业务服务并传入稳定命令键，不能只在客户端连续调用旧工具模拟事务。P4 只读凭据不升级，P6 文件上传继续复用 `uploadId`。

### 4.2 关键数据对象

| 对象 | 字段和约束 |
| --- | --- |
| `DeliveryPolicy` | `mode` 为 `Manual / Agent`。含 `policyVersion, assignmentVersion, dispatcherId, executorMemberId, deliverable, timing, acceptanceCriteria[], allowedActions[], observeAfterApproval`。代码任务另含 `bindingId, instanceId, repositoryId, targetBranch, requiredPullSlots[], checkMode, requiredChecks[]`。部署必填 `environmentId`，无 CI 必填 `noCiReason` |
| `GrantRef` | `grantId, grantVersion, agentId, deviceId, expiresAt`。服务端仅存必要引用和授权范围摘要。本地保留目录、可读内容、模型接收方、预算与离开策略。撤销必须可被关联到活动执行 |
| `Execution` | `executionId, executionCycle, executionVersion, taskVersion, policyVersion, assignmentVersion, memberId, agentId, deviceId, leaseGeneration, leaseExpiresAt, state, revisionRound, revisionLimit, lastAction, blockedReasons[], lastVerifiedAt`。敏感内容按调用者裁剪 |
| `ExecutionPull` | `pullBindingId, slotId, instanceId, repositoryId, number, sourceBranch, targetBranch, headSha, state, createdBy, source, required, repairsSubmissionId?`。必交位置由策略定义，不能靠客户端少报 PR 缩小集合 |
| `CheckRun` | `provider, checkKey, headSha, runId, attempt, result, url, observedAt`。检查键须可区分同名工作流与作业。只接受该 head 上权威、完整、最新一次的终态，身份或顺序不明时阻断 |
| `MergeEvidence` | `pullBindingId, targetBranch, mergedAt, mergeResultSha, url`。支持实际合并结果与 head 不同，不能拿 head 替代结果 |
| `DeploymentEvidence` | `provider, deploymentId, environmentId, result, artifactId, sourceShas[], url, observedAt`。须能证明制品包含所需合并结果，不能只匹配环境名或时间 |
| `DeliveryEvidence` | `evidenceId, evidenceVersion, digest, policyVersion, executionId, executionCycle, revisionRound, pulls[], checks[], merges[], deployments[], tests[], deliverableRefs[], verifiedAt, complete, blockedReasons[]`。测试标注对应提交或内容摘要、命令标识、结果和可访问的证据链接 |
| `SubmissionReceipt` | `submissionId, taskVersion, executionId, executionCycle, revisionRound, evidenceId, digest, submittedAt`。交付摘要覆盖本次有序交付物及证据，批准记录保留提交和快照引用 |

必交位置表示策略需要的独立成果，例如“后端改动”和“前端改动”。AD4 固定一个位置，AD6 允许多个。每个位置必须有当前有效绑定，同一 PR 不得重复充当多个必交成果。修复 PR 替换该位置的当前版本，同时保留原交付链。首版按项目当前单仓库绑定处理，多 PR 不隐含跨仓库授权。

### 4.3 调用方、操作与结果

S、V、W、E 见 4.1。表中新增名称不代表现有 MCP 已注册对应工具。服务端对所有自动写操作都要重验策略、当前权限及对应资源版本。

| 编号与逻辑操作 | 调用方及必要输入 | 成功结果与限制 | 实现状态 |
| --- | --- | --- | --- |
| C01 `get_delivery_policy` / `save_delivery_policy` | 有权成员读 S。负责人写 S + V + W + 策略及预览使用的图版本 | 返回策略、真实下游阈值、影响及冲突。保存时重算，图或策略过期拒绝。模板预设不创建成员授权 | ✅ 已完成（AD1 / HTTP + MCP `PanelReadTools`） |
| C02 `list_ready_assignments` | Alma 读 `projectId, cursor?, limit?` | 仅返回本人可执行的 Ready 候选、版本和下一页游标。不发执行权。重连还须按任务或本机运行记录查询已有执行 | ✅ 已完成（AD2 / HTTP + MCP `PanelReadTools`） |
| C03 `claim_task_execution` | Alma 写 S + V + W + `grantRef` | 同一事务领取并开始，返回开始后的 Execution 和租约。任务不满足、已领取或发生冲突时零次新开始 | ✅ 已完成（AD2 / HTTP + MCP `PanelAvatarTools`） |
| C04 `get_task_execution` | Alma 或有权用户读 S，可加 `executionId` | 当前或指定执行、活动绑定、最后已确认动作、预算摘要及待核实项。支持开始回执丢失时按 S 查找 | ✅ 已完成（AD2 / HTTP + MCP `PanelReadTools`） |
| C05 `renew_execution_lease` / `report_execution_progress` | 持有者写 S + E + W + `expectedExecutionVersion`，进度另带动作、状态和用量增量 | 返回新执行版本及到期时间。拒绝过期代次。进度报告不能自行改变任务状态或把 CI 标为通过 | ✅ 已完成（AD2 / HTTP + MCP `PanelAvatarTools`） |
| C06 `pause_execution` / `takeover_execution` / `revoke_execution_grant` | 有权人员写 S + W + `executionId, expectedExecutionVersion, reason`。撤权关联 `grantId`，本机授权者可在离线时立即本地停用 | 停止自动调度、使旧代次失效并记录在途项。远端撤销未确认时明确显示待同步。接管不授予他人的模型或设备权限 | ✅ 已完成（AD1–AD2 / HTTP `/api/cmd` + MCP） |
| C07 `resume_execution` | Alma 经授权写 S + V + W + `executionCycle, grantRef`。接续已有执行另带 `executionId, expectedExecutionVersion`，人工重开后的新周期需有权者确认 | 在 InProgress 核对周期后返回新代次。重开后为新周期建立记录，禁止再次开始。InReview 仅恢复观察，不授予修改交付的权限 | ✅ 已完成（AD2 / HTTP + MCP `PanelAvatarTools`） |
| C08 `bind_execution_pull` | Alma 写 S + V + E + W + `slotId, repositoryId, number, sourceBranch, targetBranch, headSha, source, repairsSubmissionId?` | 服务端核查实例、绑定、归属与 PR 事实，登记或更新工作中 PR，返回绑定 ID 和同步状态。歧义暂停 | ✅ 已完成（AD3 & AD6 / 多槽位 + `repairsSubmissionId`） |
| C09 `get_delivery_evidence` | Alma 或有权审核人读 S + `executionId`，可指定 `submissionId` | 返回当前核对结果、`evidenceVersion` 和 `digest`，另列指定提交的冻结快照、差异及阻塞原因。日志仅按授权的仓库、运行及作业读取 | ✅ 已完成（AD4 & AD6 / 合并·部署·非代码） |
| C10 `submit_execution` | Alma 写 S + V + E + W + `revisionRound, evidenceVersion, expectedEvidenceDigest, pullBindingIds[], note?, tests[], attachmentIds[], link?` | 使用 C09 返回的版本和摘要核对前置事实。服务端从策略重建完整集合，按类型校验交付物，原子冻结最终快照并调用原提交逻辑。返回 SubmissionReceipt 和 InReview | ✅ 已完成（AD4 & AD6 / 多 PR 与非代码） |
| C11 `get_operation_result` | 原调用主体读 S + `operationId, operationType` | 返回 `Pending / Succeeded / Rejected / Unknown` 及获准的原回执。未查到记录不能单独证明外部动作没有发生 | ✅ 已完成（AD1–AD2 / HTTP + MCP `PanelReadTools`） |
| C12 `get_revision_request` | Alma 读 S + `executionId, submissionId` | 返回对应正式判决、周期、原因、可读附件、原 PR 列表及证据差异。评论、评审草稿和 Gitea 修改请求不能伪装成正式驳回 | ✅ 已完成（AD5 / HTTP + MCP `PanelReadTools`） |
| C13 `begin_revision` | Alma 写 S + V + E + W + 当前轮次、触发类型及 `submissionId` 或失败的 `pullBindingId, headSha, runId, attempt` | 验证当前失败或正式驳回，按触发事实去重，在周期内占用一次额度，返回新轮次。并发触发不可重复扣减 | ✅ 已完成（AD5 / HTTP + MCP `PanelAvatarTools`） |
| C14 原 `review.approve` / `review.reject` | 有资格的另一人通过原审核界面提交任务版本、提交 ID、审核证据摘要及适用的原因、附件 | 继续执行原审核权限和防自审规则。批准需通过 4.5 的新鲜度核对，正式退回保留原提交证据并回到 InProgress | ✅ 已完成（AD4 & AD6 / `"ad-review-v1"` + 锁外预探测部署） |

**典型顺序**　事件触发 C02，先用 C04 排除已有执行，再用 C01、C03 核对和领取。执行期间用 C05，PR 创建后立即 C08。C09 合格后调用 C10。丢失回执先 C11。C14 驳回后走 C12、C13、C08–C10，不能回到 C03。若 CI 已在首次送审前失败，则从 C09 进入 C13，不虚构提交 ID。

### 4.4 事件与外部系统

| 来源 | 入站事实 | 消费规则 |
| --- | --- | --- |
| Panel 项目流 | 指派、门槛变化、开始、提交、审核、重开、权限变化 | 复用项目级序号、上下文、epoch 和授权投影。设备上线主动重读，游标无效时重建授权快照。后台订阅需独立受权，不能复制浏览器 Cookie |
| Gitea Webhook | PR、提交状态、工作流运行或作业、仓库变化 | 沿用验签。按来源实例与投递 ID 去重，持久化待核对目标。`gitea.changed` 只提示刷新，不代表项目序号前进。定期补查漏报 |
| Gitea 查询 | 实例、仓库 ID、PR 号、源和目标、head、草稿及合并状态、逐项检查与运行 | 读取触发前后核对 head，发生变化丢弃混合结果。按稳定运行 ID 获取失败日志，先裁剪和脱敏，再按模型授权使用 |
| 部署服务 | 环境、部署记录、制品、来源提交和结果 | 受权事件或定期查询后回源核实。无可靠来源时禁用部署交付，保留其他可用策略 |

新增事件最少保存 `source, deliveryId, projectId, taskId?, executionId?, resourceRef, occurredAt, receivedAt`，不记录令牌或原始私有正文。外部事件按已核实的绑定映射项目，不能信任载荷里的项目或成员声明。按资源合并重复唤醒，先保存事实再推进消费游标。遵守现有请求限额并处理限流，等待不产生模型消耗。

### 4.5 证据变化与结果未知

**送审和批准分两步核对。** 先在数据库锁外查询外部事实，再在受保护事务内重验账号、节点、策略、执行归属、绑定集合和证据版本，比较本次读取与最新投影。发现更新、过期、读取不完整或无法核实时拒绝操作，重新取证。不得在数据库事务中等待模型、CI 或部署结束。

正式交付时冻结快照，审核摘要同时覆盖原 DAG 证据与本次交付快照、当前必要证据版本。待审期间关键事实变化要保留失效标记，后续同一 head 重新转绿也不能自动恢复旧批准。审核人刷新后仍可针对原提交正式退回。Panel 事务不能保证外部系统在最后一次查询后完全不变，需记录核对时间和版本，批准后发现变化按 R17 告警。

| 情况 | 处理 |
| --- | --- |
| 领取或正式提交超时 | 用同一操作 ID 查服务端回执，按任务、周期、轮次、交付摘要及提交历史核实。仅在证明可重试时复用原键与原内容 |
| Git 推送超时 | 本机先记录仓库 ID、分支、预期旧值、目标 SHA 和执行归属。查远端指向及归属，已达目标则确认，分歧或无法判定则暂停，禁止强推 |
| 创建 PR 超时 | 按实例、仓库、源分支、目标分支、head、执行记录和 PR 状态查证。唯一匹配且归属明确才复用。无匹配但结果仍不明或多匹配时停止 |
| 上传或发布附件超时 | 复用原 `uploadId` 和文件摘要，按文件 ID 核实发布位置及历史。不得改发公开评论，不能把暂存成功视为送审成功 |
| 版本或权限变化 | 区分已确认的正常进度与改派、撤权、重开、陌生提交。前者重算下一步，后者使旧意图失效。未知写入先核实，禁止换版本直接重发 |

**拟议错误语义**　保留原有 `VERSION_CONFLICT`、`CHECKLIST_INCOMPLETE`、`SIGNOFF_PENDING`、`SELF_REVIEW`、`REVIEW_EVIDENCE_CHANGED`。新增 `EXECUTION_TAKEN`、`LEASE_STALE`、`GRANT_REVOKED` 时停止旧执行。`EVIDENCE_INCOMPLETE`、`EVIDENCE_CHANGED` 时展示缺项并重新核对。`OPERATION_MISMATCH`、`RESULT_UNKNOWN` 时暂停查证。`REVISION_LIMIT`、`BUDGET_EXHAUSTED` 时转人工。具体命名和传输错误映射由 AD0 固定。

<a id="tasks"></a>
## 5. AD0–AD6 实施任务

AD0–AD6 已完成本地实现与隔离多系统验收（`V01`–`V11` 全量通过；其中 `Deployed` 使用隔离的鉴权 CD 服务联调验证，生产未配置 `Deployment:ApiUrl` / `Deployment:Projects` 时保持默认关闭 `409 POLICY_CONFLICT`）。每项由表中模块主责，跨仓库工作先确定契约、迁移和最小失败用例，再接消费方与界面，最后开放入口。AD0 → AD1 → AD2 → AD3 → AD4 是首版主线。AD4 后分别推进 AD5 与 AD6 的证据适配并完成全量回归。工作量为早期估算，合计 32–51 人日，不含未确认的 Gitea fork 或自定义部署系统开发。

### AD0 · 契约和业务规则（双方，2–3 人日） — ✅ 已完成（Panel `885d9d7` / Alma `e98c299b8`）

- [x] **AD0-01**　Panel 主责。核定 R01–R18、状态转换、版本来源、执行唯一性、强制会签、原有审核摘要扩展和旧客户端行为，确定相关 ADR 与迁移顺序。
- [x] **AD0-02**　双方。按 C01–C14 固定传输、鉴权、字段可空性、错误、稳定操作键、重放期限和兼容样例。覆盖双设备抢占、未知结果、正式驳回和证据失效。
- [x] **AD0-03**　双方。核对第 7 节能力清单，列出可用、未验证和禁用项。准备两设备、三角色、隔离仓库及真实流水线验收方案。

**退出条件**　能从每个业务动作追到权限、输入、结果、失败处理和验收编号。双方以同一组样例验证契约。未验证能力有明确关闭路径。 **【已达成】** ADR-009 §1–§7 与双仓逐字节一致 16 用例共享契约 `ad6-v1`（SHA-256 `7B11A96C409EFD4994F00203372633D0310E412E3A0B244B210928DE3DC26E8A`）全部通过。

### AD1 · 派发策略和本机授权（双方，4–6 人日） — ✅ 已完成（Panel `885d9d7` / Alma `e98c299b8`）

- [x] **AD1-01**　Panel。实现 C01、节点抽屉、模板预设、有效依赖预览、循环风险校验和手动默认值。旧任务升级后不产生自动写入。
- [x] **AD1-02**　Alma。实现项目分身设置、成员与设备绑定、授权范围、预算和数据接收方预览。没有预授权的动作转人工确认，取消不得产生调用。
- [x] **AD1-03**　双方。建立授权引用、变更失效与撤权同步。检查原 P4 只读凭据和 P6 无 Git 文件交付，隔离讨论、管理和执行权限。

**退出条件**　通过 V02、V11 的配置及授权部分。负责人不能代成员开启 BYOK，越权请求零模型调用。此阶段只配置，执行入口保持关闭。 **【已达成】** PostgreSQL 18.6 `--mcp`/`--templates`/`--gitea` 与 `TestCollabAvatarLivePanelIntegration` 通过，越权与关闭状态 `modelCalls=0`。

### AD2 · 事件调度、原子领取和恢复（双方，5–8 人日） — ✅ 已完成（Panel `a967be5` / Alma `dcd31e812`）

- [x] **AD2-01**　Panel。实现 C02–C07，在真实 PostgreSQL 并发事务中验证开始、唯一主执行者、续租、过期、接管和旧代次拒绝。同步租约与任务租约分开。
- [x] **AD2-02**　Alma。持久化本机执行、操作和用量。通过受权事件或补查唤醒，验证断电、重连和身份改变。暂停时保留工作树及证据。
- [x] **AD2-03**　双方。实现 C11 与运行状态展示，验证领取成功但客户端丢失回执。测试手动入口和通用 MCP 不能绕开执行归属。

**退出条件**　V01、V02、V08 的调度部分通过。两台设备只开始一次，旧设备后续写入被拒，重连不重复开始。可停在 Preparing 验证调度，不必调用模型。 **【已达成】** 并发唯一领取、租约代次推进、手动写阻断与丢失 `claim` 回执恢复全部验证通过。

### AD3 · 本地开发、测试与工作中 PR（Alma 主责，5–8 人日） — ✅ 已完成（Panel `a967be5` / Alma `dcd31e812`）

- [x] **AD3-01**　Alma。领取后从已核实基准创建独立工作树及分支。按授权组织输入、开发、检查差异与运行指定测试，记录测试对应快照。工作树变化使旧测试结果失效。
- [x] **AD3-02**　Alma。分别控制提交、推送和 PR 创建，持久化操作意图，执行前重验，超时回查。优先核实已有绑定和远端结果，拒绝陌生提交或歧义匹配。
- [x] **AD3-03**　Panel。实现 C08，将工作中绑定纳入后台核对及任务抽屉，允许零正式交付时查看进度，保持手动草稿和正式记录独立。

**退出条件**　V01、V03、V08 的工作树和 PR 部分通过。保留成员原有改动，本地测试失败零推送，丢失创建回执后远端只有一个 PR。尚未允许自动送审。 **【已达成】** 独立工作树保留主工作区未提交改动、快照变化失效、丢失 `git.push`/`gitea.pr.create` 回执远端仅 1 个 PR 验证通过。

### AD4 · 逐项 CI 与自动送审（Panel 主责，5–8 人日） — ✅ 已完成 · MVP（Panel `a967be5` / Alma `dcd31e812`）

- [x] **AD4-01**　Panel。实现 C09，扩展 Gitea 状态读取、事件去重、检查分页与运行标识，拒绝旧 head、缺项和不完整结果。先支持一个仓库一个必交 PR。
- [x] **AD4-02**　双方。实现 C10、C11，提交变更说明、实际测试结果和追溯链接。服务端重建必交集合、核实策略及会签、冻结证据、原子提交，回执丢失可查。
- [x] **AD4-03**　Panel。扩展 C14 和审核界面，展示冻结版本与最新状态差异。验证待审期间换 head、CI 转红、重新转绿、旧客户端批准及人工退回。
- [x] **AD4-04**　双方。跑通真实隔离 CI 与双端人工审核，验证手动任务、未授权节点和原有交付历史不变。按项目开关启用，演练关闭和接管。

**退出条件 · MVP**　V01–V03、V07–V09、V11 中单 PR 与 CI 路径通过。一次派发、一次领取、一个 PR、一次有效送审和一次异人批准可追溯。确认两种依赖分别在待审和有效完成时解锁。未开放能力单列，不宣称全部场景通过。 **【已达成】** 隔离三系统 `TestCollabAvatarLiveMvpEndToEnd` 通过（`8.91s`，真实 Gitea CI webhook 1 次，`modelCalls=1`，`prs=1`，`InReview` 解锁 C、`Done` 解锁 B，红转绿锁存失效与关闭接管演练通过）。

### AD5 · CI 修复与正式驳回重交（双方，5–8 人日） — ✅ 已完成（Panel `780801f` / Alma `de9651615`）

- [x] **AD5-01**　Alma。按运行 ID 获取限定日志，区分代码、环境、凭据和服务故障。只有明确的代码问题可进入自动修订，其他失败等待恢复或接管。
- [x] **AD5-02**　双方。实现 C12、C13，校验正式判决与提交 ID，生成逐项修订清单。CI 和驳回共用轮次和预算，重试同一修订不得重复扣减。
- [x] **AD5-03**　Alma。未合并时更新原 PR，复测并重交。Panel 展示每轮差异、测试、失败原因和新旧证据。已合并时先转人工，待 AD6 支持修复 PR 后再开放自动处理。

**退出条件**　V05、V09、V10 通过。一次开始、两次交付、两个证据快照、一次有效批准。普通评论不启动修订，预算耗尽可接管。 **【已达成】** `TestCollabAvatarLiveAd5Ad6EndToEnd` 通过：同 PR `#3` 快进重交（1 周期 2 交付 2 快照）、普通评论 `REVISION_NOT_AVAILABLE` 零模型调用、服务故障 0 轮扣减、共用 2 轮上限 `REVISION_LIMIT` 持久锁存暂停。

### AD6 · 多 PR、合并、部署及全量验收（双方与外部系统联调，6–10 人日） — ✅ 已完成（Panel `780801f` / Alma `de9651615`；生产外部 CD 未配时默认关闭）

- [x] **AD6-01**　Panel。扩展必交位置、多个 PR 和修复关系。覆盖部分成功、部分失败、缺失绑定和重复绑定。实现合并时机与目标分支、实际结果 SHA 核验。
- [x] **AD6-02**　双方。接入已确认的部署来源，验证环境和制品关系。已合并后驳回时从最新目标分支开修复 PR，等待新一轮合并与指定环境部署。批准后观察只告警。*（隔离鉴权 CD 服务已端到端通过；生产未配置 `Deployment:ApiUrl` / `Deployment:Projects` 时默认关闭，返回 `409 POLICY_CONFLICT`。）*
- [x] **AD6-03**　双方。以原 Files、Link、Text 规则接入自动验收，复用素材读取、暂存编号和附件回执。验证无 Git 路径、评论与送审隔离、人工确认项和模板循环风险。
- [x] **AD6-04**　双方。完成授权审计、只读过程视图及 Mermaid，核对隐私裁剪与关闭回退。按第 6 节重跑全部场景并核对真实对象数量。

**退出条件**　V01–V11 已在隔离多系统环境全部通过（`TestCollabAvatarLiveAd5Ad6EndToEnd` 退出码 0，`15.59s`，`modelCalls=2`）；生产未配置外部 CD 来源时，`Deployed` 策略保持默认关闭（`409 POLICY_CONFLICT`），不影响已验收能力。

<a id="acceptance"></a>
## 6. 联调验收与回归

**统一夹具**　使用隔离项目、真实 PostgreSQL、独立文件卷、自部署 Gitea 测试仓库、真实 CI 和测试部署环境。成员甲在两台设备上登录，乙为独立合格审核人，丙无权访问。A 为交付任务，B 仅依赖 A 有效 Done，C 仅依赖 A 达到 InReview，另设 ALL/ANY、时间门槛和会签用例。使用获准的合成资料和模型，记录每步调用次数与实际对象数量。

| 用例 | 操作与故障注入 | 通过条件 | 主要阶段 | 验收状态与实测证据 |
| --- | --- | --- | --- | --- |
| V01 | 先派发后解锁，两设备重复收到通知 | 锁定期零模型调用。解锁后一次开始、一个有效主执行者、一棵执行工作树和一个工作分支 | AD2、AD3 | ✅ 已通过（`TestCollabAvatarLiveMvpEndToEnd` + PG 并发锁） |
| V02 | 未授权、超预算、改派、撤权、接管和旧设备恢复 | 未授权步骤零执行。旧代次新增平台写入为零，核对在途 Git 结果，保留已有工作。单列仓库侧拒写能力 | AD1、AD2、AD3 | ✅ 已通过（`TestCollabAvatarLivePanelIntegration` + MVP；仓库侧独立 Git 凭据拒写按 §3.4 不作承诺） |
| V03 | 推送 A 后再推 B，迟到 A 的成功或失败事件 | 只采纳 B，B 合格前零次送审，旧失败不触发修订 | AD3、AD4、AD5 | ✅ 已通过（MVP + `BeginRevision` 旧 `headSha` 校验） |
| V04 | 两个必交 PR 仅第一个通过，第二个失败后重跑 | 等待第二个，展示仓库、PR 与运行编号。全部合格后只送审一次 | AD6 | ✅ 已通过（`TestCollabAvatarLiveAd5Ad6EndToEnd` 双槽位 `backend`/`frontend`） |
| V05 | 首轮送审、正式驳回、原 PR 修订、重交并批准 | 一次开始、同周期两份交付和快照、一次批准。待审时 B 锁定 C 就绪，退回后两者锁定，批准后两者就绪 | AD5 | ✅ 已通过（`TestCollabAvatarLiveAd5Ad6EndToEnd` `ReconcileAndStep` 同 PR `#3`） |
| V06 | 原 PR 合并、部署后被驳回 | 新修复 PR 关联原提交，必须有新合并版本及指定环境成功记录。旧部署不放行 | AD6 | ✅ 已通过（隔离鉴权 CD 已验 `TestCollabAvatarLiveAd5Ad6EndToEnd`；生产未配 CD 默认关闭 `409 POLICY_CONFLICT`） |
| V07 | 关闭未合并、目标错误、检查缺失或跳过、错误环境、无制品来源 | 分别阻断对应策略，界面列明缺少的证据。显式无 CI 策略独立验证 | AD4、AD6 | ✅ 已通过（MVP + `AutomatedDeliveryCases` + AD5–AD6 `wrong_deployment_environment:staging`） |
| V08 | 断电、事件乱序、开始或推送、创建 PR、正式提交回执丢失 | 离线不代跑，重连先查证。远端无重复 PR、重复交付或重复开始，歧义时暂停 | AD2–AD6 | ✅ 已通过（MVP 丢回执恢复 + AD5–AD6 `begin_revision` 幂等去重） |
| V09 | 待审时换 head、CI 转红或出现普通评论 | 旧证据不能批准。评论不启动修订，只有正式退回后才允许重交 | AD4、AD5 | ✅ 已通过（MVP 红转绿锁存/`head_changed_during_review` + AD5–AD6 `REVISION_NOT_AVAILABLE`） |
| V10 | CI 修复和驳回合计用完 2 轮，或要求超范围 | 无第三轮自动修改。展示累计用量、尝试摘要、差异、阻塞原因和接管入口 | AD5 | ✅ 已通过（AD5–AD6 服务故障 0 轮 + 共享上限 `REVISION_LIMIT` 持久暂停零模型调用） |
| V11 | 手动任务、无 Git 文件任务、链接、说明及合并循环策略 | 手动无新增自动写入。非代码任务无需 PR，附件未误发评论。循环策略被拦截，未知外部规则有明确处理人 | AD1、AD4、AD6 | ✅ 已通过（AD1 `--gitea` + AD5–AD6 `Files`/`Link`/`Text` 0 公开评论 0 Git/PR + 未配 CD `409`） |

**回归与证据**　复用 [原有验证入口](TASKS.md#8-验证入口)。本节 V01–V11 对应设计增补的 01–11，与原文档的 V1–V6 环境编号分开。每次记录两仓版本、实例与工具版本、角色、策略和授权版本、触发次序、脱敏操作 ID、周期、代次、轮次、提交 ID、PR/SHA、运行和部署链接、预期与实际结果、证据位置及未测原因。

- [x] Alma 扩展 `TestCollabWork*`、`TestCollabDesign*`、`TestCollabLink*` 和执行恢复测试，按影响检查 Go、Web 构建、服务端类型及测试。实机验证 Windows MyGo、WebView2、关闭集成和本机重启。*（已通过：`TestCollab*` `3.193s`、`GOOS=js GOARCH=wasm` 构建 exit 0、`build-server.ts` exit 0、Vitest `11/11`；安装包发布级桌面回归待分支合并发布时执行。）*
- [x] Panel 扩展 `PostgresWorkflowCases`、`PostgresGateCases`、`PostgresMcpCases`、`PostgresGiteaCases` 和前端同步、草稿、审核用例。按 `engineering-checks.md` 执行适用门禁，真实数据库验证事务、冲突与授权，独立复核核心权限和状态机改动。*（已通过：`dotnet build Release` 0 警告 0 错误、`Architecture.Tests` `5/5`、`Contract.Tests`、M0.5 `sync`/`draft`/`wire`、`check-alma` `4/4`、前端 `EC18`/`typecheck`/`build`、PG 18.6 `--mcp`/`--templates`/`--gitea`。）*
- [x] 联调对照服务端执行、交付和审核历史，以及远端分支、PR、工作流及制品数量。模型输出、合成 CI、单元测试、截图或页面提示都不能单独作为端到端通过证据。测试未运行、受阻、失败、通过分别记录。*（已通过：`TestCollabAvatarLivePanelIntegration`、`TestCollabAvatarLiveMvpEndToEnd`、`TestCollabAvatarLiveAd5Ad6EndToEnd` 全部 exit 0，证据记于 [TASKS.md](TASKS.md)、[Completed.md](Completed.md)、[Findings.md](Findings.md)。）*

<a id="open"></a>
## 7. 待决事项与最晚确认时间

| 待核实的决定 | 主责及期限 | 未确认时的处理 | 核定结论与状态 |
| --- | --- | --- | --- |
| 设备绑定证明、租约期限与续租间隔、离线撤权同步、接管权限和回执保留期 | 双方 AD0 定契约，AD2 实测 | 不启用无人值守领取，不假定独立 Git 凭据已失效 | ✅ 已核定并验证（`90s` 租约 / `60s` 续租阈值 / `30d` 回执保留 / 离线即时撤权） |
| 成员预算单位、费用计量来源、模型可见范围、离开时策略和项目经验回流 | Alma AD1 | 未授权不调用，无法判定剩余额度时暂停。经验回流默认关闭 | ✅ 已核定并验证（`MaxModelRequests`/`MaxTotalTokens`/`MaxCostUSDMicros` 与 `BUDGET_UNKNOWN` 阻断；经验回流关闭） |
| 执行凭据与旧 MCP、网页手动入口的冲突检查，自动运行与人工接管的事务顺序 | Panel AD0 定规则，AD2 验证 | 不允许旧路径绕过执行者校验，保留明确接管入口 | ✅ 已核定并验证（`BlocksLegacyWorkWrite` 阻断旧手动/MCP 写） |
| Gitea 实例版本、必需检查身份、运行与日志权限、分支保护、核对时效及回调覆盖 | 双方 AD0 盘点，AD4 前实测，日志在 AD5 前验证 | 只有汇总 CI 时只展示，不开放逐项自动送审。无日志权限不自动诊断 | ✅ 已核定并验证（Gitea `29.0.0+dev-528-g1cfcd00880` 逐项状态与 16 KiB 脱敏日志；403 分支保护降级 `Unverified`） |
| 合并结果、部署来源、环境标识、制品追溯、多 PR 版本对应关系和非代码机器验收规则 | 双方 AD6 前 | 证据不完整的策略保持关闭，继续人工交付 | ✅ 已核定并验证（真实 `merge_commit_sha`、鉴权 `IDeploymentProbe` 未配置默认关闭 `409 POLICY_CONFLICT`、`Files`/`Link`/`Text` 零 Git 机器核验） |

当前状态：AD0–AD6 全部代码、契约与隔离多系统验收已完成并提交于本地功能分支（Alma `agent_colb_req` `de9651615`，CollabPanel `feat/automated-delivery-ad0-ad1` `780801f`），未合并 `main`、未改版本号、未打 tag、未推送。

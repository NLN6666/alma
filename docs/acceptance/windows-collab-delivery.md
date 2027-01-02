# Windows 协作与后台自动交付验收记录

- **基线提交**：`1cf00d33608e69924bd9493a970970425542d82e`
- **工作分支**：`work/p12-p14-win-int`
- **记录时间**：2026-12-30 18:14（本地工作记录）
- **标识**：`WIN-COLLAB-ACCEPT`
- **当前阶段**：本机离线隔离集成验收通过（10 组顶级 **99 PASS / 0 FAIL / 0 SKIP**），**尚未完成**真实业务/实机/跨端端到端放行。
- **环境边界**：全部测试在 Windows 隔离临时目录（独立 `HOME`、`USERPROFILE`、`APPDATA`、`LOCALAPPDATA`、`ALMA_DATA_DIR`、`ALMA_NATIVE_PREFS`）、清空 `ALMA_LIVE_*` 与 `ALMA_BOT_SHOTS`、`GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local` 下运行。`alma-delivery` 为真实子进程，双中心为本机双 `httptest.NewServer` 封装的 `clusterserver.Server` 共享 WAL SQLite 实例（**非**跨主机/全套已安装客户端自动操作）；外部 CollabPanel、Gitea 与 BYOK 模型均为本地 `httptest` 回环桩，**不代表**真实服务、真实付费模型或安装态 Windows 托盘/双实体设备已通过验收。

---

## 一、本轮统一定向验收汇总（可复现命令与样本量）

使用本树分别构建四个 Windows 可执行文件（`desktop-native` 主程序、`desktop-native/cmd/alma-delivery`、`server-go/cmd/alma-server`、`server-go/cmd/alma-center`）后，在隔离环境中以 `-count=1 -timeout 90s` 运行以下 10 组：

| 组 | 包 / 定向筛选 | 顶级 PASS | FAIL | SKIP | 耗时 |
| --- | --- | ---: | ---: | ---: | ---: |
| 1 | `server-go/internal/clusterserver` | 3 | 0 | 0 | 0.262s |
| 2 | `server-go/internal/deliveryevents` | 3 | 0 | 0 | 0.461s |
| 3 | `server-go/internal/deliveryauth` | 3 | 0 | 0 | 0.064s |
| 4 | `server-go/internal/deliveryhost` (`^TestDualProcessRealWorker$`) | 1 | 0 | 0 | 0.226s |
| 5 | `server-go/internal/server` (`^(TestP12\|TestP14\|TestDelivery)`) | 9 | 0 | 0 | 5.427s |
| 6 | `desktop-native/internal/delivery` | 35 | 0 | 0 | 11.116s |
| 7 | `desktop-native/internal/i18n` | 9 | 0 | 0 | 0.115s |
| 8 | `desktop-native/internal/collab` | 23 | 0 | 0 | 1.583s |
| 9 | `desktop-native/internal/api` (`^(TestDelivery\|TestP12\|TestP13\|TestP14\|TestCluster\|TestBot\|TestRoom)`) | 6 | 0 | 0 | 0.157s |
| 10 | `desktop-native/internal/app` (`^(TestAuditDesktop\|TestP12Client\|TestP13Client\|TestP14Production\|TestR2_1)`) | 7 | 0 | 0 | 5.387s |
| **合计** | **10 组** | **99** | **0** | **0** | — |

注：
- `TestP12RealServerSSEUnlockTriggersSingleClaimBeforePoll` 单次实测解锁领取延时 **`25.3911ms`（样本量 n=1，非 P95/分位值）**，仅证明本机回环下早于定时补查单次领取。
- 本轮未运行整包 `sidecar`、`TestFa6EnsureUserPath`、Android 或任何联网测试。

---

## 二、41 项验收矩阵状态（P12 / P13 / P14）

### P12 · 后台自主运行（B01–B23、P12-09a、P12-11a）

| 编号 | 验收要点 | 关联测试 / 证据 | 进程 / 桩区分 | 合成回环结果 | 实机 / 真实业务缺口 |
| --- | --- | --- | --- | --- | --- |
| B01 | 旧 grant 重复迁移不扩权，缺字段默认离开即暂停 | `TestB01AndB10LegacyMigrationAndQuarantine`、`TestModesLeavePolicyRevocationAndRestartPersistence` | 真实包代码 + 临时文件 | 本机回环已验 | 旧版安装目录升级待验 |
| B02 | 关闭抽屉、切聊天、关窗至托盘后台继续 | `TestP12ClientEventsSubscribeBotPriorityAndSecretIsolation`、`TestAuditDesktop_P12SessionBindSubscribeAndNarrowing` | 桌面逻辑 + 回环服务 | 部分已验 | 安装态 Windows 托盘与零窗口运行待验 |
| B03 | 离开策略计数：暂停 0/0、仅继续 1/0、允许接新 1/1 | `TestB02AndB03LeavePoliciesMatrix` | 真实执行器 + 临时库 | 本机回环已验 | 真实桌面切页三策略矩阵联调待验 |
| B04 | 杀进程重启核对旧执行无重复 PR，显式停止不自启 | `TestB04B05B14StopLockSleepAndExplicitPause`、`TestDeliveryColdStartReconcileAndFailClosed`、`TestDeliveryColdStartFailureStopsWorkerAndReleasesLock`（6 子用例） | 真实双进程 + 隔离锁 | 本机回环已验 | 真实强杀与系统登录自启待验 |
| B05 | 锁屏、睡眠、唤醒与授权/代次核验 | `TestDeliveryProductionWiringAuthPowerAndPersistence` | `PowerEvent` 逻辑 | 部分已验 | 真实 Windows 锁屏/睡眠/唤醒待验 |
| B06 | 旧 UI、第二进程、后台并发仅一个写入者 | `TestDualProcessRealWorker`、`TestR2_1LegacyAutoScheduleAndRunnerNeverBypassAssistedApproval` | 真实双进程 + 锁 | 本机回环已验 | 真实旧按钮并发压测待验 |
| B07 | 无界面先 Locked 后仅 SSE 解锁，早于补查单次领取 | `TestP12RealServerSSEUnlockTriggersSingleClaimBeforePoll`（通过服务路由模拟离页并绑定 `renewable_project` 会话、订阅 SSE；n=1，25.3911ms）；`TestIssueProjectSessionTokenGrantAndBlocked404` | 真实 `server` + 真实 `alma-delivery` + 回环 SSE 桩 | 本机回环已验（路由模拟离页） | 尚未验证用户实际离开已安装客户端；真实 CollabPanel 生产 `delivery-session` 与 SSE 联调待验 |
| B08 | 会话过期、撤权、换号停止；仅 SSE 断连可降级 | `TestBrokerAuthFailureAndLeaseExpiryStopStream`、`TestAuditDesktop_P12SessionBindSubscribeAndNarrowing`、`TestRound2_P0_2_ColdStartPreservesExpiredSession` | 真实 `broker` + 桌面状态 + 回环桩 | 本机回环已验 | 真实面板续期/换号与长期运行待验 |
| B09 | 重复、乱序、缺段、无 ID 提示及持久化前后崩溃 | `TestBrokerMultiProjectIndependenceCursorReconnectAndRevoke`、`TestP12RealProcessStdioEventSessionPriorityAndTimedGate` | 真实 `broker` + 真实 worker 进程 | 部分已验 | 生产 `OnEventAck` 拒收崩溃恢复待验 |
| B10 | 两页候选、首项异常、损坏记录与正常项目隔离 | `TestB01AndB10LegacyMigrationAndQuarantine`、`TestP12MultiProjectFairnessAndCorruptIsolation` | 真实执行器 + 临时文件 | 本机回环已验 | 真实多页候选联调待验 |
| B11 | 测试超两个租期续租且 B 项目不阻塞 | `TestB11IndependentLeaseRenewalSerialized`、`TestP0_4StrictDeviceOwnershipAndIndependentLeaseRenewal` | 真实串行器 + 模拟长任务 | 本机回环已验 | 真实长时测试跨双租期实测待验 |
| B12 | 两设备抢同一任务后接管及离线撤权 | `TestB08B09B12B15B16B22B23ResilienceMatrix`、`TestAudit7_PanelGrantVersionRevokeAckLostSubmissionRecoveryAndStrictCI` | 真实执行器 + 模拟远端 | 部分已验 | 两台实体设备并发竞争与接管待验 |
| B13 | 领取/推送/建 PR/送审丢回执重启恢复 | `TestP0_3PersistFailureUnknownC11AndTrustworthyBilling`、`TestAudit7_...` | 真实执行器 + 模拟故障 | 部分已验 | 真实远端丢回执与 Git 核实待验 |
| B14 | 暂停、改派、撤权或换工作根后旧事件失效 | `TestAudit1_DiskGrantDowngradeNarrowingClosesSyncWindow`、`TestP0_2AndP0_4CancelInFlightPreservePauseAndScopeIsolation` | 真实执行器 + 后端收窄 | 本机回环已验 | 真实在途模型返回并发收窄待验 |
| B15 | 模型丢响应保留原预留，跨设备不追加扣费 | `TestAudit3_PerRequestBudgetUnknownAndHardModelCostCap`、`TestBudgetReservationUnknownCostStaysHeld` | 真实账本事务 | 部分已验 | 真实模型计费与跨设备上限待验 |
| B16 | A 连续失败、B 正常、断中心时独立项目继续 | `TestAuditSectionIII_CenterStateCommandAndDependsOnGroup`、`TestP12MultiProjectFairnessAndCorruptIsolation` | 真实执行器 + `center_state` | 本机回环已验 | 真实双项目退避与断中心并发待验 |
| B17 | 换绑定后重放旧 A 成功/失败不误判 B | `TestAudit7_PanelGrantVersionRevokeAckLostSubmissionRecoveryAndStrictCI` | 真实判定器 + 合成载荷 | 部分已验 | 真实 Gitea PR 换绑定重放待验 |
| B18 | 评论零修订、正式驳回无窗口修订、超限停止 | `TestRound2_P1_2_ProvableByteBoundAndTaskFeedbackInPrompt` | 真实判定器 + 合成载荷 | 部分已验 | 真实 Gitea 评审驳回联调待验 |
| B19 | 多 PR、合并后驳回、缺环境/CD 证据不降级 | `TestP1_3GitStageIsolationDoneCycleNonCodeSubmitAndCIClassify` | 真实判定器 + 合成载荷 | 部分已验 | 真实部署证据与多 PR 联调待验 |
| B20 | 非代码附件/链接/说明零 Git，未授权手动零写入 | `TestAudit8_FilesManifestFrozenPreApprovalAndLinkNoteGrantInput` | 真实执行器 + 合成附件 | 部分已验 | 真实附件提交与手动节点待验 |
| B21 | 只合并不提前 Done；同周期 Done 回写只投影一次 | `TestP12PanelRoomVerifierAndCompensationProjectsOnce`（使用**替代目标推进函数**与回环面板桩，未调用真实 `bots.CompleteProjectTask`）；`TestP12RealProcessSameCycleDoneRoomWritebackAndCompensation`、`TestRound2_P1_1_FrozenRoomReceiptAcrossTaskVersionBump` | 真实 worker + 真实 verifier + **替代推进函数** + 回环面板桩 | 部分已验（门禁与补偿状态机） | 真实 `bots.CompleteProjectTask` 跨端回写与完整投影仍待验 |
| B22 | 暂停、接管、全停、撤销与脱敏日志 | `TestDeliveryP12EventsRoomAndBotRoutesWithRealWorker`、`TestDeliveryColdStartFailureStopsWorkerAndReleasesLock` | 真实双进程 | 本机回环已验 | 真实桌面通知合并与锁屏计数待验 |
| B23 | 观察零执行、切换写入者、磁盘满、紧急禁用 | `TestP0_1StrictGrantSingleTaskBudgetAndObserveZeroWrites`、`TestDeliveryColdStartReconcileAndFailClosed` | 真实双进程 + 合成授权 | 部分已验 | 磁盘满注入与紧急回退演练待验 |
| P12-09a | 三档试运行：观察零写入、辅助外发需确认、自主超限停 | `TestP12_09aThreeTierModesAndB07Loopback`、`TestR2_1LegacyAutoScheduleAndRunnerNeverBypassAssistedApproval` | 真实执行器 + MyGo UI 测试 | 本机回环已验 | 真实双项目三档流程实机待验 |
| P12-11a | 离开后回顾：两项完成、单 PR、重复计费去重、撤权隐藏 | `TestP12_11aAwayRecapDedupAndRevokeFilter` | 真实回顾裁剪 + 合成数据 | 本机回环已验 | 真实离开后返回 UI 直达与费用核对待验 |

### P13 · 中心集群与统一身份（CEN01–07）

| 编号 | 验收要点 | 关联测试 / 证据 | 进程 / 桩区分 | 合成回环结果 | 实机 / 真实业务缺口 |
| --- | --- | --- | --- | --- | --- |
| CEN01 | 仅本地零注册、登录兑换、退出后本地可用 | `TestP13ClientToRealDualGatewayCenterCEN01ToCEN07`、`TestTwoCenterInstancesShareTransactionalStateAndFailover` | 真实双中心 + MyGo 客户端 + 回环 `whoami` 桩 | 本机回环已验 | 真实 CollabPanel `whoami` 登录/退出待验 |
| CEN02 | 重名冲突、Gitea 绑定校验、单设备撤销不影响他机 | `TestTwoCenterInstancesShareTransactionalStateAndFailover`、`TestClientGiteaAccountAnd401Close` | 真实中心 + 模拟 Gitea | 部分已验 | 真实 Gitea 身份证明与双实例同名冲突待验 |
| CEN03 | 受限设备发现、指定设备邀请、拒/撤/接/重复 | `TestLegacySchemaMigrationScopedDiscoveryAndReceiverReceipts`、`TestP13CenterDiscoverabilityDiscoverReceiptsAndPagination` | 真实中心 SQLite + 客户端契约 | 本机回环已验 | 跨组织/项目权威可见范围待接入 |
| CEN04 | 手机/电脑双端在线、15s 心跳、45s 离线 | `TestTwoCenterInstancesShareTransactionalStateAndFailover`（模拟时钟） | 真实中心 + 模拟时钟 | 本机回环已验 | 真实手机+电脑双实体设备待验 |
| CEN05 | 群主关机、停一接入实例仍持久投递与切换 | `TestTwoCenterInstancesShareTransactionalStateAndFailover`、`TestP13ClientToRealDualGatewayCenterCEN01ToCEN07` | 单机双独立中心共享 WAL SQLite | 本机回环已验 | 多主机故障切换待验 |
| CEN06 | 离线补收、撤回、移除再入群权限起点、接收端回执 | `TestAuditDesktop_P13AccountSwitchPrivacyRevokePurgePaginationAndNoSelfAck`、`TestLegacySchemaMigrationScopedDiscoveryAndReceiverReceipts` | 真实中心 + MyGo UI 测试 | 本机回环已验 | 真实客户端多设备长期重建待验 |
| CEN07 | 中心断连不虚报送达，群依赖动作暂停，本地可用 | `TestAuditSectionIII_CenterStateCommandAndDependsOnGroup`、`TestP14ProductionRoutes...`（断连 `503` 无本地回退） | 真实中心 + 后端/worker | 本机回环已验 | 真实公网断连与长时恢复待验 |

### P14 · 项目分身、群组与学习（GRP01–09）

| 编号 | 验收要点 | 关联测试 / 证据 | 进程 / 桩区分 | 合成回环结果 | 实机 / 真实业务缺口 |
| --- | --- | --- | --- | --- | --- |
| GRP01 | 主 Bot 与项目分身隔离，普通群无项目权限 | `TestP14BotsAndRealSummaryEndToEnd`、`TestP14BotsRegistryAndStrictSummaryContract`、`TestP14ProductionMainBotRegistryRealSummaryAndMyGoUI` | 真实 `bots.Registry` + 真实中心 + MyGo UI | 本机回环已验 | 真实多群多项目在线隔离待验 |
| GRP02 | 五层唤醒检查、防环、禁用发言不影响观察 | `TestP14ProductionClientAndMyGoUI_GRP01ToGRP09`、`TestP14ProductionRoutes...` | 真实持久化策略 + MyGo UI | 本机回环已验 | 真实多 Bot 并发对话防环待验 |
| GRP03 | BYOK 与个人订阅归属校验，无隐式降级 | `TestP14BotsAndRealSummaryEndToEnd`（拒绝未知字段、不支持供应商 `503`、密钥从进程与子进程环境剔除） | 真实服务端 + 回环 BYOK 桩 | 本机回环已验（回环 BYOK） | 真实外部供应商认证与计费协议待接入 |
| GRP04 | 共享摘要单持有，真实摘要送回原群，未知结果不二次付费 | `TestTwoCenterInstancesSummaryLeaseContentionAndUnknownHold`、`TestP14BotsAndRealSummaryEndToEnd`（剥离撤回消息、模型调 1 次、重复 `operationId` 不重调、缺 `usageMicroUsd` 冻结、异主体/撤源拒重放） | 单机双中心 + 真实 `bots.Registry` + 回环模型桩 | 本机回环已验 | 真实跨设备付费摘要实测待验 |
| GRP05 | 来源撤回联动摘要/候选/检索/技能，不误删正式任务 | `TestP14ProductionRoutesSummaryBudgetDispatchDualApprovalAndRevoke`、`TestP14BotsAndRealSummaryEndToEnd`（仅覆盖本机撤回、重放防护与保留正式任务记录） | 真实 SQLite 持久化 + 回环 | 部分已验（本机撤回与重放防护） | 真实中心撤回跨端传播与检索索引阻断未验 |
| GRP06 | 群草稿预览哈希、确认正式派发、未知先 GET 重读 | `TestP14ProductionRoutes...`（已覆盖必填 `key`/`centerToken`/`panelSessionToken`、残缺回执返 `409 pending_verify`、未知态先 GET `?draftId=` 重读） | 真实服务端 + 回环面板桩 | 部分已验（基础字段与拒绝用例） | 完整扩展字段端到端与真实 CollabPanel 任务创建/查回契约待验 |
| GRP07 | 数据成员交付文件无需 PR，评测分身交付 PR，区分 InReview 与 Done 后交接 | `TestP12PanelRoomVerifierAndCompensationProjectsOnce`（仅门禁，使用替代推进函数） | 真实 verifier + 回环面板桩 | 部分已验 | 真实跨成员文件交付/评测 PR/审核全链路待验 |
| GRP08 | P8 独立验证 + 双人批准才提升，缺权威端拒 | `TestP14ProductionRoutes...`、`TestP14ServerGoStatePolicyDispatchAndP8VerifierFailClosed` | 真实服务端门禁 + 替代验证器 | 部分已验 | 真实面板角色签发与权威独立验证源待验 |
| GRP09 | 跨工具路径一致、写超时不重发、关闭 Advisor 仍运行 | `TestP12ClientEventsSubscribeBotPriorityAndSecretIsolation`、`TestP14ProductionClientAndMyGoUI_GRP01ToGRP09`（仅测主 Bot 优先级路由与主体隔离） | 真实服务端 + MyGo UI | 部分已验（主体隔离与部分路由） | 全工具路径一致性、写超时压测与关闭 Advisor 端到端未验 |

---

## 三、P12 建议量化指标执行状态

以下量化指标本轮**均未执行**，不得计为通过：

| 指标 | 执行状态 |
| --- | --- |
| 双项目各 100 事件并发吞吐与顺序 | **未执行（待验）** |
| 20 次强杀重启恢复与零重复副作用 | **未执行（待验）** |
| 30 分钟静默后台运行 | **未执行（待验）** |
| 8 小时连续稳定性 | **未执行（待验）** |
| SSE 解锁领取延时 P95（多样本） | **未执行**（仅单次样本 `n=1`：`25.3911ms`，非 P95） |

---

## 四、本地受信 Bot 绑定与 BYOK 限制说明

- **受信 Bot 绑定清单（无 HTTP 自助绑定接口）**：
  - 设置环境变量 `ALMA_P14_BOT_BINDINGS_FILE` 指向只读本机 JSON 清单（未设置时不自动绑定任何 Bot，`/api/room-avatar/bots` 与 `/api/room-avatar/summary` fail-closed 返回 `403 missing_server_binding`）。
  - 格式（合成标识示例）：
    ```json
    {
      "bindings": [
        {
          "instanceId": "inst-1",
          "userId": "u-1",
          "projectId": "proj-1",
          "botId": "bot-owned",
          "boundBy": "host-owner"
        }
      ]
    }
    ```
  - 生产启动在单 SQLite 事务内先将既有 `p14_bot_bindings` 置 `revoked=1`，再按当前清单逐条激活/写入；移除条目或清单异常重启后均保持撤销，不会复活旧值。客户端可写的 `BotProfile.Routing` 不会被用于提权。
- **BYOK 摘要限制**：
  - 仅在服务端明确配置 `ALMA_BYOK_ENABLED=1`、`ALMA_BYOK_PROVIDER=byok_http`、`ALMA_BYOK_MODEL_ENDPOINT`（仅限 `https` 或 loopback `http`）、`ALMA_BYOK_MODEL_NAME` 及正数硬上限 `ALMA_BYOK_MAX_COST_MICRO_USD` 时可用；其余/外部未适配供应商一律 `503` 关闭。
  - `ALMA_BYOK_MODEL_API_KEY` 在 `cmd/alma-server` 传给 Node 的 env 副本与 `deliveryhost` 子进程环境中被剔除，并在 Go 进程读取到内存后立即 `os.Unsetenv`。

---

## 五、待对端确认的外部契约与环境

以下能力在缺少真实外部服务前保持未实测/fail-closed，不得将未知接口写成不支持：

1. **CollabPanel `delivery-session` 签发与续期接口**：确认项目级可续期会话（`renewable_project`）的实际路径、错误码（含 404/403）与过期语义。
2. **中心 `whoami` 身份兑换**：确认真实 `GET /api/auth/whoami` 的返回字段（实例 ID、用户 ID、设备/组织范围与失效错误码）。
3. **任务状态查询与正式派发回执**：确认 `GET /api/projects/<projectId>/tasks/<taskId>`（`status`、`cycle`、`version`、`executionId`、`receipt`）及 `POST/GET /api/projects/<projectId>/tasks`（`formalTaskId`、`receipt`、`projectId`、`draftId`、`idempotencyKey`）的权威字段。
4. **Gitea 身份与评审事件**：确认真实 Gitea OAuth/账号绑定证明、PR 槽位 `head` 匹配及正式驳回事件格式。
5. **P8 权威审批与独立验证源**：确认项目审核人/属主角色核验及独立验证证据签发接口。
6. **真实环境验收**：安装态 Windows 托盘/零窗口/锁屏/睡眠/登录自启、双实体设备并发竞争接管、多主机中心切换及真实外部 BYOK 计费核对。

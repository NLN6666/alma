# 已完成事项

2026-12-26 17:45 · AD-DOC 完成 [Agent-Colb-REQ.md](Agent-Colb-REQ.md)。核对 18 条需求、14 组跨仓库操作、7 个阶段的 23 项任务、11 个验收场景、表格及链接。仅交付文档，未运行业务联调。

2026-12-26 18:49 · AD0–AD1 完成本地实现与隔离联调（`EXECUTION_DISABLED`，`modelCalls=0`，未合并/未发布/未推送）。完成 ADR-009、双仓逐字节一致的 8 用例 v1 共享契约（SHA-256 `2D741D21B856C075A3347FF2677E0ADA3C89D6BA00B291F87B67B0A0B8251F99`）、CollabPanel C01 策略/影响预览/模板预设/授权绑定撤权与任务抽屉 UI、Alma MyGo ADE 本机分身预授权与数据接收方预览、以及真实 PostgreSQL 18.6 + `gitea-collab:dev-1cfcd00880`（`29.0.0+dev-528-g1cfcd00880`）+ CollabPanel HTTPS + Alma Go 端到端验证。AD2–AD6 待实施。

2026-12-26 · AD2–AD4（MVP）完成本地实现与隔离三系统联调（CollabPanel `a967be5`、Alma `dcd31e812`，本地功能分支，未合并/未发版/未推送）。三系统 MVP E2E 退出码 0（`8.91s`，`CI webhook executions: 1 [{"sha":"b736dae9","result":"success"}]`，`modelCalls=1` 回环零费用，`prs=1`），覆盖丢回执恢复、V07、AD4-03 红转绿锁存与 `head_changed_during_review`、关闭与人工接管。

2026-12-26 · AD5–AD6 完成本地实现与全量隔离多系统验收（仅本地功能分支 `feat/automated-delivery-ad0-ad1` 与 `agent_colb_req`，未合并 `main`、未改版本号、未打 tag、未推送，零付费模型调用）。16 用例共享契约 `ad6-v1`（SHA-256 `7B11A96C409EFD4994F00203372633D0310E412E3A0B244B210928DE3DC26E8A`），CollabPanel 全部构建/架构/契约/M0.5/前端/PG 18.6 门禁及 Alma `TestCollab*`（`3.193s`）/WASM/server/Vitest（11/11）全部通过，`TestCollabAvatarLiveAd5Ad6EndToEnd` 通过（`15.59s`，`modelCalls=2`），覆盖 `V04`–`V11`、`R17`、`AD6-04`。生产未配置 `Deployment:ApiUrl`/`Deployment:Projects` 时 `Deployed` 保持默认关闭（`409 POLICY_CONFLICT`）。

2026-12-26 22:01 · PR1-2：修复合成隔离和过滤后限额；项目上下文唤醒、授权任务资料、撤权取消与操作落盘门禁。Go 定向、MyGo 交互、Vitest 89 项和 WASM 构建通过；未运行真实远端交付。

2026-12-26 22:18 · SLEEP-LINEAGE：Node 与 Go 合成时原子保存全部输入的血缘，拒绝过期合成；用按节点去重的递归查询穿过归档和长链。Vitest 6 文件 92 项和 Go memories/taskgraph 定向测试通过。

2026-12-27 15:25 · DEV-3127：整合 main 2ab47c108 与 dev a07fc1b79，保留 dev 独有的 95 个新增文件。Vitest 127 项、Go 服务端定向测试通过；桌面定向测试初跑仅按钮分类失败，修正后单项通过。未签名 Windows x64 0.4.3127 安装包通过 almapack 校验和 7-Zip 完整性测试。

2026-12-27 15:35 · P9-DEV：原生协作、Gitea 评审、TLS 修复及项目分身原生会话调度已整合。18 项 P9、项目分身、协作客户端、Go 路由契约、62 项 Vitest 及 WASM 构建通过。未重跑跨服务实机演练；全仓 tsc 仍有 386 项既有诊断。

2026-12-27 16:02 · P9-GT：Windows x64 安装包内置官方 gt 2.3.0，核验 SHA-256 和许可；空 PATH、空配置下身份查询由缺少程序变为未登录。54 项 Vitest、Go 打包与协作定向检查、两条 OAuth 404 测试、安装包解压及发布清单校验通过。

2026-12-28 00:23 · P10：关联对话有原生节点读取、定位和按操作授权的开工、评论、清单及提交。已调整登录、工作台、项目各标签及抽屉、模板、批次、管理和设置；补入账号审计、课程分组导入、模板同步、批量改期、时间轴拖动与知识库发布。用隔离 PostgreSQL / Kestrel 验证真实 CLI、两轮交付、两组项目、拖动确认和附件发布；检查 29 个 MyGo 渲染状态。未运行真实模型或打包发布。

2026-12-28 09:42 · P10-WS：历史对话按持久关联读取节点与可见附件，侧栏可单独禁用；原生项目设置支持 AI 安全授权与旧版兼容。Alma CLI 支持本人可见公开项目的代办，界面显示服务端「Agent代」标记。Windows 定向验证：MyGo/客户端 17 项、Go 主机 5 项、Vitest 13 项通过；未执行真实 Kestrel 双账号及 POSIX 路径用例。

2026-12-28 09:59 · P11-ROOM：原生任务讨论接入单 Bot、房间多人审批与目标映射，ADE 可单独授权执行角色。自建中继独立通道接收加密邀请及结果通知，以项目端记录复核。16 项定向测试、MyGo 审批画面与 WASM 应用包编译通过，未做真实部署联调。

2026-12-28 10:46 · P11-OWNER：Room 映射任务持久保留给 ADE，阻止私人派发、普通改写和迟到回执。核实 CollabPanel Done 后回写，按后继归属解锁。Room 路由及 SQLite 5 项、原生与 API 8 项、Go 迁移 3 项通过；Node SQLite 迁移片段重复执行保留旧任务。未联调线上实例。

2026-12-28 10:47 · P11-OWNER：删除任务与清理后继依赖合为同一事务。触及项目后继则整体回滚；Room 删除保护、正常依赖清理和双目标派发测试通过。

2026-12-28 10:58 · ADE-FORM：项目分身页改为限宽双栏与窄窗单栏，资料和操作用复选框，期限和修订用分段选项，确认页按字段显示。四项 MyGo 定向测试和 Windows 原生构建通过。
2026-12-28 11:11 · SWARM-FORM：collab_swarm_view.go 改为成员勾选、讨论编辑双栏，窄窗上下排列。按协作端 UTF-16 长度限制摘录，分开显示讨论记录和本机分身。collab_swarm_test.go 新增原生点击、邀请响应丢失后核实与取消测试。8 项定向测试和 Windows 构建通过，已查看深色宽屏与浅色窄屏渲染。未向真实项目发邀请或调用外部模型。

# 重要发现

2026-12-26 17:45 · AD-DOC 对照 Alma `61c7c7f56` 与 CollabPanel `6fff4ce`，确认正式 PR 同步依赖当前提交，现有审核摘要未覆盖 head 与 CI，MCP 每次写入另生成命令键。[契约草案](Agent-Colb-REQ.md#contract)提出送审前绑定、冻结证据和稳定操作 ID，均待实现。

2026-12-26 18:49 · AD0–AD1 实测发现：
- Gitea `29.0.0+dev-528-g1cfcd00880` 的 `/branch_protections/{branch}` 仅允许管理员令牌访问（管理员 200 / 协作者 403），CollabPanel 已按 `Unverified` 降级并在 `Merged` 策略下强制指定处理人且暂停自动操作。
- CollabPanel `ContractCases.cs:71` 要求所有 `Commands.All` 命令（`IPlatformRoleCommand` 除外）均使用 `AuditPolicy.BusinessWrite`；`DeliveryPolicyView` 与 `OperationResultView` 在 MCP 出口必须改用 `WireJson.Options` 才能保留 64 位整数十进制字符串。
- 真实 PostgreSQL 验证中修复了三处实现问题：`PgAutomatedDelivery.cs` 可空参数误用 `AddWithValue(Param(...))` 导致 `InvalidCastException`、`ProjectService.cs` 未将 `BindExecutionGrant`/`RevokeExecutionGrant` 列入 `ProjectView` 前置分支、`ProjectEndpoints.cs` 的 `OperationResult` 路由已兼容 `type` 与 `operationType` 查询参数。
- 授权校验 `actions_exceed_grant` 正确阻断了未覆盖策略全部 `allowedActions` 的分身授权绑定。

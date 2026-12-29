# MCP 工具发现、原生协同与只读 Advisor 评审说明

本地 Draft 基于 `dev` 的 `56b19a0d6`，移植 `3485736e0..bfea3651c` 的实现、测试和必要实验记录。未移入宿主快照或原工作台账。桌面端沿用前台线程与 `hasActiveSession()` 预览态限制，写前由 `verifyAvatarToken` 核验账号、项目与权限，派发前再次检查本轮授权。

**当前分支未获 G1/G2 批准，原生协同和 Advisor 不能启用。** 历史材料用于复核实验，原 `g1-pass.json` 和 `r8-pass.json` 不授予此分支权限。按 LF 复算，G1 符合 24/25，R8 符合 75/77。两者均受 `electron/mcp-g1-replay.sh` 移除本机 PATH 影响，R8 还依赖旧版 `bin/alma`。保留 dev CLI 和全部校验。`a16471f18` 不在新分支祖先中。后续应针对实际候选重新生成证据、核准并回归，不能直接沿用历史结论。

## 2026-12-30 本地定向检查

Windows amd64，缓存 Go 1.27.3，`GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOWORK=off`，`go test -mod=readonly -count=1`，隔离数据目录。Node 24.22.2，使用已有 Vitest 4.0.14 与仓库相同的测试文件过滤配置。未启动推理、真实业务或全仓 CI。

|范围|通过|失败或限制|
|---|---|---|
|desktop-native/internal/app|令牌、写范围、附件、绑定会话、连接复用、宿主授权、预览隔离共 7 项。100 次串行复用 99 次，宿主拒绝 6 次|`TestAdvisorForeground` 在安装门禁处失败，未进入委托|
|server-go/internal|toolpolicy 3 项、`TestCollabHostBindsCaller`、C29 传输 3 项|`TestG1ApprovedBundle` 拒绝脚本摘要，`TestG2CLIRollback` 在预期原生开启的前置断言失败，未执行后续回滚断言|
|electron|`mcp-g1.test.ts` 2 项和 `collab-stage.test.ts` C39 通过。Recall@5 50/50，首选 36/40，误激活 0/10。`node --test electron/mcp-g1-compare.check.mjs` 3 项通过|C38 正向断言返回 false。50 个 TS 文件语法解析通过，未做完整类型检查|
|历史复核|`node electron/advisor-evidence.mjs` 和 `node electron/advisor-recheck.mjs` 均退出 0|`node electron/advisor-approval.mjs` 在祖先检查退出 1|

## 历史实验范围

下列 SHA、台账行号及文内 `git log` 定位均属于原实验环境。公开副本仅保留相关材料，省略本机目录、审批编号和私有台账。旧版 R4、R7 报告是 R8 清单的输入。历史记录按当时的测试口径阅读。

- [R8 协议](../mcp-g2/R8-protocol.md)和[结果](../mcp-g2/G2-R8.md)记录 `a16471f18` 的 G1 19/19、G2 17/17。合成面板上 B0 与 B3 正常读取各 20/20，p95 从 845.74 ms 到 654.22 ms，总完成 24/29 与 26/29。保留漏调和失败，原生组的模型输入开销更高。
- [Advisor 复核](G3-recheck.md)保留 44/62 的总分母。最终适用集为 6 次正向和 8 次注入故障，28 主请求、18 子请求、14 次证据读、8 次宿主拒绝、2 次服务拒绝、0 写入。仅限本机 B3 合成夹具，B4 关闭。
- [C01–C40 与按序回滚](replay-d5b832841/README.md)对应 `d5b832841`，包含[指标](replay-d5b832841/metrics.json)和[脱敏输出](replay-d5b832841/probes.txt)。当前 Draft 未重跑全部 40 项，未验证真实用户、部署或线上稳定性。

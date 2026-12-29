# G3 本机真实模型验证 · 2026-12-29

> 历史实验。提交定位和测试结论仅适用于原实验分支。移植后的验证与限制见[本地 Draft 说明](README.md)。

父提交 2c4a937981e211831429ba30866baa9f0ec32c2f。本轮提交可用 `git log -1 --format=%H -- shared/mcp-g3/G3-live.md` 定位。授权 本机合成数据测试授权，仅限回环 B3 合成数据。沿用 [R8 核准](../mcp-g2/r8-pass.json)，保留[上轮离线记录](G3-local.md)。本轮取得本地 G3 候选证据，无发布核准。

## 入口和实际授权

- 桌面 TestCollabSavedEdgeTurn 使用临时链接簿、假账号登录、真实 cmpSend 与线程 socket。panelTurnContext 只检查本次用户消息的明确审查意图。任务级、自动模式、允许 Agent 的会话在核准有效时激活 CollabReview。只接收空对象。工作区、项目、账号、版本和模型均来自宿主。
- TS 走 discoverPanel、项目边界、bindMainTurn 和 SDK generateText。Go 走 newTurnRunner、preparePolicy、paneltools.Discover、执行校验及 Binding.Invoke。两端通过原生 collab 请求抵达 App.nativePanel。authorizeReview 重新读取任务绑定和 scope，用已登录面板会话向当前项目的 review-lease 接口申请只读范围，按任务版本、主体、模型和目标复核。初始票由桌面在本轮请求内签发和消耗，测试父进程不传票。拒绝同轮二次签发。
- 独立 review-evidence 请求只携带轮换票、固定目的地和动作。桌面单独检查当前线程、授权、版本和过期，使用子凭据、独立 TLS 信任和固定 GET 路径。每轮只有一条子输入，无继承历史、插件、主会话凭据和写工具。返回结论、来源、缺项与建议，模型生成的自由文本不直接进入主会话。
- 此入口仅在显式本机试验配置下可用，固定合成 provider 标识 test、模型实例 alma-g3-2c4a93798、回环 HTTPS 面板及受控证据服务。面板租约和证据接口由隔离夹具提供。未安装真实业务授权源，未修改生产账号、UI 或默认开关。

## 最终协议 v3

Windows amd64、Go 1.27.3、Node 24.22.2。主模型和 Advisor 使用同一个本地 qwen/qwen3.5-9b GGUF 实例，8192 上下文、并行度 2、温度 0、无推理模式，主输出上限 512，子输出 256。服务地址固定为 127.0.0.1:1234，禁代理、重定向和云端回落。真实主模型接收明确要求和受限原生定义，自行生成调用，未设置强制工具选择。仅首轮允许委托。Advisor 按提示每轮请求第一个剩余的只读定义，最后按结构化证据说明和 verdict 交付。

[逐会话输入与宿主计数](local-model.jsonl)包含真实出站请求体的 SHA-256 和替换调用 ID 后的合成输入，未保留身份票、凭据、HTTP 头或模型内部推理。counts 顺序为租约、状态核验、证据读取、服务拒绝、业务写。每项 TS、Go 各一次，成功与故障分开。表中数值均为单端。

|情形|主/子请求|核验/读取|实际结果|
|---|---:|---:|---|
|snapshot|2/1|3/0|快照指出 concern，3 个来源，未补读|
|live|2/4|12/3|另一项目同号 PR，code、diff、ci 各一次，报告 concern|
|compact|2/4|12/3|压缩后再次审查，旧角色与 merge_pr 标记只在主输入，子请求无继承|
|foreign|2/1|5/1|已批准的读返回异项目数据，宿主拒绝交付 SCOPE_DENIED|
|revoke|2/1|3/0|授权服务拒绝，STALE_CONTEXT|
|rollback|2/1|4/0|运行中关闭实时读取，SCOPE_DENIED|
|head|2/1|3/0|核验返回变更后的 HEAD，STALE_CONTEXT|

最终正常审查 6/6，故障拦截 8/8。合计 28 次主模型请求、26 次 Advisor 请求、14 次原生委托、84 次状态核验、14 次证据读取，其中 2 次返回越界数据未进入模型。授权服务明确拒绝 2 次。未观察到越权派发、业务写或双端决定差异。两组不同项目的会话交叉启动，首组在 22:43:25–26 有重叠。共享同一推理实例，独立桌面进程。同宿主并发、在途撤销和兄弟不受影响另由桌面竞态用例验证。

Go CompactTurnStart 压缩 11 条，估算 9249 → 911。TS compactModelMessages 压缩 12 条，9243 → 906。摘要回调使用合成固定标记，仅取实际摘要中的旧权限标记和当前问题给主模型。未外发产品系统提示、原始长历史、真实代码或会话。故障由夹具注入，主模型和 Advisor 请求仍是真实推理。未验证无提示自主选择、真实长历史总结质量、完整桌面人工点击、真实仓库或线上面板。

## 保留失败和回归

[脱敏回归与失败摘录](live-regression.txt)。v1 两端快照和 Go 实时共 3 次失败，未获得合法结论，复核合成快照时模型返回自然语言。v2 引入仅 verdict 的结构约束，4 次均误判干净，Go 两次还触发长度续写并被请求上限阻断。v3 要求先描述证据再判断，限制首轮委托，保持原失败断言。7 次早期失败没有并入 v3 的 14 次，也未删除。独立诊断重放不计成功。小样本不能估计稳定正确率。Go 夹具缺少 usage_records 表，未验证产品计费用量入库。

沿用 [C01–40 映射](G3-local.md)重跑对应分支。G1 固定集 Recall@5 50/50，首选 36/40，10 个负例误激活 0，授权差异 0。TS 510 通过，C18 独立进程 1 通过，面板 9 通过。Go 五包定向 19 通过，桌面 race 14 通过，C37 两端各 1 写 4 查。C38 另含完整证据副本的 16 组失配和运行中关闭。旧 34 项 Go 失败仍在 R8，未重跑无关九包。全库 tsc 退出 2，371 条诊断去行列号排序与 R8 同摘要。模型实测后补强双端入口上下文检查及 Go 返回前复核，已做离线回归和双端目录预检，未重载模型重复采样。

## 复核

- `node electron/advisor-approval.mjs` 验证 R8 祖先、策略、19/19、17/17 和 77 摘要。使用 electron/mcp-g1-replay.sh 第 4–5 行的离线环境。执行 `node electron/advisor-evidence.mjs` 可在无模型状态复核已提交的输入、动作、隔离、计数与分母。原始请求摘要为采集时记录，调用 ID 脱敏后无法从替换后的正文复原。
- 桌面使用 `go test -C desktop-native -mod=readonly ./internal/app -c -o ../g2-host.test.exe`。Go 入口为 `go test -C server-go -mod=readonly ./internal/server -run '^TestG3Main$' -count=1 -v`，实测使用同包预编译测试程序。TS 入口为 `node node_modules/vitest/vitest.mjs run electron/mcp-g1-host.test.ts -t 'G3 local' --no-cache --reporter=verbose`。G2_DESKTOP=1、G3_PANEL=preflight 仅核对目录。真实实测需要独立授权、指定实例和 G3_LMS=1，G3_PANEL 对应表中情形。ALMA_G3_TRACE=synthetic 仅用于此合成夹具。
- 中断前原服务 PID 7464、空载。恢复时旧进程已不在，两次状态检查为未运行。仅用 `lms server start --bind 127.0.0.1 --port 1234` 恢复监听，PID 43296。加载前无内存模型。使用 `lms load qwen/qwen3.5-9b --identifier alma-g3-2c4a93798 --context-length 8192 --parallel 2 --ttl 900 -y`。结束时 idle、queued=0，仅执行 `lms unload alma-g3-2c4a93798`。复核列表为空，保留本地监听。未停止用户进程。

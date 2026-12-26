# 变更日志

本文件记录**已发布版本**与**已合入但未发版**的变更。版本规则与发版判据见
[07 - SDK 接口](<docs/01 - 设计文档/框架设计/07 - SDK 接口.md>) 7.4 与 7.4.1。

格式：`## [版本] - 日期`，小节用「新增 / 变更 / 修复 / 破坏性变更」。
**破坏性变更单独成节并置顶**——v0 期间公开面允许改，但必须让下游一眼看到。

---

## [未发布]

### 变更

- **T29 会话权限**：标准权限组件在新会话首次写入时保存档位 ID。改默认不再影响已有会话；普通分支继承原选择，换定义分支重新选择。旧头缺值或模板已删时，受控操作逐次确认，命令沙箱只读，不迁移旧记录。排队、后台唤醒也在工具执行前核实权限。切档提交前只能收紧。`committed` 只表示档位 ID 已保存，不保证模板可用，详见[协议 10.2.2](<docs/01 - 设计文档/06 - 应用协议契约.md>)。Go 新增 `std.PermModes.ModeView`；协议字段及 Web 接口不变。

### 新增

- `@tenon/client` 新增回执保护登记：`wsTransport(url, { rewindCommands })`、`wailsTransport(runtime, names, { rewindCommands })`、`autoTransport(loc, { rewindCommands })` 及 `createClient({ rewindCommands })`。登记的扩展命令复用原生 `session.rewind` 的回执分类和连接换代保护：已发出后断线、关闭、Wails 换运行时，应答同时带 `result` 与 `error`，或成功结果未通过应用校验时，返回不可重试的 `conflict / rewind_unknown`。未登记命令行为不变，Tenon 不内置产品命令名。

### 修复

- **T12 运行时重建**：`RuntimeManager` 关旧库前通过 `App.BeginRebuild` 停用旧订阅，支持重连通知的连接不再因正常换代误报 `session.lagged`。重建和回落都失败时提示重连或重启。会话加载新增 `conflict` 原因 `runtime_rebuilding`、`runtime_unavailable`，请同步更新 Web SDK；真实积压和回退回执处理不变。
- **T46 权限模板刷新**：工具授权按自定义模板和基档的实际内容核对。即使文件长度和修改时间未变，已收紧的规则也会在本轮生效。读取或解析失败、授权期间检测到模板换代时，拒绝本次执行，不沿用旧的允许结论。
- `@tenon/client` 的 WebSocket 传输对原生 `session.rewind` 和已登记命令按字段是否存在判断回执：成功帧出现 `error` 字段（即使值为 `false`、`0`、`null` 或 `""`），或失败帧出现 `result` 字段，均返回 `conflict / rewind_unknown`。关联到受保护请求 ID 的帧混入 `event` 时，先于事件派发立即拒绝为结果未知，混入的事件不派发，不重发；独立的事件帧、确定的成功、明确的拒绝和普通命令不变。

### 破坏性变更

- 不兼容 `v0.8.0` 回退留下的错误末条。`v0.8.0` 截断到非空位置时未更新 `Header.LastEntryID`，库中会话头仍指向已截掉的条目；新版修正了回退本身，但不在打开时纠正已保存的旧值，也不放宽一致性校验。这类会话在下一次写入前 `session.followups` 返回空，历史读取、续聊和再次回退不受影响；续聊一轮后末条自动更正。框架不提供迁移，产品如需批量清理自行处理。
- 默认提示不再将所有会话设为编程助手；编程产品可显式选择 `prompt.Coding`。定义中的角色不再依赖提示词组件。模型中间件可收窄工具、追加内容，但不能改写已渲染的系统与消息前缀，也不能扩展工具。
- `wire.CursorRef` 和 `wire.SubscribeArgs` 新增可选的 `SubscriptionID`；Go 位置字段字面量须改成具名字段。协议客户端与服务端建议取自同一提交。
- 需要原子更新的回退、挂起、恢复及目录变更须提供相应事务能力；自定义装配按目录生成提示时还须提供 `SystemForWorkdir`。详见[存储与装配要求](<docs/02 - 开发管理/21 - 可演化智能体运行时实施方案.md>)。
- 同步 SDK 在会话挂起、投递未接受或开轮被拒时报告 `tenon.ErrDenied`，不再返回空成功或等恢复后执行。异步宿主信箱仍按原规则保留信件。
- `Host.Close()` 终止宿主并等待执行者和后台派发收尾，不能用它暂停派发后再创建会话。需要继续运行时新建宿主；手动派发测试应在存储认领处隔离后台工作。
- 存储实现须区分普通空预览与截断：仅普通更新时空串表示不变；`Checkpoint.TruncateFrom != nil` 时写入重算的 `Preview`，即使为空。截到零后加载与列表都不能保留旧预览。

### 修复

- 拒绝的空闲写入不再混入后续操作。回退、回信资格与事件一起提交；无法核实回退结果时返回 `wire.ConflictRewindUnknown`（`rewind_unknown`），刷新核对，不自动再发。
- `appapi.AsError` 在回退结果未知时优先保留 `conflict / rewind_unknown`，即使事务错误已归类为忙、租约冲突或关闭。扩展命令须在补偿前优先判断 `errors.Is(err, host.ErrRewindUnknown)`，不能因同时匹配拒绝原因而自动撤销文件改动。
- `@tenon/client` 在原生 `session.rewind` 发出后断线、关闭、切换 Wails 运行时或收到无法确认结果的应答时，返回不可重试的 `conflict / rewind_unknown`。明确的 `stale` 拒绝与合法的 `{to: 0}` 不变。产品扩展命令仍由应用判断。
- 新宿主拿到租约后重读再激活。区分新建与恢复，分叉按请求身份复用已完成的目标；初始化失败不当作重名。发送取消、空回复及关闭等待按各自请求处理。
- 按实际渲染内容校验并记录请求。修复部分压缩后的负载漏算、连续摘要丢失、过期摘要覆盖、同 ID 重建漏触发及已知超限时的重复调用。
- Web 区分快照版本和已应用事件游标，重连时不跳过尚未回放的事件，回退后忽略迟到的旧分页。
- `@tenon/client` 正确同步全量会话列表事件中的 `agent`，旧端增量事件仍保留已有标识。WebSocket 建连中关闭会取消等待和重连，不再被迟到的打开事件重新激活。
- 旧库附件未复制完时保留原库供下次启动重试；主库、WAL、SHM 改名失败时尽力恢复，不覆盖已有备份。
- 核实回退结果时兼容整数与 JSON 表示，核对会话、事件序列和保留尾；订阅不再把损坏的回退目标解释为截断至零。
- `plugins.set` 按读取时的规则合并当前文件中的同名插件项，删除的配置不再被后面的旧项覆盖。
- `session.steer` 确认空闲时可返回 `invalid` + `details.reason = "no_active_turn"`。新客户端不再因笼统拒绝、旧端缺少原因或重试失败而把插话改成普通发送。迟到的待处理列表不再覆盖期间收到的新交互、已解决事件或会话树快照。
- 中断后取消或拒绝恢复不再把旧模型请求带进下轮。模型重试再压缩时丢弃旧流片段、延续尝试序号；重开时补齐步骤和条目标识。
- `History` 恢复读取压缩前的完整有效记录。普通 `Send` 不再为取最后回复解码全部上下文；回退重做、同名会话重建、切换模型后不复用过期追问。
- 内存库按索引读取日志区间、更新执行记录；已消费的信件保留去重键，不再保留整封正文。此项不改变外部持久化实现或有效会话日志。
- `examples/web-server` 打印协议连接地址和同源 Origin，不再引导用户打开不存在的工作台。Go SDK 和协议服务无需构建网页。
- 更新 `golang.org/x/net` 至 `v0.65.0`，并同步 `x/sys v0.51.0`、`x/text v0.45.0`。
- Web 开发依赖更新至 `vitest 5.1.2`；TypeScript 仍锁定 `5.9.3`。

## [v0.8.0] - 2026-12-21

### 破坏性变更

- 内置 `workspace` 档位读取工作目录外的文件从默认允许改为询问。非交互宿主要处理询问结果，不能再假设读取一定成功。
- 工具参数不再接受重复键、属性名大小写别名或尾随 JSON。调用方应按工具声明传参，参数转换也必须产生符合声明的结果。

与 `v0.7.3` 相比，`testdata/api.txt` 和 `web/` 未变，但快照没有覆盖以下 `runtime/*` 新接口。使用这些接口的下游要同步升级 Go 依赖与校验和，并从同一个 tag 获取 Web 客户端。

### 新增

- `Host.ForkAs` 按指定智能体定义重建分支的工具、模型、参数和权限，不继承来源会话的权限档位和允许规则；历史与工作目录仍来自来源会话。
- `Host.TurnNumbers` 按升序列出不重复的回合号。存储可实现 `store.TurnLister` 避免解码条目正文，未实现时宿主扫描日志。
- 宿主增加大日志下冷打开、列回合和翻页的性能基线测试，设置 `TENON_PERF=1` 才运行。

### 变更

- 工具提示中的「权限档位」简化为「权限」。
- 自动压缩在窗口阈值之外增加两项触发条件：仍进入请求的条目超过 5000 条或累计超过 8 MiB 时，在回合之间尝试压缩。
- 文件编辑找不到原文时提示文件总行数和相近行；写入冲突时补充大小、修改时间和可用的首个差异行。内容副本预算为每会话 16 MiB、全局 64 MiB。

### 修复

- 回退目标早于压缩窗口时，宿主从头重读日志后再回退，提交后按窗口重新打开会话。
- PowerShell 区分原生程序退出码和包装层的无输出失败，显式静默退出 1 仍报错。输出不是合法 UTF-8 时回退到 GBK；修正后台任务环形缓冲区截断多字节字符后的读取偏移。工具说明补充后台任务生命周期和非交互模式的用法。
- 自动压缩修复失败尝试不再消耗本会话的次级触发机会，并合并同一会话并发的自动压缩请求。生成有效压缩视图后即记录本次尝试；如果后续宿主持久化失败，不保证立即按次级阈值重试，`force=true` 不在这项自动请求去重范围内。
- ToolHub 在参数转换后重新校验，避免权限检查与实际执行使用不一致的参数。
- 工作区权限的受保护路径同时检查原路径与解析后的真实路径，无法安全解析时拒绝访问，减少符号链接 / Windows junction 绕过目录保护的路径。

---

## [v0.7.3] - 2026-12-12

> 补丁版本：从 `v0.7.2` 起（13 个提交，`bf12f7d`…`34bd61a`）。内容是 Windows 杀进程树的漏杀修复与 `[use.permission] caps` 多层上限；
> 公开签名与 `testdata/api.txt` 不变，应用协议 `protocol` 号仍是 2。

### 新增

- `[use.permission] caps`（`UseConfig.Caps`，`toml:"caps"`）：定义可以写多个权限上限档位。`mode` 与 `caps` 的每一项各作为一层，
  会话行冻结的那份与定义当前的那份都算，逐层判定、取最严；互不可比的自定义档位不再被压成一个档位串（Mortise docs/49 MN-53）。
  不存在的档位名一律按 `read-only`；类型写错（`caps` 不是列表、列表里有非字符串项、`mode` 不是字符串、整份值不是对象）也按 `read-only`，不因笔误放开。
  `caps` 不带租户覆盖标记。`default` 须不宽于 `mode` 与 `caps` 的每一项；宽窄只看内置 base，自定义上限档位不构成构建期约束，运行时仍逐层收窄。

### 修复

- `pkg/proc`（Windows）杀进程树不再漏杀快照之后创建的子进程：原先「先拍快照 → 杀主进程 → 按快照杀后代」，
  主进程或后代在快照之后、被杀之前创建的子进程不在快照里，会漏杀；负载高时快照枚举变慢、窗口变大。
  现在先杀主进程，再反复「杀快照里还没杀过的后代 → 等它们真正结束 → 再拍一张快照」，直到钉住的进程都已结束之后拍的快照里没有新后代，或到 5 轮上限（等待总预算 2 秒）。
  被杀的进程句柄留到 killTree 结束，按 pid 找后代不会找错人。语义不变：进程已退出算成功，首张快照失败仍退回 `taskkill /T`；类 Unix 按进程组杀，没有这个窗口，未改。
  已知残留：钉不住（已退出或没有权限）的进程后来创建的子进程仍会漏杀，窗口比原先窄得多。
- 测试稳定性（不改行为）：
  - shell：`TestShellTimeoutKillsTree` 用心跳文件直接验证子进程已死，timeout 从 5 秒调到 10 秒（缺省 shell 启动到写标记实测 1.5–4.9 秒）。
  - boundary：`TestNoProductWords` 跳过 `.agents` 下的嵌套 worktree。

### 变更

- 文档：`[use.permission] caps` 的语义补进 03 约束清单、06 配置、08 管控与安全，决策日志记一行。

---

## [v0.7.2] - 2026-12-11

> 补丁版本：从 `v0.7.1` 起（8 个提交，`2de7108`…`2722adc`）。内容是 `Session.ID()` 的锁修复与测试稳定性修复；
> 公开签名与 `testdata/api.txt` 不变，应用协议 `protocol` 号仍是 2。

### 修复

- `Session.ID()` 不再与回合共用锁：id 只在 `NewSession` / `App.Session` 两个构造函数里写、之后不变，`ID()` 直接返回，
  不再拿 `s.mu`（`turn()` 整轮持这把锁到回合结束）。回合进行中 `ID()` / `History()` / `Cancel()` 不再阻塞；
  `Cancel()` 在回合进行中调用会真正取消这一轮（原先要等到回合结束、然后什么也不做）。`created` 与回合串行化不变。
- 测试稳定性（不改行为）：
  - shell：`TestShellTimeoutKillsTree` 改为从主进程写出的标记起算，不再把进程启动耗时算进 15 秒上限；
    timeout 从 1 秒调到 5 秒（缺省 shell 是 Windows PowerShell 5.1 时启动到执行第一句就要 1.35–4.2 秒）；
    进程没来得及写标记就被超时终止（或未启动）时只断言工具报的是超时错误本身，并把实测启动耗时记进日志。
  - shell：`TestShellWaitDelayKeepsOutput` 从主进程退出信号起算，不再把进程启动耗时算进墙钟。
  - K9 回合测试改为等 `turn.ended` 信号与已提交状态，墙钟只留作卡死检测。
  - permission：不可比较的自定义能力（冻结与当前）都强制执行；apphost：权限用例改用临时工作目录。

### 变更

- `runtime/host/host.go` 按 gofmt 格式化（纯格式）。
- 本地 `.agents/` worktree 目录加入 `.gitignore`。

---

## [v0.7.0] - 2026-12-04

> 小版本：从 `v0.6.1` 起（52 个提交，`9335265`…`7365c10`）。内容是 Mortise docs/72–77 的会话与工作区改进、docs/63 的 W/F 修复、
> docs/89 内核瘦身（T0、K1–K13）、随后的高负载偶发测试修复与 MCP 凭据占位。`testdata/api.txt` 相对 `v0.6.1` 删 221 行、增 61 行
> （改签名或改字段的符号按一删一增计），有大量删除与改签名，按 07 篇 7.4.1 动 minor。应用协议 `protocol` 号仍是 2。
> 本版本内先加后删的东西（`session_start` / `session_send` 等协作工具、`all_workspaces`、`ExcludeOrigins`、创建链字段、
> 跨工作区拦截、过渡键 `service:apphost.start_dir`）不单列，下面只写相对 `v0.6.1` 的最终结果。

### 破坏性变更

**K1 删除项目层配置与信任**（Mortise docs/89 K1）

- 不再读工作目录里的任何项目配置：项目 profile、项目插件包、项目档位（`.tenon/modes`）、项目 `permissions.toml` 的 mode、
  项目 hooks、项目技能、项目 MCP；配置只剩用户层。instructions 不再看信任，插件开着就注入工作目录的 AGENTS.md。hooks 去掉 `project_hooks`。
- 删除信任机制：`tenon.WithProjectTrust`、`tenon.WithModeApprovals`、`adapters.ModeApprovals`、`adapters.Parts.Approvals`、`std.PermModes.Approvals`；
  apphost 的 `ResolveTrust` / `LoadTrust` / `SaveTrust` / `LookupTrust` / `TrustPath` / `ProjectKey` / `HasProjectConfig` / `ApproveMode` / `ModeApproved`、
  `TrustApprovals` 及其方法、常量 `Trusted` / `Untrusted`、`WorkspaceManager.SetTrust` / `TrustPreview`；`apphost.Flags.ProjectHooks` / `TrustProject`、
  `AppOptions.ModesWorkdir`、`Paths.Trust`、`Profiles.Root` / `Trusted`、`Runtime.Trusted` / `TrustWhy`、`StartOptions.AskTrust`。
- 协议：删 `workspace.trustPreview` / `workspace.trust` 命令与 `wire.WorkspaceTrustArgs` / `WorkspaceTrustPreviewResult` / `WorkspaceTrustResult` /
  `TrustMode` / `TrustPackage` / `TrustPluginSetting` / `TrustTrusted` / `TrustUntrusted` / `SkillSourceProject`；`hello.trusted`、`WorkspaceInfo.trusted`、
  `ModeInfo.project` 删除。
- `mode.set` 去掉 `confirm` 参数：`wire.ModeSetArgs.Confirm` 删除，`std.PermModes.Set(id, mode)` 少一个参数。

**K2 会话工作目录**（Mortise docs/89 K2）

- 会话的工作区改为可空的工作目录 `Workdir`（原样存路径、保留大小写，比较经 `store.WorkdirKey` / `SameWorkdir`）：store 的
  `SessionMeta` / `SessionInfo` / `SessionQuery` 的 `Workspace` 改名 `Workdir`；线上 `SessionInfo` / `SessionsChanged` 的 `workspace` 改名 `workdir`。
- `sessions.list` 不再按当前工作区过滤：`wire.ListArgs` 删 `AllWorkspaces`、`Unassigned`，加可选 `Workdir` 过滤。
- 删 `workspace.list` 与 `wire.WorkspaceListResult`（前端从会话列表去重得「最近目录」）。

**K3 删除计划模式**（Mortise docs/89 K3）

- K3：删除计划模式：`plan-mode` 插件（`exit_plan` 工具）、`runtime/workmode`、`session.settings {work_mode}` 与能力 `work_mode`、
  `kind = plan` 交互。只计划不改动用内置 read-only 档位表达。
- 协议类型随之删除：`wire.InteractionPlan`、`Interaction.Plan`、`PlanPrompt`、`PlanAnswer`、`PlanChoices`、`PlanApprove` / `PlanContinue` / `PlanRevise`、
  `WorkModeExecute` / `WorkModePlan`、`Settings.WorkMode`、`SettingsArgs.WorkMode`。

**K10a 删除小模块与组件事件日志**（Mortise docs/89 K10 提前项）

- K10 提前项：删除 `modules/extend/events`（定时与外部事件入口、`event_dispatch` 工具、权限项 `event.dispatch`）与
  `modules/extend/modelmatch`（模型判断匹配器 `llm`），二者移出 `std.Default()`；无其他使用者的 `component.ModelMatcher`、
  `component.Judge` 一并删除。
- K10 提前项：删除 extproc（`modules/extend/extproc`、`runtime/extproc`），移出 `std.Default()`。`tenon/std` 的标准模块从 28 个减为 24 个（K3 删 plan-mode，K10 提前项删 events、modelmatch、extproc）。
- K10 提前项：删除组件事件日志：`store.ComponentEvent`、`store.EventLog`（及 `CheckEventName`、`EventReadLimit` 等常量与函数）、
  `Registrar.On` / `component.EventHandler` 与订阅投递、memstore 实现与 storetest 的 EventLog 用例。`guard.denied` 照旧发到总线，
  不再写日志。跨机器事件续读一并删除：`host.RemoteEvent`、`host.RemoteEventFetcher`、`Host.RemoteEvents`、`Host.FetchRemoteEvents`、
  `web.RemoteClient.FetchEvents`、`web.RemoteEventsHandler`、`web.RemoteEventsPath`（`remote:` 投递本体保留）。

**K4 会话配置 sessioncfg**（Mortise docs/89 K4）

- 新增 `runtime/sessioncfg`（`Config` + `Resolver`，Resolver 可选实现 `StoreBinder` 取存储），删除 `runtime/agentdef` 与 `runtime/useconf`；
  会话存 `config_ref`，内核不读多层配置。
- 根包：`tenon.AgentSource` 改为 `sessioncfg.Resolver` 的别名，`WithAgents(rs ...AgentSource)`、`Registrar.Template(cfg sessioncfg.Config)`、
  `Internals.Definitions`、`SessionCx.Def`（`*sessioncfg.Config`）随之改类型；删除 `tenon.Dir`、`WithConfigSource`、`WithStoreAgents`、
  `App.StoreAgents`（`tenontest.App.StoreAgents` 同删）。
- apphost：`Assembled.Defs`、`AppOptions.Agents`、`ManagerOptions.Agents` 改为 `sessioncfg.Resolver`，删 `AppOptions.StoreAgents` 与
  `WorkspaceOptions.StoreAgents`；新增 `ManagerOptions.NewAgents`（每个运行时一份 Resolver）。

**K5 mail 收窄**（Mortise docs/89 K5）

- 内核只认 `session:` / `human:` / `component:` 三种地址，其余经 `Host.RegisterAddress` 登记的 `host.AddressResolver` 解析；
  删除 `agent:` / `remote:` / 常驻路由、`host.Card`、信封 `caps` 与 `budget_ref`、预算记账（`modules/extend/budget`、`store.BudgetStore`）。
  新增 `Host.CreateWith`；回合结束发 `usage` 事件（`host.EventUsage`），Cancel 发 `session.cancelled`（`host.EventCancelled`），记账由产品订阅。

**K6 内核会话平铺**（Mortise docs/89 K6）

- 内核删除全部父子关系：`SessionMeta` 的 `ParentID` / `Origin` / `CreatorSession` / `ChainDepth` / `ChainRoot` / `ReplyMode` / `ForkUpto`、
  `TopLevel` / `TopOnly` / `UsageScope`、`Host.Child` / `ChildFactory` / `StartSession` / `Spawn`、连带取消子会话、`assemble.ParentLimits`、
  `SessionCx.Child` / `Parent` / `Spawn` / `Narrowed`、`CreateOptions.Origin`、`TreePolicy`；`v0.6.0` 加的 `host.SpawnOptions`、`Host.SpawnWith` /
  `SpawnOptionsFor`、`host.MetaSpawn`、`Builder.BuildWith` 一并删除。
- 线上：`SessionInfo` / `SessionSnapshot` / `SessionsChanged` 删 `parent`、`origin`，`ListArgs` 删 `parent`。关系改写业务键：会话行与快照带 `meta`，
  列表按 `meta` / `exclude_meta` 过滤，交互带 `session_meta`；分叉来源写业务键 `fork`；`session.delete` 只删本会话；新增 `session.rewound` 事件
  （`host.EventRewound`）。
- 迁到 Mortise：`modules/collab/subagent`（含本版本内加的会话协作工具）、`modules/tools/todo`、`modules/tools/ask-user`、`modules/tools/codemode`、
  `modules/context/skills` 与 appapi 的 skills 命令（`skills.` 改为历史产品根）：wire 删 `SkillInfo`、`SkillsListResult`、`SkillsGetArgs` / `SkillsGetResult`、
  `SkillsSetEnabledArgs` / `SkillsSetEnabledResult`、`SkillBodyMax`、`SkillScopeGlobal` / `SkillScopeWorkspace`、`SkillSourceUser` / `SkillSourcePackage`，
  删 `std.Skills`。删除 `modules/collab/workgroup`、`modules/collab/group` 与 component 的资源类型、匹配器、扇出（`Registrar.ResourceType`、`Registrar.Matcher`）。

**K7 变更记录移出内核**（Mortise docs/89 K7）

- 删除 `modules/tools/checkpoint`、appapi `changes.*` 命令与 std 适配（`std.Changes`、`std.MaxDiffBytes`、`std.MaxDiffLines`）；`changes.` 改为历史产品根由产品注册。
  wire 删 `ChangeFile`、`ChangeConflict`、`ChangesArgs` / `ChangesResult`、`ChangesDiffArgs` / `ChangesDiffResult`、`ChangesRevertArgs` / `ChangesRevertResult`、
  `ChangeScope*`、`ChangeSource*`、`ConflictFiles`。
- `session.rewind` 不再还原文件：`RewindArgs.RestoreFiles` / `Force`、`RewindResult.Files` 删除。

**K8 插件包与管理命令移出内核**（Mortise docs/89 K8）

- 删除 `runtime/pkgs`、`adapters/plugins`、apphost 包管理与 MCP 编辑、appapi 的 `mcp.*` / `packages.*` / 档位编辑 / `mode.show` / 自动标题；
  `mcp.` / `packages.` / `mode.` 改为历史产品根由产品注册（命令名不变，`mode.list` / `get` / `set` 留内核）。
- 删除的符号：`tenon.WithPackages`、`adapters.TitlerFrom`；apphost 的 `LoadAll`、`PackageNotices`、`PreviewPackage`、`Runtime.Packages`、
  `WorkspaceManager.InstallPackage` / `PreviewPackage` / `RemovePackage` / `SetPackageEnabled` / `UserPackages` / `SaveMCPServer` / `RemoveMCPServer` / `ResolveMCPDraft`；
  std 的 `MCP`、`DraftServer`、`PermModes.Detail` / `Editable` / `Show` / `SaveMode` / `RemoveMode` / `SetDefaultMode`；wire 的 `MCPServerDraft`、`MCPServerInfo`、
  `MCPListResult`、`MCPTool`、`MCPSaveArgs`、`MCPRemoveArgs`、`MCPSetEnabledArgs`、`MCPTestArgs` / `MCPTestResult`、`MCPEditResult`、`MCPScope*`、`MCPState*`、
  `MCPTransport*`，档位编辑类型 `ModeDraft`、`ModeItemDraft`、`ModeItem`、`ModeShowArgs` / `ModeShowResult`、`ModeSaveArgs` / `ModeSaveResult`、
  `ModeRemoveArgs` / `ModeRemoveResult`、`ModeSetDefaultArgs` / `ModeSetDefaultResult`，以及 `Package*` / `Packages*`、`TrustHook`、`TrustMCPServer`、
  `UISlot`、`UIData`、`Version*`。
- `apphost.LoadProfiles(base, extra string, layers ...Layer)` 改签名，`apphost.Profiles` 改为 `{Base, Extra, Layers}`。插件包内容改由产品经
  `AppOptions.Contrib` / `ManagerOptions.Contrib`（`apphost.Contrib`、`ContribFunc`、`Layer`）交配置层、服务与提示；mcp、hooks、prompt 改取可选服务
  `service:mcp.extra_servers` / `service:hooks.extra` / `service:prompt.extra_blocks`。
- MCP 只有全局（旧 `scope = "workspace"` 在 K8 按全局并告警，K10 起报错，见下）。

**K9 组件按会话取目录、删除工作区切换**（Mortise docs/89 K9）

- 组件经 `callctx` 取会话工作目录，删 `service:workdir`；fs 不再拒绝目录外路径（交权限判定），权限加「目录内」条件，
  workspace 档位下写目录外改为 ask；沙箱根按调用传。`SessionCx.Workdir` 删除。
- 删除工作区切换：`workspace.open`（`wire.WorkspaceOpenArgs` / `WorkspaceOpenResult`、`WorkspaceManager.Open`）、`tenon.WithWorkspace`、`Host.Workspace`、
  `hello.workspace`；`hello.workdir` 报启动目录。
- `session.create` 接受 `workdir`（`wire.CreateArgs.Workdir`），不带时不继承；`session.set_workdir` 可传空串清除目录。

**K10 内核精简**（Mortise docs/89 K10）

- 权限：内置 4 档（read-only / ask / workspace / full）改为随程序发布的 TOML（`modules/security/permission/builtin/*.toml`，go:embed），格式同用户档位。
  `[items]` 键可写通配（`"mcp.*"`），精确键 > 最长通配 > 档位 `default`；新增 `outside` 取值（路径在会话工作目录外或会话没有目录时，与 `default` 取更严），替代 K9 的目录外特判。
  `base` 只许继承一层。产品可经可选服务 `service:permission.builtins`（`fs.FS`）整套替换内置档位，没提供用内核自带的。
- 删除封顶表 `caps.go`、`toolhub.Item` 的 `Suggest` / `SuggestLevel` / `DefaultLevel` 与回落链；删除不可信输入降级与 MCP `destructiveHint` 降级
  （`toolhub.ReasonDetail.Untrusted`、`wire.ApprovalDetail.untrusted` 一并删除）。MCP 缺省询问写进内置档位 `"mcp.*" = ask`；
  `trust = readonly / trusted` 改为权限项 `Same` 跟随 `fs.read` / `fs.write`，只许一跳，目标项自己也有 `Same` 时启动报错。
- read-only 档位 `shell.exec = deny`（Mortise docs/89 §12.3b）。
- apphost 改名：`WorkspaceManager` → `RuntimeManager`、`WorkspaceOptions` → `ManagerOptions`、`Workspace` → `Running`、`OnSwitch` → `OnRebuild`、`ErrNoWorkspace` → `ErrNoRuntime`。
  删除 `appapi.Workspaces` 接口（Options 只留 `Reloader`）。
  补记：`OpenWorkspaceManager` → `OpenRuntimeManager`，`AppOptions.Workspaces` → `AppOptions.Reloader`，`WorkspaceManager.List` 删除。
- resmgr 删除 `ScopeWorkspace` 与 `Owner.Workspace` / `Key.Workspace`，空范围即 global，写 `"workspace"` 报错。
- 部署期配置只剩用户层一层：`component.UserConfig`，`tenon.WithLayeredConfig` → `tenon.WithUserConfig`；hooks 去掉按来源层脱敏。
- mcp.toml 的 `scope = "workspace"` 由忽略改为报错。
- 两仓合并调用面上无人调用的导出 / 未导出函数（deadcode 核对）。
  补记：公开面上删的是 `apphost.DefaultProfileTOML`、`std.DefaultNames`、`std.MinimalNames`。

**K13 内核瘦身收尾**（Mortise docs/89 K13）

- 删除 `workspace.files` 命令与能力 `files`：`appapi.App.WorkspaceFiles`、`appapi.Options.Files`、`appapi.Files`、`appapi.MaxFiles`、
  `wire.FilesArgs` / `FileInfo` / `FilesResult`、`std.Files`、`std.MaxScanFiles`、`adapters.Parts.Workdir`。这条命令在装配期绑定启动目录，
  会话可以在任意目录后列出的文件是错的；界面 `@` 文件改由产品按会话目录提供（遍历规则仍可用 `modules/tools/fs.ListFiles`）。
- `workspace.reload` 改名 `runtime.reload`（不留别名），`wire.WorkspaceReloadArgs/Result` → `wire.RuntimeReloadArgs/Result`，结果由 `{workspace}` 改为
  `{workdir}`（运行时的启动目录）；`appapi.Reloader.Reload` 返回 `(string, error)`；保留根 `workspace.` 改为 `runtime.`；
  提示键 `workspace.reload_reverted` → `runtime.reload_reverted`。
- `apphost.DenyProjectKeys` → `apphost.ReserveKeys`，`apphost.Profiles.Denied()` / `appapi.Profiles.Denied()` → `ReservedKeys()`，
  `wire.PluginsListResult.Denied`（`denied`）→ `Reserved`（`reserved`）：没有项目层了，这些是只能写在用户级配置里的保留键。

**其他**

- `host.Host.DefaultDefinition` 字段改为加锁读写的方法 `DefaultDef()` / `SetDefaultDef()`，运行期可切换默认智能体（Mortise docs/75 U2 G1）。

### 新增

- 会话带智能体定义名：`store.SessionInfo.AgentID`，线上会话行、快照、`sessions.changed` 带 `agent`；`sessions.list {agent}` 与
  `store.SessionQuery.Agent` 按定义名筛选（要求 sessions.query）（Mortise docs/72 B1）。
- 工作区稳定 id：`wire.WorkspaceID(dir)`（规范化工作目录键的 sha256 前 16 位）、`WorkspaceInfo.ID`、会话行 `workspace_id`、
  `sessions.list {workspace_id}`；`session.locate {session, entry?}` → `{workspace, workspace_id, turn?, rewound?}`（`wire.LocateArgs` / `LocateResult`，
  可选接口 `store.EntryLocator`，只给 operator）（Mortise docs/72 B2、docs/74 W1b / W4a）。
- store 可选接口 `UsageSummarizer`（按定义名汇总用量，`UsageRow` 等共用口径）、`MailScanner`、`EntrySearcher`、`ArchiveReader`，memstore 实现、storetest 覆盖
  （Mortise docs/74 W1b、docs/76）。
- `[use.permission] default`：定义给新会话的缺省档位（不宽于 `mode` 上限，装配时校验；只作缺省，上限与 `mode.set` 不变）（Mortise docs/75 P1）。
- 审批原因结构化：`toolhub.Decision.Detail` / `ReasonDetail`、`Cx.ConfirmDetail`，审批交互带 `wire.Approval.Detail`（`wire.ApprovalDetail`：档位、
  权限项、判定、匹配对象与模式、上限档位），`reason` 保留兜底。
- 条目来源：`wire.Entry` 加 `from`、`replies`（`wire.EntryReply`）；压缩摘要改为索引格式，压缩条目 meta 补 `from_idx` 与 `turn_range`，
  压缩后第一次 attempt span 记 `after_compact`（Mortise docs/76 §16）。
- `session.set_workdir {session, workdir}`（`wire.SetWorkdirArgs`、`store.SessionMetaStore.SetWorkdir`）：空闲时改会话行并记一条系统条目，
  回合中返回 `not_idle`（Mortise docs/89 K2）。
- 公开包 `pkg/wsfs`（原 `modules/internal/wsfs`）；host 只读查询 `SessionWorkdir` / `Turns` / `InTurn`（Mortise docs/89 K7）。
- `pkg/proc.NoWindow`：后台子进程不弹控制台窗口；`Group` / `SetTree` 改为合并 `SysProcAttr`。
- `trace.list {session, turn?, kinds?, cursor?, limit?}` → `{spans, cursor?}`（`wire.TraceListArgs` / `TraceListResult` / `TraceSpan`）：缺省 500、上限 2000，
  tool span 带 `entry` 与 `call_entry`，viewer 可调，能力 `trace.list`；`store.Span` 加 `Turn`，可选接口 `store.SpanReader`（Mortise docs/86 P3b）。
- `session.update {meta}`（`wire.UpdateArgs.Meta`）写界面业务键 `ui.*`：只允许 `ui.<名字>`（1–64 个字母数字 `_-`），存进 `bizMeta.ui`，null 删键；
  单值 ≤4 KiB、一次 ≤16 键、`ui` 对象 ≤16 KiB（Mortise docs/89 §1.4）。
- mcp：可选服务 `mcp.ServiceSecretResolver`（`service:mcp.secret_resolver`，值为 `mcp.SecretResolver`，
  `Resolve(ctx, ref) (string, error)`）。用户级定义的 `env` / `headers` 值里的 `${secret:<ref>}`（ref 限 `[A-Za-z0-9._/-]`）
  只在建 stdio 子进程与发每次 HTTP 请求时解析，结果只进这个子进程的环境或这一次请求的头：不写回定义、不进本进程环境、
  不进 `ServiceAPI.Servers()`（仍只给键名）、不进日志与错误信息。没有解析器或解析失败时该服务 `failed`，原因
  「`<服务> 缺少凭据 <ref>`」，不带解析器的错误文本。`ServiceAPI.Test` 同样解析。
- 可选接口 `mcp.SecretRevisioner`（`SecretRevision(ref) string`）：解析器实现它时，引用的凭据版本计入实例指纹，
  换了凭据后重建运行时会重新连接。
- 辅助函数 `mcp.SecretPlaceholder(ref)`、`mcp.SecretRefs(v)`。

### 变更

- 受保护目录：应用 home 恒受保护，先于一切规则 deny，档位与会话放行不能覆盖；路径按 Root 解析，命令按各视图字面匹配（Mortise docs/63 W-6）。
- 工具清单与执行一致：会话里见过、当前已不提供的工具报「已移除」，两边都没有才报「不存在」；schema 漂移时回当前摘要；档位放宽提示新会话生效
  （Mortise docs/63 F2）。
- resmgr 会话范围的键只按会话、不带工作区（Mortise docs/89 K11）。
- 回合结束后的空闲判定提前到空闲事件之前：回合走到结束、提交 `run_state = idle`（线上 `session.state_changed {run_state: idle}`）
  之前，宿主把回合标为「收尾中」。新增 `host.Handle.TurnEnding()`；`session.set_workdir`、`session.rewind`、`session.compact`、
  `session.delete` 的 `not_idle` 判断改为 `InTurn() && !TurnEnding()`，收尾期间到达的这些命令排在收尾之后执行，不再被拒。
  原先客户端收到空闲事件后立即发这些命令会偶发 `not_idle`。`Handle.InTurn()` 语义不变（收尾期间仍为真）。
  新增 `agent.Agent.OnTurnDone`（宿主内部接线用）。
- shell：截止时间在进程启动前就到了（或调用已取消）时报 `[超时 N 秒，命令未启动]` / `[已取消，命令未启动]`，
  不再报「无法执行命令：context deadline exceeded」。
- `${secret:...}` 不经 `os.ExpandEnv`：值里其余部分照旧展开环境变量，解析出的凭据原样拼接（凭据里的 `$` 不再展开）。
  插件包来源（`ServiceExtraServers`）不解析占位，原样传出。没有占位的值行为不变。
- `command` / `args` / `url` / `cwd` 里的占位不解析（这些字段会出现在服务列表里）。

### 修复

- shell 前台命令进程已正常退出、但残留子进程占着管道触发 WaitDelay 时，返回已读输出与退出码 0 并注明输出可能不全，不再报「无法执行命令」（Mortise docs/89 K12）。
- `wsfs.WriteAtomic` 在 Windows 上 rename 遇瞬时共享冲突（ERROR_ACCESS_DENIED / SHARING_VIOLATION / LOCK_VIOLATION）时退避重试，最多 2 秒；
  原先 200 会话压测同目录并发时 `write_file` 偶发失败并残留 `.tenon-edit-*`（Mortise docs/89 K12）。
- 发版前检查修的三处：设计文档 05 篇里指向已删 `modules/collab/workgroup` 的坏链；`modules/tools/mcp/secret.go` 注释里的产品词
  （`TestNoProductWords` 报错）；`scripts/race-pkgs.txt` 还列着已删的 `runtime/agentdef`、`modules/collab/...`（`-race` 一步 setup failed），
  换成 `runtime/sessioncfg` 并补 `pkg/wsfs`。都不影响行为。

---

## [v0.6.1] - 2026-11-23

> 补记：打 tag 时没有写 CHANGELOG 小节。下面只按 tag 说明列出，不展开；细节见 `v0.6.0..v0.6.1` 的提交与决策日志。

- `resmgr.Evict`（`Manager.Evict` / `Lease.Evict` / `ErrEvicted`）。
- 上下文工具细分（reqlog 组成加 `tools:builtin` / `tools:mcp`）。
- `skills.get`。
- 任务输出读取（`runtime/tasks` 的 `Reader` 与 `OutputSink`）。
- 排队输入保留来源（`store.InboxItem.Source`）。

---

## [v0.6.0] - 2026-11-22

> 补记：打 tag 时未改小节标题。本节由原先三个 `[未发版]` 小节（2026-11-21 审查修复批次、2026-11-22 产品段迁出 T1/T2、
> 2026-11-22 按需导入与委派参数 K6/K5）合并而成，内容照原样保留。tag 说明里的「任务登记与续跑、公开 `pkg/proc` 与 `pkg/cmdline`」
> 当时没写进 CHANGELOG，这里不补写。

### 破坏性变更（T1、T2：产品段迁出，Mortise docs/61）

平台账号与按厂商管理的自定义模型是产品业务，迁到 Mortise，经 `appapi.Extension` 注册。
**线上协议不变**：protocol 仍是 2，命令名（`platform.*`、`models.providers.*` 是冻结的历史产品根）、
参数、结果、错误码与能力名不变；只是 tenon 不再自带这些命令与类型，没注册对应扩展的应用调用时得到 `unsupported`
（原先没注入实现时也是 `unsupported`），hello 不再报这些能力。

- **T1 平台账号**：删除 `appapi.Platform` 及可选扩展 `BYOKTester / BYOKEditor / PlatformConfigurer`、16 条
  `platform.*` 核心命令与 `App.Platform*` 方法；删除 `appapi.Options.Platform`、`apphost.AppOptions.Platform`、
  `apphost.WorkspaceOptions.Platform`；hello 不再报 `platform / byok_test / byok_edit / platform_configure`。
  wire 删 `AccountStatus`、`AccountLogin{Args,Result}`、`AccountEntitlements`、`APIKey*`、`BYOKProfile`、
  `BYOK{List,Save,Remove,SetDefault}*`、`BYOKTestArgs`、`PlatformConfigure{Args,Result}`、
  `Admin{ModelProvider,Model,Alias,RateCard,ModelsResult}`、`PasswordAuthArgs`。
- **T2 模型厂商**：删除 `appapi.ModelProviders`、`ProvidersWrite`、`StaleRevision`、`CapProviders`、
  `App.ModelProviders*` 方法与 6 条 `models.providers.*` 核心命令；删除 T1 的临时桥接字段 `appapi.Options.Providers`、
  `apphost.AppOptions.Providers`、`apphost.WorkspaceOptions.Providers`；hello 不再报 `providers`。
  wire 删 `BYOKTestResult`、`ProviderKind`、`ProviderKey`、`ProviderModel`、`ModelProviderInfo`、
  `ModelProvidersListResult`、`ProviderKeyDraft`、`ProviderModelDraft`、`ModelProviderDraft`、
  `ModelProviders{Save,Remove,SetModelEnabled}Args`、`ModelProvidersEditResult`、`ModelProvidersTestArgs`、
  `ModelProvidersFetch{Args,Result}`。
- `@tenon/client`：`COMMANDS` / `CommandMap` 删上述 22 条命令，`wire.gen.ts` 删上述类型。
  产品用 `declare module "@tenon/client" { interface CommandMap { … } }` 自己补（Mortise 生成在 `src/gen/mortise.gen.ts`）。

**迁移**：实现产品扩展（`appapi.Extension`，命令名可用历史产品根），放进 `apphost.AppOptions.Extensions` /
`WorkspaceOptions.Extensions`；写配置后要重建运行时的命令调 `ExtCall.App.Rebuild(ctx, force, undo)`
（与原 `models.providers.*` 的「先写、判空闲、重建、失败回滚」相同）。

### 破坏性变更（K6：`tenon/std` 套装与按需导入，Mortise docs/62）

只 import 根包 `tenon` 时**不再登记任何标准模块**，也不再链接它们。要用标准模块就导入 `github.com/Sevyn17/tenon/std`
（一次空导入全部 28 个标准模块并登记它们的协议适配），或逐个空导入 `modules/<x>`。线上协议不变（protocol 仍是 2）。

- `tenon.Default()`、`tenon.Minimal()` 移到 `std.Default()`、`std.Minimal()`，**根包不留别名**。迁移：
  `tenon.New(tenon.Default(), …)` → `tenon.New(std.Default(), …)`，加 `import "github.com/Sevyn17/tenon/std"`。
- 新增 `tenon.WithComponents(names ...string)`：按名字装配已登记组件（std.Default / Minimal 就是它）。
  组件名没登记时 New 报错，写明「未导入 tenon/std 或 modules/<名>」。
- `adapters.Fill` 签名改为 `Fill(o *appapi.Options, p Parts) error`（原先多返回 `*permission.Sessions`），只填通用部分
  （模型、追问、标题、工件、压缩、删除清理、扩展取服务）。权限档位、技能、MCP、文件检查点、工作区文件列表的适配搬到 std，
  在 std 的 `init` 里经新增的 `adapters.Register(adapters.Adapter)` 登记；不导入 std 时 hello 不报 modes、skills、mcp、changes、files。
- 从 `adapters` 移到 `std`（名字不变）：`PermModes`、`Skills`、`MCP`、`Changes`、`DraftServer`、`Files`、`MaxScanFiles`、
  `MaxDiffBytes`、`MaxDiffLines`。`adapters.ModeApprovals`、`Parts` 留在 adapters。
- `apphost` 归标准层：`apphost/assemble.go` 改为空导入 `tenon/std`（原先逐个空导入 22 个模块）。经 apphost 的应用不用改代码。
- 装配期提前校验权限项引用：`assemble.Wire` 对全部已登记工具跑一次「引用的权限项都已登记」（新增 `assemble.CheckItemRefs`），
  被引用项所属插件关掉时启动即报错（原先第一次打开会话才报）。

### 新增（K5：委派参数覆盖，Mortise docs/62）

- `host.SpawnOptions{SystemPrompt, Model, Mode, Tools, OnNarrow}`、`Host.SpawnWith(ctx, parent, id, origin, def, f, task, untrusted, o)`、
  `Host.SpawnOptionsFor(id)`、常量 `host.MetaSpawn`；`SpawnAs` 等于 `SpawnWith(…, SpawnOptions{})`，签名不变。
- `assemble.Builder.BuildWith(id, def, child, *host.SpawnOptions)`、`SessionCx.Spawn` 与 `SessionCx.Narrowed(note)`：
  覆盖与父会话上限求交集，`mode`、`tools` 只能收窄；更宽的按主会话水平收窄，委派结果里写「已收窄为 …」，不报错。
  选项记进子会话行业务键 `spawn`，重开 / 休眠唤醒后仍按同一组设置构造。
- subagent 插件配置 `param_system_prompt`（缺省开）、`param_model`（关）、`param_mode`（开）、`param_tools`（开）：
  开着的参数才出现在 `subagent` 工具 schema 里；`task` 必有。新增 `subagent.ToolWithParams(h, f, sink, Params)`；
  `Tool`、`ToolWithTasks` 签名不变（不开放按次参数）。不做 `goal` 参数。
- 能否委派仍看主会话档位下 `subagent.spawn` 的判定；不传 `mode` 时子会话继承主会话档位。

### 变更（审查修复批次，分支 review-fixes-2026-11-21）

> 本轮整体审查（对象=整体，缺陷+优化两遍）→全面核查 →按修正清单修复。多数是缺陷修复，
> 含两处**行为变更**（下游可能察觉），单列如下。

- **插件包内 stdio MCP服务的缺省工作目录不再设为包目录**，改为工作区根。
原行为下包内进程以包目录为工作目录，Windows会锁住该目录，导致覆盖安装/卸载时
`rename`旧包进 `.trash`必失败（`being used by another process`）。
包要访问包内文件，改用 `${TENON_PLUGIN_DIR}`（已注入 env）或显式 `cwd`；**显式写了 `cwd`的包行为不变**。
（`modules/tools/mcp/plugin.go`）
- **`mcp.setEnabled`状态没变时不再重建运行时**：写入前比对当前状态，未变则跳过 `Reload`，
`MCPEditResult.Reloaded=false`。原先重复 `setEnabled`会断开所有 MCP连接并重建。
（`appapi/mcp.go`）

### 修复（审查修复批次）

- **extproc崩溃重启后重握手重建连接**：原先只重启进程不重握手，旧连接 EOF后工具中间件
fail-closed拒绝全部工具调用；崩溃计数改为稳定运行一分钟后清零（原先只增不减）。
- **runtime/host**：人工确认 corr-only降级路径保留等待者（原误删导致回信成普通输入）；
`AcquireLease`失败关闭 `exit`（原已分发 Handle永卡）；交互双失败不再泄漏等待者；
Respond竞态下「回答成功却无人收」改为按 voided处理。
- **协议层**：`tsgen`补 `ChangeScopeGit`（原 `wire.gen.ts`的 `ChangeScope`缺 `git`）；
WebSocket/事件 goroutine加 panic防护（原单连接 bug杀整个进程）；
`upload`的 `session`/`mime`字段超限返回 `bad_request`（原静默截断）。
- **前端 `@tenon/client`**：重连/背压后按 `session.get`快照重同步（原易失的 `turn.ended`/
`queue.changed`丢失导致幽灵流与工具卡）；`opened` Map淘汰；Wails/WebSocket生命周期防护；
`mergeEntries`加单条追加 O(1)快路径；重连退避加 jitter。
- **Windows三个必失败测试**：包内 MCP服务 CWD（见上）、`TestMCPCommandsFlow`断言改语义比对、
`TestCheckpointWrapsHooks`钩子命令跨平台。
- **依赖**：`dlclark/regexp2/v2` v2.11.0 → v2.13.2（CVE-2026-77299 ReDoS）。

### 工程（审查修复批次）

- CI加 `govulncheck`（GitHub托管 runner）、`dependabot`（gomod + npm）、`-mod=readonly`防脏 go.mod；
race包列表抽成 `scripts/race-pkgs.txt`单一事实来源（原 ci.sh缺5个包）。
- README版本提示更新；文档 SQLite/会话层旧概念残留清理。
-已知待办：Go工具链升1.26.11+（标准库 GO-2026-6859）；goja拆独立子模块（见遗留清单 D9）。

---

## [v0.5.0] - 2026-11-21

> 小版本：从 `v0.4.0` 起（17 个提交，`8d39714`…`2bba75a`）。`testdata/api.txt` 只增不删
> （新增 121 行符号，22 个既有结构体追加字段），无符号删除、无函数签名变化；但若干既有行为变了
> （见「破坏性变更」），按 07 篇 7.4.1 注意事项不塞进 patch，动 minor。
> 内容是 Mortise 客户端改进（docs/50 M7–M12）与第二批收尾的框架侧部分；M13、M14 在本仓库没有改动。
> 应用协议仍是 protocol 2（只加命令、事件、字段）。

### 破坏性变更

> 公开面没有删除或改签名的符号。下面是下游升级后**可能察觉的变化**。

- **22 个结构体追加了字段**：`apphost.WorkspaceOptions`（`ResourceIdle` / `ResourceMax`）；`wire.ConfigField`（`Elem`）、
  `EntriesArgs`（`Turn`）、`ForkArgs`（`UptoTurn`）、`HelloResult`（`Workspace`）、`Interaction`（`Plan`）、
  `ListArgs`（`Query` / `Parent` / `Archived`）、`ModeInfo`（`Description`）、`ModeListResult`（`Default`）、
  `Notice`（`Replay`）、`PackageInfo`（`Enabled` / `Dir` / `Risks` / `Managed` / `Error`）、
  `PluginInfo`（`Version` / `Description` / `Risks`）、`RewindArgs`（`RestoreFiles` / `Force`）、`RewindResult`（`Files`）、
  `SendArgs`（`Queue`）、`SessionInfo`（`Archived` / `LastEnd`）、`SessionSnapshot`（`Archived` / `Queued`）、
  `SessionUpdated`（`Archived`）、`SessionsChanged`（`Preview` / `Parent` / `Origin` / `Workspace` / `Archived` / `LastEnd`）、
  `Settings` / `SettingsArgs`（`WorkMode`）、`UpdateArgs`（`Archived`）。
  带字段名的字面量不受影响；不带字段名的会编译失败，其中 `ForkArgs.UptoTurn`、`Interaction.Plan`、
  `PluginInfo.Version` / `Description`、`SessionSnapshot.Archived` 插在中间。
- **notice 改为连接级送达，会话订阅不再推 notice**。每个连接 hello 后补发最近 20 条（`replay=true`），之后实时推；
  靠会话订阅收 notice 的客户端要改订连接级（能力 `notices`；`05a770a`，决策日志 2026-11-19）。
- **MCP 定义来源变了**：用户级 `mcp.toml` 是全局定义（可写 `scope = "global"`，所有工作区共用一个进程）；
  受信项目的 `mcp.toml` 直接生效，与用户级重名时项目覆盖并提示；不受信不读。MCP 进程经资源管理器取，
  切换工作区与 `workspace.reload` 时全局服务不重启（`542bbb3`，决策日志 2026-11-20）。
- **两个新插件缺省开**：文件检查点 `checkpoint`（进 `Default()`，write_file / edit 写入前存原文，shell 等调用前后扫描工作区）
  与 `plan-mode`（`exit_plan` 工具，只在 Plan 模式显露）。不想要的要在配置里关（`e0ed70e`、`268378d`）。
- **顶层会话回合失败后 actor 不再退出**：收尾成 Idle、记 `last_end`，`Wait` / SDK `Send` 照样拿到错误，
  下一条 send 直接开新回合；本批输入随失败提交消费，不反复重跑。写冲突、租约失效、提交失败仍退出。
  靠「失败即会话关闭」重开会话的客户端可以去掉重开（`c8d2db8`，决策日志 2026-11-21）。
- **子会话判定收窄为 origin=subagent / member**。以前看 `Origin == ""`，M6 起新建会话都记了 origin，
  顶层会话实际走了子会话的所属树策略；现在 fork / side / agent 来源都按顶层处理（`c8d2db8`）。
- **分叉出的会话（origin=fork）算顶层会话**：`store.TopLevel` / `store.OriginFork`，`SessionQuery.TopOnly` 改按 TopLevel，
  进缺省列表与置顶路径；subagent / member / side 仍是子会话。自己实现存储的要跟着改，`storetest` 有 `TopLevelFork`
  覆盖（`2bba75a`，决策日志 2026-11-21）。
- **工具调用中间件「后登记的在外层」由测试锁定**（与 `component.Wrap` 注释相反，`runtime/assemble/toolcallorder_test.go`）；
  hooks 加 `Provides service:hooks`，checkpoint `Requires ?service:hooks`，于是检查点包在 hooks 外层，
  post_tool_use 格式化器的改动记进同一快照。依赖登记顺序的自定义中间件请核对嵌套（`e0ed70e`，决策日志 2026-11-19）。

### 新增

- **会话列表**（M7）：`store.Preview` 填预览；`sessions.changed` 带 preview / parent / origin / workspace / archived / last_end
  （能力 `sessions.changed.full`）；`HelloResult.workspace`；`sessions.list` 加 `query` / `parent` / `archived` 与可选接口
  `SessionQueryStore`（能力 `sessions.query`）；`session.update` 归档，归档时取消置顶、发消息自动恢复（`8d39714`）。
- **按回合取日志与分叉、模型重试事件**（M8）：`session.entries {turn}`、`session.fork {upto_turn}`（不含该回合，
  可选接口 `TurnRangeStore`，能力 `entries.turn`）；易失事件 `model.retrying {attempt, max, wait_ms, reason}`
  （能力 `model_retrying`），连接被拒时也发（`e5a8536`、`3c9132a`）。
- **文件检查点与改动命令**（M9）：插件 `checkpoint`（diff 与还原引擎，冲突时一字节不写、演练、强制、Undo；
  单文件 2 MiB、每会话 256 MiB）；`changes.list` / `changes.diff` / `changes.revert`（能力 `changes`，revert 只给 operator）；
  `session.rewind {restore_files, force}`；shell / MCP / 扩展进程调用前后扫描（`scan_max_files` 缺省 20000）；
  只读 git 未提交范围 `scope:git`（能力 `changes.git`）；扫描提速：单条只读 shell 命令跳过扫描、`wsfs.Tree` 增量快照
  （Windows ReadDirectoryChangesW、Linux inotify）、指纹未变时复用 git status，2 万文件 Windows NTFS 无改动调用
  236→31 ms（`e0ed70e`、`cc64f85`、`8bca0c4`、`b04d7e0`）。
- **档位与插件说明**（M10）：`ModeInfo.description`、`ModeListResult.default`（可选接口 `ModeDefaulter`）、
  `PluginInfo.version` / `description`（`Meta.Description`）、`ConfigField.elem`（结构体数组与 map 前端只读）、
  连接级 notice（level / source / replay，能力 `notices`）；前端 `Client.notices`（`05a770a`、`d2a69cb`）。
- **资源管理器与配置管理**（M11）：`runtime/resmgr`（范围 global / tenant / workspace / session，引用计数、空闲回收、上限）；
  `mcp.list` / `test` / `save` / `remove` / `setEnabled`（能力 `mcp`，只写用户级 mcp.toml，带 revision 冲突检查）；
  `workspace.trustPreview` / `workspace.trust`（可选接口 `Truster`，能力 `workspace.trust`）；
  `skills.list` / `skills.setEnabled`（能力 `skills`）；`packages.preview` / `install` / `remove` / `setEnabled`
  （能力 `packages.manage`，只管用户级包）与 `PluginInfo.risks`；`adapters.Changes` / `MCP` / `Skills`、
  `apphost.PreviewPackage` 与 `WorkspaceManager` 的对应方法（`542bbb3`、`b1146b7`、`4bb056d`）。
- **排队与 Plan 模式**（M12）：`session.send {queue}`（能力 `send.queue`，回合结束后一条一回合按顺序执行，重启不丢；
  `SessionSnapshot.queued`、易失事件 `queue.changed`、`session.unqueue`、可选接口 `store.QueueStore`）；
  `session.settings {work_mode}`（execute / plan，能力 `work_mode`），Plan 下隐藏写文件与执行类工具，
  `exit_plan {plan, steps?}` 弹 kind=plan 的计划卡；前端 session store 记排队列表与 workMode（`268378d`、`2f3773b`）。

### 变更

- **前端 sessions 导出 `isChildRow`**，按 origin 判断子会话，与后端 `store.TopLevel` 一致（`2bba75a`）。

### 修复

- **回合中插话在日志里写两次**：步边界经 `mailDirty` 与 Send 唤醒各插一次；新增 `midInserted` 跳过本回合已插入的
  信箱项，插入失败不登记、取消不丢（`a2c79c1`，决策日志 2026-11-20）。

---

## [v0.4.0] - 2026-11-18

> 小版本：从 `v0.3.3` 起。`testdata/api.txt` 只增不删（新增 35 行符号，9 个既有结构体追加字段），
> 无符号删除、无函数签名变化；但若干既有函数的行为变了（见「破坏性变更」），按 07 篇 7.4.1 动 minor。
> 内容是平台账号接入与 Mortise 客户端改进（docs/50 M1–M6）的框架侧部分；应用协议仍是 protocol 2。

### 破坏性变更

> 公开面没有删除或改签名的符号。下面是下游升级后**可能察觉的变化**。

- **9 个结构体追加了字段**：`apphost.AppOptions` / `WorkspaceOptions`（`Platform`）、`wire.Approval`（`CallID`）、
  `wire.ListArgs`（`Unassigned`）、`wire.ModelInfo`（`Label`）、`wire.ModelsListResult`（`Effective`）、
  `wire.SessionSnapshot` / `StateChanged`（`LastEnd`）、`wire.TurnEnded`（`At`）。
  带字段名的字面量不受影响；不带字段名的会编译失败，其中 `Approval.CallID`、`ModelInfo.Label` 插在中间。
- **`projectDenied` 加了 `gateway-adapter.server_url` / `token`，并对用户级插件包也生效**。
  受信项目的 profile 不能再改平台网关地址或写令牌（读取时剥离并提示，项目层 `plugins.set` 拒绝）；
  `~/.tenon/plugins/<名>` 里的端点、凭据、存储位置类配置同样被剥离。这些键能把用户的令牌或密钥带到第三方地址
  （`d6ee0a1`；决策日志 2026-11-18 插件包安全前置）。
- **`plugins.Discover` / `Load` 遇到坏清单改为跳过并提示，不再返回错误**。签名不变。
  以前一个包的清单坏了整个程序起不来；靠返回错误发现坏包的调用方现在拿不到错误（决策日志 2026-11-18）。
- **`Host.Open` 新建会话会记当前工作区与 origin**。签名不变。以前 CLI 建的会话工作区为空，
  网页端、桌面端的缺省列表看不到，别的项目也能打开它（决策日志 2026-11-18）。
- **`turn.ended` 的 `code` 只放错误码**。以前 `FailedReason(err.Error())` 把「CODE: 说明」整串塞进 `code`，
  现在说明在 `message`；按整串匹配 `code` 的客户端要改（决策日志 2026-11-17）。

### 新增

- **平台账号 `appapi.Platform`**（14 个方法：设备码登录、API Key、BYOK 多套配置、邮箱密码注册与登录、
  只读模型目录）及对应的 `platform.*` 命令与 wire 类型，经 `AppOptions.Platform` / `WorkspaceOptions.Platform`
  注入。nil 表示不接平台，状态类命令返回 `Configured=false`，不报错
  （`703cd52`、`c71cd5d`、`d23085b`、`e03e0a2`、`406de37`）。
- **Platform 的可选扩展 `BYOKTester` / `BYOKEditor` / `PlatformConfigurer`**（能力 `byok_test` / `byok_edit` /
  `platform_configure`）与 `AccountStatus.ServerSource`：测连接、按 id 编辑、保存 server 地址。
  做成可选接口，既有实现不会编译失败（决策日志 2026-11-17）。
- **`workspace.reload` 命令、`appapi.Reloader`、`apphost.WorkspaceManager.Reload`**（能力 `reload`）：
  同目录重建运行时，新配置起不来时回落上次配置。改 BYOK、默认模型、登录状态不必重启进程（决策日志 2026-11-17）。
- **模型来源插槽 `slot:model_sources` 与当前生效的模型**：`models.list` 返回 `effective`（模型、提供方、
  凭据来源、由哪项设置决定）与 `ModelInfo.Label`；`Registrar.ConfigSource` 判断某项配置是否显式写了
  （决策日志 2026-11-17）。
- **回合结束原因持久化**：`StateChanged.LastEnd`、`SessionSnapshot.LastEnd`、`TurnEnded.At`，能力 `last_end`。
  `turn.ended` 是易失事件，订阅晚于回合结束时失败原因会丢（决策日志 2026-11-17）。
- **`wire.Approval.CallID`**：对应 `tool_calls[].id`，前端据此把审批挂到对应的工具调用上（决策日志 2026-11-18）。
- **`AccountStatus.Operator` 与 `bind.ReconnectedEvent`**（能力 `reconnect_event`）：桌面端 `SwapAPI` 之后发
  `tenon:reconnected`，前端走与 WebSocket 重连同一条路径，不用干等再整页刷新（决策日志 2026-11-18）。
- **`sessions.list` 的 `unassigned`**（`wire.ListArgs.Unassigned`、可选接口 `store.UnassignedLister`，
  能力 `sessions_unassigned`）：单独列出记工作区之前建的旧会话，不改写数据（决策日志 2026-11-18）。
- **`apphost.RecentWorkspaces`**：桌面端不带 `-dir` 时可以打开上次的工作区，不用自己解析 `workspaces.json`
  （决策日志 2026-11-18）。

### 变更

- **填了模型来源插槽时，缺省模型改在 models 的 `Start` 决定**（配置 > 插槽自动 > `deepseek-chat`）。
  显式配置解析不了时回落并写 `Models.Notice`，不让装配失败。不填插槽时行为不变（决策日志 2026-11-17）。
- **裸模型名命中多处时取层级最低的（最低层只有一个时）**。BYOK、网关常有与内置同名的模型：以前 `Resolve`
  报未知、`Lookup` 按 map 顺序随便取一个，现在结果确定；原来能解析的不变（决策日志 2026-11-17）。

### 修复

- **`bind.Service.SwapAPI` 竞态（D-11）**：换 api 与丢弃旧连接放进同一把锁，连接记下建在哪个 App 上，
  不是当前 App 就重建（决策日志 2026-11-17）。
- **`drive` 直接出错时补发 `turn.ended`**。以前只发内部的 `turn.failed`，客户端只看到 `state_changed: idle`，
  不知道回合为什么停了（决策日志 2026-11-17）。

---

## [v0.3.3] - 2026-11-14

> 补丁：**公开面不变**（`testdata/api.txt` 与 v0.3.2 无差异）。
> 修 `proc.Kill` 的跨平台语义不一致——一个真实缺陷，只在 Linux 上暴露。

### 修复

- **`proc.Kill` 对已经退出的进程不再报错，两个平台语义统一**。
  Unix 侧 `killTree` 原先直接返回 `syscall.Kill` 的错误；进程已经自行退出并被回收时
  是 `ESRCH`（`no such process`）。Windows 侧一直显式吞掉「主进程已退出」。
  后果是同一份代码在 Linux 上会失败、Windows 上不会：
  - `Supervisor.Stop()` 对已经崩溃的插件进程返回错误，调用方以为停止失败；
  - `exec.CommandContext` 的 `Cancel` 回调（`SetTree`）在进程刚退出时触发同一问题。

  现在 `killTree` 把 `ESRCH` 当成功返回 nil（`Kill` 的语义是「确保它结束」，
  它已经结束就达成了目的）；`ESRCH` 之外的真实错误（如 `EPERM` 权限不足）照常返回。
  Windows 侧补注释声明与 Unix 一致，防止将来被改回去。

  **影响面已核**：`proc.Kill` 的其他调用方（`hooks` 的超时 `Cancel`、`mcp` 的 `close`）
  都用 `_ =` 忽略返回值，改语义对它们无影响；只有 `Supervisor.Stop()` 会把错误交给上层。

  **发现途径**：v0.3.2 发版时 CI 的 Go job 挂在 `TestSupervisorStopNoRestart`
  （`supervisor_test.go:57: no such process`），重跑后绿才打的 tag。当时只记录了现象
  （16 篇 D8），随后单独定位并修掉。触发窗口是微秒级——插件进程恰好 `Stop()` 取
  `s.cmd` 之后、`Kill` 执行之前完成退出并被回收——本地 50 次探针 0 次复现，
  CI 高负载才撞上。

### 新增（测试）

- `modules/internal/proc/kill_exited_test.go`：
  - `TestKillAlreadyExited`：先 `Wait` 到进程结束再 `Kill`，必须返回 nil；
  - `TestKillTwice`：连杀两次，第二次进程已不在仍须 nil。这条**不依赖 `ESRCH`
    的具体错误值**，Windows 上命中「主进程已退出」、Unix 上命中 `ESRCH`，
    两个平台都必须通过——正是本次要统一的语义。
- `modules/extend/extproc/supervisor_test.go`：
  - `TestSupervisorStopAfterCrash`：把原来「靠赛跑才暴露」的场景改成确定性场景
    （显式等进程崩溃再 `Stop`）；
  - `TestSupervisorStopTwice`：重复 `Stop` 幂等。

---

## [v0.3.2] - 2026-11-14

> 补丁：公开面**新增** 5 个符号（`wire.DeclNode` / `DeclAction` / `DeclNodeTypes` /
> `DeclActionKinds` / `ValidateView`），无删除、无签名变更。修 `[[ui]]` 形状契约、
> 把它的定义收归一处、并补上协议边界校验。

### 修复

- **`[[ui]]` 声明式视图契约的四处字段名与渲染器不一致**。初版（`7c48b50`）是渲染器
  迁出之后凭描述转写的，写成了 `code.text`、`keyValue.keyValue`、`button.text` /
  `link.text`；应用侧渲染器（Mortise `client/web/src/ui/declarative.tsx`）实际读的是
  `code`、`rows`、`label`。照契约写出的插件视图在应用里会渲染成**空代码块、无文字的按钮**。
  这类错误此前无法被发现：`UISlot.View` 是 `json.RawMessage`，框架只校验大小与顶层
  `type`，`DeclNode` 在框架里没有任何反序列化点。现在契约按渲染器实现逐字段对齐，
  并写清三处「同一 JSON 字段两种语义」（`label` / `rows` / `value`）；
  `badge` 的 tone 词表（`neutral/accent/success/danger/warning`）与 `text` 的
  （`default/muted/danger/success`）分开写明；`button.variant` 补上 `ghost` / `outline`。

### 变更（架构：契约收归一处，与框架既有做法一致）

- **声明式视图的形状从 `runtime/pkgs` 移到 `appapi/wire/declarative.go`**。
  原先 `pkgs` 里有一份 `DeclNode`，而框架里**所有**线上类型（`Entry`、`UISlot`……）
  都由 `appapi/wire` 定义、经 `tsgen` 生成到 `web/src/wire.gen.ts`——视图是
  `UISlot.View` 的载荷，属于线上类型，之前是唯一的例外。这个例外正是错误的来源：
  `pkgs` 属 `runtime/`，依赖规则禁止它 import `appapi`，所以它只能**复制**一份形状，
  而复制品没有任何手段与权威定义校验。
  现在：
  - 形状只在 `wire` 定义一处，一张 `declKinds` 表同时驱动**校验、TS 类型生成、文档**；
  - `pkgs` 只做清单层校验（大小、顶层 `type`、id/slot、`data.cmd` 只读），不再知道节点形状；
  - `runtime/pkgs/contract_ownership_test.go` 钉住「本包不得再定义这些类型」，
    防止有人重新复制一份（变异验证：加回 `type DeclNode struct` 立刻红）。
- **协议边界补上视图校验**：`adapters/plugins` 加载插件包时调 `wire.ValidateView`，
  按 `declKinds` 检查必填字段、`action.kind`、递归子节点。未知 `type` **不报错**
  （渲染器显示占位，前向兼容优先）。此前这类错误要等到界面上渲染成空白才被发现。
- **TS 类型由同一张表生成**：`wire.gen.ts` 新增 `DeclNode` / `DeclAction` 可辨识联合，
  `UISlot.view` 从 `unknown` 收窄为 `DeclNode | DeclNode[]`（Go 侧仍是 `json.RawMessage`：
  视图可能是单节点或数组，且要原样透传给前端做占位替换）。

### 新增

- **`appapi/entry_boundary_test.go`**：入口无关约束测试（19 篇第五节承诺的那条）。
  三条规则：`appapi` 与 `appapi/wire` 不得 import 外壳与装配层；非测试源码不得出现
  `cli` / `desktop` / `webhost` / `tui` / `gui` 字面量；不得读 `os.Args`。
  核心不知道自己在被谁用，这条线要靠测试守，不能靠自觉。
- **`appapi/wire/declarative_test.go`**：契约护栏。表引用的字段必须真的在 `DeclNode` 上；
  校验器按表工作（必填缺失报错、未知节点放行、历史错误写法要拒）；生成的 TS 与表一致。
- **`runtime/pkgs/contract_ownership_test.go`**：界面契约只在 `appapi/wire` 定义一处。

### 说明

- `DeclNodeTypes()` / `DeclActionKinds()` 是函数不是 `var`：返回副本，调用方改不动契约。
- 应用侧（Mortise `client/web`）因 L2 层不得 import 协议客户端，保留一份结构等价的
  `DeclNode` 声明，并用**编译期双向可赋值断言**（`src/shell/declarative-conformance.ts`）
  与生成的类型绑定：任一边漂移，`tsc` 立刻失败。

---

## [v0.3.1] - 2026-11-13（**未单独发布**，内容并入 `v0.3.2`）

> 补丁：公开面不变，修 v0.3.0 的一个正确性缺陷。从 `v0.3.0` 起。
>
> **2026-11-14 注**：这一段写进 CHANGELOG 后没有单独打 tag，修复提交 `6708e0c`
> 直接进了 `main`，随后与 `v0.3.2` 的内容一起发布。
> 所以 `v0.3.1` 这个版本号**不存在于 tag 列表里**——想拿这个修复请用 `v0.3.2` 及以上。
> 保留这一段是为了说明「`v0.3.0` 有个缺陷、`6708e0c` 修了它」这段历史。

### 修复

- **旧库并入的类型断言打回存储句柄**。v0.3.0 在 `DB()` 的返回值（`store.Store`）上
  断言 `LegacyImporter`，而实现方把 `Import` / `Path` 写在登记为 `service:db` 的句柄上。
  断言失败被当成「存储插件不支持并入」静默跳过，项目里的旧会话库从不并入用户级库。
  现在断言打在句柄上；`apphost/legacy_test.go` 用假句柄钉住断言位置，打错位置测试会失败。

---

## [v0.3.0] - 2026-11-13

> 小版本：公开面有删除，按 07 篇 7.4.1 动 minor。从 `v0.2.2` 起。

### 破坏性变更

- **删除 `modules/storage/sqlite` 与 `modules/storage/store-sqlite` 两个包**。
  SQLite 实现迁出框架，由产品在自己的仓库里提供存储插件并在入口包空导入。
  框架 `go.mod` 不再依赖 `modernc.org/sqlite`。
- **`apphost.Start` 不再自带存储插件**。按 profile 装配时，调用方必须自己登记一个
  提供 `service:db` 的组件，否则报「装配: 没有提供 service:db 的存储组件」。
  SDK 路径不受影响：`tenon.WithStore` 照旧注入。
- **`tenontest.Stores()` 只返回内存实现**。用它跑多后端验收的测试少一个后端。

### 新增

- **`apphost.LegacyImporter` / `LegacyImportResult`**：旧库并入改为接口，
  实现由产品的存储插件提供。`apphost` 不再直接打开 SQLite 文件。

### 变更

- 框架测试全部改用 `memstore`。`workgroup` 旧表搬迁的两处测试改用标准库
  `database/sql` 加自注册内存驱动，不再依赖 SQLite 驱动。
- `runtime/assemble/deps_test.go` 删掉为 SQLite 开的两个例外。
- `examples/web-server` 改用内存存储（示例不需要持久化）。

### 修复

- **`appapi` 的跨进程轮询间隔不再是包级变量**。原先 `PollInterval` 被测试改写时，
  上一个测试还没退出的订阅协程仍在读它，`-race` 下 `TestConnPollsOtherProcess` 失败。
  轮询间隔与背压阈值改为连接自己的字段，生产缺省值不变。

---

## [v0.2.2] - 2026-11-13

> 补丁版：**Go 侧公开面不变**（`testdata/api.txt` 无差异）。标准组件不再依赖 SQL 出口。

### 变更

- **`workgroup` 投递账改走集合**：`p_workgroup_runs` 改为集合 `workgroup.runs`
  （固定分区 `runs`、索引 `state`、成员 id 作 key）。`workgroup` 不再声明
  `Requires{SQL: true}`，`service:sql` 降为可选依赖，只用于把 v0.2.x 已发布库里的
  旧表搬进集合后删除；存储没有 SQL 出口（如内存实现）时跳过导入，不阻塞装配。
- **SDK 不再因存储没有 SQL 出口而悄悄去掉 `workgroup`**（`tenon.go` 的
  `resolveComponents`）。任何实现了 `store.Store` 的存储都能装起全部标准插件，
  不必再实现 `DB() *sql.DB`。

### 修复

- 无。

---

## [v0.2.1] - 2026-11-13

> 补丁版：**Go 侧公开面不变**（`testdata/api.txt` 无差异），只修文案、补契约、调整前端分层。
> 从 `v0.2.0` 起 13 个提交。
>
> **前端有破坏性变更**：包名 `@tenon/web` → `@tenon/client`，界面代码移出框架。
> 前端不在 Go 的公开面承诺里（07 7.1 以 `testdata/api.txt` 为准），所以按 patch 发；
> 但用前端的产品必须同步改依赖名与 import。

### 破坏性变更（前端）

- **包名 `@tenon/web` → `@tenon/client`**：框架不再提供界面代码，只留协议客户端。
  - 框架侧 16981 行 → 2074 行；L1 hooks / L2 组件库 / L3 工作台**移到产品仓库**。
  - `exports` 从 5 个入口收成 1 个：只剩 `"."`（原 `./client` 的内容，且不再有 `client/` 子目录）。
  - 删掉只给应用用的 `web/embed.go`、`web/vite.config.ts`、`web/index.html`、`web/public`、
    `web/scripts`。`examples/web-server` 的 `web.Config.Static` 改为不传（界面由应用提供）。
  - 为什么：界面（布局、组件、快捷键）是产品决策，放在框架里是负担；但协议客户端
    是 `appapi/wire` 的运行时对应物，留着才能验证「快照 + 游标订阅能还原状态」。
    详见 `web/README.md`。

### 新增

- **`runtime/pkgs/declarative.go`**：`[[ui]]` 段声明式视图的形状契约——`DeclNode`
  （15 种节点：stack/row/text/markdown/badge/code/diff/list/table/keyValue/progress/
  button/link/form/divider）与 `DeclAction`（4 种动作：call/openPanel/insert/respond）。
  原先 `UISlot.View` 是 `json.RawMessage`，只校验大小不校验形状；前端迁出后形状只在
  产品仓库的渲染器里，框架的扩展点会变成「有定义、无约束」。补这份定义让第三方插件
  与渲染器实现者都有据可依。

### 修复

- **信任提示里的目录名硬编码**：`apphost/trust.go` 写死「项目无 **.tenon** 配置」，
  而产品（如 mortise）的目录是 `.mortise`，用户按提示找不到目录。改用 `appid.DirName()`。
- **子会话继承父会话的 trace**：`spawn`（子智能体、工作组成员）投任务时带上父会话的 trace，
  `explain <trace>` 现在能看到一次任务经过的所有子会话。实现上 `session_inbox` 加 `trace` 列
  （迁移 v16，有默认值），所以**跨进程重启后链路仍然完整**。普通 `Send` 行为不变
  （同一会话连发两条消息仍是两个独立任务，不共用 trace）。

### 文档

- 新增 `02 - 开发管理/19 - 框架侧交付与验收交接`：对产品仓库的交接记录。
- `00 - 索引` 开头加「框架与产品」分工说明，避免两个仓库的文档混看。
- `web/README.md` 重写：说明为什么框架只留协议客户端。
- 修 9 处失效路径引用（`runtime/store/sqlite/*` 等第 3 步搬家后留下的）、
  `StampOutbound` 注释指向不存在的函数。

### 内部（不影响使用方）

- `web/` 的 `pnpm-lock.yaml` 重新生成（旧 lock 还是 16981 行时期的，含已删的 React / vite）。
- `web/src/client/*` 上移到 `web/src/`，去掉无意义的 `client/` 子目录。

---

## [v0.2.0] - 2026-11-13

> 本版含**破坏性变更**（公开面 10 处删除），按 semver 动 minor。
> 从 `v0.1.2` 起 138 个提交；破坏性变更清单见下节，逐条都有替代方案。

### 破坏性变更

- **根包删 `MemoryStore()` / `SQLiteStore(path)`**。存储实现改为按需引入：
  `runtime/store/memstore.MemoryStore()`、`modules/storage/sqlite.SQLiteStore(ctx, path)`。
  理由：`import tenon` 不该把 SQLite 驱动编进程序（内核与 I/O 分离第 1 步）。
  注意新签名多一个 `ctx`，不再内部用 `context.Background()`。
- **删守卫规则体系**：`tenon.GuardRule`、`tenon.GuardToolCall`、`Registrar.Guard`。
  核查发现该机制在生产代码里**零登记、整套空转**（`GuardRules()` 恒空 →
  `evalGuard` 恒 `Abstain` → `toolGuard` 恒 `false`），已并入 `WrapGuard` 判定区。
  替代：组件在 `Setup` 里用 `component.WrapGuard(cx, 点位, 名字, 判定函数)` 登记。
- **`GuardRequest` 字段 7 → 3**：只剩 `Point`、`Envelope`、`Agent`。
  删掉的 `Tool` / `Args` / `Risk` / `Model` 在剩余两个点位（`GuardDeliver`、
  `GuardSessionOpen`）上都没有读取方。
- **删 `LayerEntry`、`tenon.PointLayer`、`ModelHub.AddLayer`**。会话层已拆掉，
  四类扩展各归其位：贡献走 `RegisterAt`，拦截走 `Wrap`，决策走 `WrapGuard`，
  通知走 `Ready` / `AfterTurn` / `Delete`。会话构造后的初始化改走 `PointSessionInit`。

### 新增（协议与前端）

- **`appapi/wire.ModeInfo` 加 `Short` 字段**（权限档位简称）：工具栏与档位菜单显示简称，
  完整标签放悬停提示与菜单描述。前端同步（05 篇 F14）。这是加字段，不升协议号。

### 新增

- **T4b–T4f**：持久事件、资源与订阅、插件包带定义、小组（群聊）模块、
  多人会话与权限收尾（hop 可配、control 触发者放行、按人分轮、预算记账与挂起、
  有效权限含租户/用户上限并按本轮触发者重解）。
- **T5a–T5c**：常驻定义（`resident`）、定时与外部事件入口（`events` 组件）、
  模型判断类匹配器（`ModelMatcher` + `modelmatch` 组件）。
- **T6a–T6b**：`remote:` 地址与 Agent Card、HTTP 出站客户端与入站 handler、
  跨机器事件续读；扩展进程 JSON-RPC 2.0 协议、崩溃退避重启、stdio 回桥、
  工具/匹配器/资源类型/渲染器桥接。
- **04 4.3 六个中间件点位全部落地**：Deliver、ToolCall、SessionOpen、Turn、
  Context、ModelCall，统一用 `Middleware[Req,Resp]` + `MwPoint` + `Wrap` + `Chain`。
- **判定区与决策服务原语**：`WrapGuard`（纯谓词并行 reduce）+ `Authorizer`。
- **`tenon.WithLayeredConfig`**：部署期配置来源抽象。应用可从数据库或远程提供配置，
  也能只用 Go 值、零文件运行。文件实现在 `adapters/configfile`，不进内核。
- **`tenon.WithPackages`**、`transport/web` 的 `RemoteClient` / `RemoteHandler` /
  `RemoteEventsHandler`。

### 变更

- **内核与 I/O 分离六步全部落地**：`runtime/` 不再引用 `net/http`、`modernc.org/sqlite`；
  `import tenon` 不再带入 SQLite 驱动。允许名单从 18 条缩到 7 条，每条都有理由。
- **SQLite 实现搬到 `modules/storage/sqlite`**（不是 `adapters/`：标准模块不许引用
  `adapters/`，照搬会让依赖规则测试失败）。
- **`agentdef.DirSource` 改吃 `fs.FS`**：目录由调用方给，内核不再自己扫。
- **profile 读写搬到 `adapters/profile`**；插件包扫描搬到 `adapters/plugins`。
- **嵌入场景缺省不再读 `~/.tenon/hooks.toml` 与 `~/.tenon/permissions.toml`**
  （有意的行为变化）：嵌进别的软件的智能体不该悄悄吃掉开发者个人目录的配置。
  要文件配置的嵌入方显式传 `WithLayeredConfig`；`apphost` 自己接上，独立运行行为不变。
- **`hooks` 的 `Setup` 不再自己拼路径、判断受信**，改从配置层取；脱敏跟来源走。
- **`Turn.Resumed` 改为显式传参**，不再读 `ag.Pending()` 的时序副作用。
- **`Host` 包拆分**：`host.go` 1369 → 414 行，actor 独立成文件。

### 修复

- **`group` 组件在「存储由插件提供」时启动失败**：`Setup` 里就取 `DBHandle.DB()`，
  而该句柄在 `Start` 之前返回 nil，于是 `Start` 里 `New(...)` 报「缺少依赖」。
  走 `apphost` 必然踩到。改为 `Setup` 只存句柄、`Start` 里取，与 `workgroup` 对齐。
- **`WrapGuard` 类型断言注释说假话**：原注释称「点位与 Req 类型不符是编译错误」，
  实际能编译、能生效、只是拿到零值 req（比不判更危险）。改为如实说明 + 类型不符
  退化为 `Abstain`。
- **删掉空转的延迟显露机制**：`Deferred` / `tool_search` / `Catalog` / `TakePending` /
  `ConfigPatch.AddTools` 整条链生产不可达（预算恒 0），设计依据也只在归档里。
  按「能删就删」整套删除，净减约 100 行。
- 修 `TestFanoutAcceptance` 的异步事件落库竞态。
- 修 `TestShellBackgroundJob` 的脆弱点（不假定 job 编号、给启动留余量）。
- **`Host` 关闭后不再起后台派发**（`Host.Close()`，`tenon.App.Close()` 已接上）：
  派发协程用 `context.Background()`，不受调用方 context 约束，关存储后仍会访问数据库。
  CI 上偶发的临时目录清理失败（`directory not empty`）就是它。
- **`shell` 的 `WaitDelay` 2 秒 → 10 秒**：进程退出但子进程占着管道时，2 秒不够读完尾部输出，
  表现为「已结束但输出不全」。
- **`job_output` 增量读不再吞掉残缺 ANSI 序列后的文本**：切点落在转义序列中间时，
  原实现会把后续正常文本当成序列参数丢掉；改为回退读偏移、等序列闭合。
- **交互登记与等待者挂载顺序**：原先先落库、后挂等待通道，中间窗口里到达的回答会把交互
  误判成「上次进程留下的」并标成 `voided`。改为落库前挂通道。

### 内部（不影响使用方）

- 结构性问题治理两轮：18 项已修、1 项撤项、5 项明确不做。详见
  [17 - 结构性问题治理方案](<docs/02 - 开发管理/17 - 结构性问题扫描.md>)。
- 质量五项：删重复工具函数、补 17 个包级注释、拆 `tenon.go` 的 `build`、
  补 73 个导出符号的文档注释、拆 `host` 包。
- 测试支持 `-count>1`（恢复「连跑多次查 flake」的能力）。

---

## [v0.1.2] - 2026-11-09

### 新增

- **应用身份可设**：`tenon.SetAppID(AppID)` / `tenon.CurrentAppID()`，
  统一程序名、数据目录与环境变量前缀（原来散在 `appid` 包里各写各的）。

---

## [v0.1.1] - 2026-11-09

### 变更

- CI 增加文件名检查：仓库里的文件名只用 Go 模块接受的字符。

### 说明

- 这是**首个可用版本**。`v0.1.0` 因文档文件名含全角标点，Go 模块 zip 不接受，
  `go get` 下载不了，已作废并在 `go.mod` 里 `retract`。

---

## [v0.1.0] - 2026-11-09（已作废）

### 说明

- 框架独立成仓库的第一个 tag：模块路径改为 `github.com/Sevyn17/tenon`，
  `git filter-repo` 把 `framework/` 提到仓库根。
- **已 `retract`**：文档文件名含全角标点导致 `go get` 失败。不要使用。

---

## 说明

- **v0 期间**：公开面可以改，但每次改都要过快照（`testdata/api.txt`）、写决策日志，
  并在本文件里记「破坏性变更」。v0 不是「可以随便改」的意思——下游看得到的是 tag。
- **v1 起**：小版本只加不删、不改含义；不兼容改动只在大版本，大版本换模块路径（`…/v2`）。
- 详细规则见 [07 - SDK 接口](<docs/01 - 设计文档/框架设计/07 - SDK 接口.md>) 7.4 / 7.4.1。
- 每个版本的完整提交列表：`git log <上个tag>..<tag> --oneline`。

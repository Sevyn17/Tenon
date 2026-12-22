# 22 Mortise 主线接入与候选复验交接

> 2026-12-22 · **可以开始隔离复验，不能据此升级产品或宣布验收。** 本文可独立转交。产品路径均相对 Mortise 仓库，行号对应核对点；Tenon 路径另标。

**给 Mortise 主线**：请在同一产品提交上建两份独立检出，先跑正式版 A，再跑固定提交 B。先复现文件还原结果未知和 SQLite 截断预览两个问题，再补游标、分叉及重连回归。按第 6 节回填修复前后的证据。不要覆盖现有联调目录、放宽正式门禁、把候选伪版本合入主线或使用客户数据。产品改动由 Mortise 自己评审。

## 1. 固定比较对象

- Mortise 核对点：`4ab57537b179516abd9585578f8c759548c3f7e6`。开始前重查远端主线。如果移动，记录差异，将两组一起切到新基线；若锁版或实现已变，先重新判定风险，不要降级覆盖。
- `client/go.mod`、`client/go.sum` 已锁 `github.com/Sevyn17/tenon@v0.8.0`，**无需重复升级到 A**。`go.work` 将该版本替换到 `./.tenon`，`client/web/package.json` 与 `client/web/pnpm-lock.yaml` 使用 `link:../../.tenon/web`。联调通过不能证明按锁消费可用；Web 自身包版本也不能标识 SDK 来源。

| 核对项 | A：已发布对照 | B：未发布修复快照 |
|---|---|---|
| 版本 | `v0.8.0` | `v0.8.1-0.20261221162436-e7f366bb7118` |
| 源提交 | `158501325f57bf903a2ea8740aac8604a8cef71b` | `e7f366bb711865ec8a84c9def10438b821903e30` |
| Sum | `h1:IOyLk3G9d6H6hbI8A/m0OSvALScUZqIqlpi+m6KSEiY=` | `h1:4Q8AI3tymXrkrBrBpQPWWAvqp9tSTzrbM4iWNT9j9mA=` |
| GoModSum | `h1:rdHTV/vpdNypi//+F84PkeCx8D83NRZLgDAFy/et5/g=` | `h1:xoR2g1N7kNzUuf368opiNzm4RnQgqRaNfjoiiuGgTXE=` |

A 核的是附注标签解引用后的提交。B 不是新标签，不用 `main`、`latest` 或推测的下一版本代替。即使仅改文档，模块内容和校验和也可能变化。Tenon 已验证 B 的框架回归、独立 Go 消费和同源 Web 客户端；**本次交接未运行 Mortise、SQLite、桌面或真实模型**。

## 2. 建立可复查的 A/B 环境

1. 两组使用全新检出、独立临时用户目录、Go 模块缓存、产品数据目录、临时 SQLite 与一次性样例工程。禁用真实服务和外部写入。拒绝已有 `.tenon`（含失效链接）；不运行 `scripts/link-tenon.*`，不复用旧 `node_modules` 或在用的桌面实例。记录 OS、Go、Node、pnpm（产品 CI 为 9.15.9）版本。
2. **A**：在产品根目录原样运行 `node scripts/check-locked-client.mjs`。脚本硬校验正式标签、版本、两项和、工作区声明、实际模块与 Web 入口，跑 Web 类型/构建、Go 全量与 Windows 构建；它不跑 Web 单测或原生验收，退出会移除临时链接。补测时在独立环境按同一来源重建链接，不要退回相邻仓库。
3. **B**：单独的候选任务，不要直接改 A 的常量或跳过断言。仿照产品脚本使用独立空 `GOMODCACHE`、临时 `HOME/USERPROFILE` 和 `MORTISE_HOME/TENON_HOME`，清除联调覆盖。只禁止 Tenon 的 `replace`，保留产品原有的 `mortise.local/server/proto => ../server/proto`。以下命令在 **B 的 `client/`** 执行，每步非零即停：

```powershell
$env:GOWORK = 'off'
$sdk = 'github.com/Sevyn17/tenon'
$commit = 'e7f366bb711865ec8a84c9def10438b821903e30'
$version = 'v0.8.1-0.20261221162436-e7f366bb7118'
go mod download -json "$sdk@$commit"
```

先验证下载的 `Path`、`Version`、`Origin.Hash` 和两项和；代理未给出来源时需从可信源独立核实精确提交，不能只认短哈希。确认一致才继续：

```powershell
go mod edit "-require=$sdk@$version"
go mod download -json "$sdk@$version"
go list -mod=readonly -m -json $sdk
go mod verify
git diff -- go.mod go.sum ../go.work web/package.json web/pnpm-lock.yaml
```

只允许 B 的临时副本写入候选依赖与必要校验和。核对选中版本、两项和、无 `Replace`、下载与选中 `Dir` 真实路径相同，`go.sum` 含两条对应记录。保持工作区关闭，不用 `go work sync` 或全仓升级抹平差异。记录这份临时锁；后续只读运行，结束后不得漂移。

4. **同源 Web**：仅在独立检出根临时创建 `.tenon` 目录链接（Windows junction）指向本组 `go list` 选中的模块目录，不能指向其 `web` 子目录。在 `client/web/` 冻结安装后，用从该目录的 `package.json` 创建的 `createRequire` 解析入口，取两边 `realpath` 后必须满足 `resolve("@tenon/client") == <选中模块>/web/src/index.ts`。链接有效期间完成：

```text
pnpm install --frozen-lockfile --ignore-scripts --package-import-method=copy --config.enableGlobalVirtualStore=false
pnpm run typecheck
pnpm test
pnpm run build
```

5. **构建核实**：行为复验后沿用锁版脚本的 Windows amd64、`CGO_ENABLED=0`、`-tags production`，输出到临时目录。用 `go version -m -json <临时程序>` 确认 `client/desktop` 嵌入的 Tenon 版本、Sum、无替换；再执行 `go mod verify` 和依赖差异检查。只解除本次创建且仍指向选中目录的链接，不删除链接目标，不安装、不替换现有程序。

## 3. 先处理两个阻断项

以下是**源码对照发现的风险**，不是声称产品测试已失败。先在未改业务代码的 B 上取基线，再在 B 的修复副本上复跑；不可因 A 没有新契约而降低 B 的要求。`host.ErrRewindUnknown`、`prompt.Coding` 是 B 的 API，引用它们的代码与测试不能直接放进 A。

### P0-1　回退已提交但回执丢失，文件不能自动反向还原

`client/modules/changes/ext.go:282` 的 `rewindCmd` 在 `rewindDo` 报错后调用 `done.Undo()`。若对话实际已截断而 Tenon 不能确认结果，把磁盘再写回就会使文件与会话分离。先区分三种结果，再决定是否补偿：

| 结果 | 产品行为 | 必验断言 |
|---|---|---|
| 明确拒绝且可确认未提交 | 若已还原文件，安全撤回文件改动；补偿失败单独报警 | 原历史、文件和变更状态一致，未发回退事件；仅改主题、重开仍保持原历史 |
| 已确认提交（含丢回执后证据充分） | 保持还原后的文件并提交变更状态；额外状态记录失败给出明确警告 | 仅保留第 2 轮起点之前的记录，尾 ID 正确，边界起待回信失效，回退事件仅一次 |
| 无法确认（含包装后的 `host.ErrRewindUnknown`） | 在通用错误补偿前用 `errors.Is` 区分；保留 `conflict` 和 `details.reason=rewind_unknown`。提示“回退结果待核对”，停止自动写入 | 不自动 Undo、不盲目标记成功、不重发或换新游标续写。刷新并比对日志尾、游标、事件、文件和变更状态；证据不足保持待核对，由用户明确决定 |

区分两个夹具：Tenon 三轮纯文本六条，拒绝后仍六条，成功后两条；Mortise 的 `twoWrites()` 是两轮带工具记录，按真实回合边界断言前缀，`a.txt` 明确拒绝后应为 `v2`，确认成功后应为 `v1`。注入测试不能替代临时 SQLite 的落盘与重启复验。

在 `client/modules/changes/commit_test.go:53` 的 `rewindDo` 注入点，保留原“截断拒绝”“截断成功但状态保存失败”用例，补“先调用真实截断成功，再返回包装的 unknown”和“证据不足，无法证明是否落盘”。同时检查协议错误、界面提示、调用次数及重启后结果，不能只测返回文案。不要把普通 `stale` 和结果未知混为一谈。

### P0-2　SQLite 截断后预览必须与真实历史一致

`client/store-sqlite/sqlitedb/session_store.go:244` 的 `CASE WHEN ? = '' THEN preview ELSE ? END` 对空预览一律保留旧值。普通更新的空预览应保留，但 `TruncateFrom != nil` 时必须写入重算结果，即使为空。截到零时会话和列表预览、`LastEntryID` 均为空，日志长度为零。不能改成所有空值都清空。

在 B 的 `client/` 用 `client/store-sqlite/sqlitedb/conformance_test.go` 已接入的 `storetest.Run` 执行：

```text
go test -mod=readonly -count=1 -v -run '^TestConformance$/^RewindTransaction$' ./store-sqlite/sqlitedb
go test -mod=readonly -count=1 -v -run '^TestConformance$' ./store-sqlite/sqlitedb
```

必须看见 `TestConformance/RewindTransaction` 实际 RUN 和 PASS；A 没有此子项，写“不适用”，不能以零匹配作为通过。对照 Tenon `runtime/store/storetest/storetest.go:142`。在提交、待回信作废处分别注入拒绝，核对事务回滚及重新打开后的读数；覆盖跨摘要截断、截在非空尾、清零、普通空更新。按 `client/store-sqlite/sqlitedb/substore.go:21` 只通过事务视图读写，提交成功后再通知一次，回滚不能发通知。

## 4. 接入层与真实行为

| 项目 | 复现与通过条件 |
|---|---|
| 游标保护 | 核查 `client/web/src/shell/changes.tsx:121`、`client/web/src/shell/turn-actions.ts:65`、`client/mortise/changes_cmd.go:287`。当前相关调用未带 `if_cursor`，`client/proto/changes.go:119` 已有字段。将用户确认时所见历史的游标贯穿普通回退和带文件回退；还原文件前先核对，提交仍用同一值。确认后让另一输入提交并等到空闲，再用旧游标应返回 `conflict / stale`（执行中可能先报 `not_idle`）。保留新内容，重新确认，不能静默换游标重试。 |
| 分叉与重试 | 检查 `client/web/src/shell/turn-actions.ts:86` 及 `client/web/src/shell/builtin/core.tsx:208`。每次用户意图生成一个稳定 `client_id`；同次重发复用原来源、目标、切点、类型、游标和键。断线丢响应后，即便来源已回退，仍应返回原目标；针对同一已存在目标，同键改切点等参数应冲突。未传 `to` 时目标由来源与键派生，不保证换来源或换目标仍去重。新意图用新键，首次初始化失败无假成功。 |
| Web 回归 | 补 `client/web/src/shell/builtin/workpanels-changes.test.tsx` 和 `client/web/src/shell/turn-actions.test.ts`。交换订阅应答与 `synced` 到达顺序、插入旧订阅迟到事件和重复断线；当前订阅成功且回放完成后才判断是否重投。已入库插话不重复，来源不明不重投，回退后旧分页不回填。现有 5 处 `wire.SubscribeArgs` 已具名；新增 `wire.CursorRef`、`wire.SubscribeArgs` 调用继续用具名字段，兼容可选 `SubscriptionID`。 |
| 会话与接管 | 冷开、关闭后重开、存在待投递信件时快速关开；旧执行者在被接管后不能覆盖新设置。目录、配置和检查点提交失败后重开不漂移。开轮前显式取消与上下文取消都不调用工具，下一轮正常；挂起或拒绝不误报已接收，空答和纯工具轮不复用旧答。 |
| 模型与长对话 | 先用脚本模型。B 的框架默认提示为中性。产品主角色已由 `client/product/agents/platform/main/agent.toml` 指向 `@AGENT.md`，先验证仍生效；只有需要额外的框架编程提示时才显式设置 `tenon.WithConfig("prompt", map[string]any{"text": prompt.Coding})`，不批量重写旧会话。核对最终请求、摘要边界与工具组、单次输入超限停止、删除重建后旧压缩任务不污染新会话。执行中的外部写入结果未知时不得自动重做。 |

## 5. 验收顺序与停止条件

在隔离环境的 `client/` 执行，逐条记录退出码及实际执行用例：

```text
go test -mod=readonly -count=1 -p=2 ./store-sqlite/... ./modules/changes ./mortise
go test -mod=readonly -count=1 -p=2 ./... ./testdata/vendor-e2e
```

- 来源、校验和、实际 Web 入口不符，或 A 基线失败：停止比较，先修复环境或报告基线问题。候选暴露断言失败时保留失败证据和修复差异，不把首次失败覆盖成全绿。
- 预览、回退补偿、并发保护、重投任一不符，或存在未解释的数据差异：停止推广。SQLite、Web、构建通过后再由产品负责人安排隔离桌面复验。构建成功不等于启动、重连、文件和重启验收成功。
- B 全通过也只是候选可用。Tenon 另行决策正式版本并提供新标签、提交及两项和；Mortise 另起锁版变更，同步 `client/go.mod`、`client/go.sum`、`go.work`、正式门禁常量和断言，复核 Web 声明与锁文件（链接文本不变时记录同源证明，不制造空改动）。从干净检出重跑正式门禁和行为矩阵，不能移用 B 的校验和。
- 本任务不授权调用付费模型、外部 MCP、发布、部署、替换桌面程序或迁移用户数据。真实供应商和真机结果单独记录，不用模拟通过代替。

## 6. 交回 Tenon 的最小记录

| 字段 | 请填写 |
|---|---|
| 基线 | Mortise SHA、A/B 精确版本与提交、两项和、工具链、OS、临时库方案 |
| 同源证明 | Go 选中模块、无替换、Web 解析入口与模块一致、二进制模块信息、锁文件前后差异 |
| 两个阻断项 | B 原样结果 → 最小复现 → 修复提交 → 复跑结果；截断前后长度、尾 ID、预览、事件数、回信、文件与变更状态 |
| 其余验证 | 各项 A / B / 修复后分别填通过、失败、未跑或不适用并说明原因；附命令、退出码、脱敏证据位置 |
| 决策 | 产品侧待办、需要 Tenon 处理的最小反例、是否可进入正式锁版复验、未验证边界与负责人 |

仅提供合成样例和脱敏证据，不附客户会话、文件正文、凭据或环境变量全集。若需框架侧定位，参照 Tenon `docs/02 - 开发管理/21 - 可演化智能体运行时实施方案.md` 与 `runtime/host/rewind_acceptance_test.go`。

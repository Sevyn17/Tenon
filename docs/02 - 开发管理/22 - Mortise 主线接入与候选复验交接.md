# 22 Mortise 主线接入与候选复验交接

> 2026-12-22 · **候选 E 不放行。** 正式标签仍是 `v0.8.0`。下一版目标为 `v0.9.0`，不是伪版本前缀所示的 `v0.8.1`。协议号仍为 2；新增公开字段、宿主关闭和同步投递行为变化按 minor 处理。产品路径相对 Mortise 仓库，行号对应核对点。

**给 Mortise 主线**：先处理回退时可能截掉新输入、错误撤销文件还原的问题，再核对 SQLite 预览和手动派发测试。在隔离检出交回修复前后证据（第 6 节）。正式依赖暂不改，不放宽锁版检查，不使用客户数据。Tenon 负责框架契约和发版；产品改动由 Mortise 自己评审。

### T12 正常重载误报积压（与 T46 同候选复验，未发版）

- **接入**：候选 I 已通过原 T29 三组，但不放行。下一候选包含 T29（`cfc62c2`）、T46（`17ab9df`）和 T12。请从远端冷下载，对照完整 SHA、伪版本和双和，Web 必须取同提交 `web/src/index.ts`，不能沿用 I。`RuntimeManager` 配合原 `OnRebuild → SwapAPI` 即可，保留扩展回退登记。正式锁暂不动。
- **修正最小用例**：在旧 `Bus.Close()` 前调用 `finish := app.BeginRebuild()`，关闭后确认订阅清空、连接未关、没有误发 `lagged`；模拟接管完成调用 `finish(true)`。不调 `BeginRebuild` 的直接关总线仍应收到 `lagged`。失败对照传 `false`，应有重连或重启提示。见[订阅与在途读取](../../appapi/rebuild_test.go)、[真实管理器与绑定](../../apphost/rebuild_test.go)、[加载代次](../../web/src/session.test.ts)。
- **读取边界**：退役后的会话加载冲突见[协议 10.2.3、10.7](<../01 - 设计文档/06 - 应用协议契约.md>)。不取消已经发生的副作用，不自动重发回退；独立发起的 `session.followups`（T48）另验。
- **产品待验**：原生回退并重开 6 组、空闲连续重载 10 次、设置入口 1 次。核对旧代误报、误补读、错误横幅均为零，重连后快照及订阅恢复；保留真背压、断连、明确冲突与结果未知对照。再跑下述 T46/T29、SQLite 和同源锁版，复核首屏 gzip 预算（I 仅余 331 字节）。Tenon 测试不代替原生 WebView2 验收。通过后双方再决定标签。

### P0 T46 权限模板内容核实（T29-3，独立于 T12，未发版）

- **候选 I（`cfc62c2`）**：Mortise 第十七轮报告原 T29 专项 3/3 通过，但模板或基档等长改写并保留修改时间时，`Registry.Refresh` 误用缓存。档位 ID 和 `committed` 正确也不能证明规则已更新。
- **修复**：逐份读取自定义模板，原文不变时复用解析结果；有变化时从同一份原文解析，并在发布前复核整批内容。工具授权开始和放行前各核实一次；读取或解析出错、发布前内容不稳定、判定期间注册表换代或核实失败，均拒绝本次调用。并发刷新内容不变不误拒。代价是增加文件读取；不是跨进程文件事务，不撤销已执行的操作。
- **Tenon 证据**：[宿主专项](../../apphost/permission_refresh_test.go) 使用合成模型、内存存储和真实文件工具。修改当前档或自定义基档，分别保持或推进时间。修复前同时间两组本轮及下一轮合计写入 4 次；修复后四组初始写入均成功，收紧后本轮和下一轮均报工具错误、无文件。[并发与异常专项](../../modules/security/permission/refresh_test.go) 覆盖审批后复核、解析失败后恢复、基档变化通知及判定中途换代。上述专项在竞态检查下重复五轮通过。另用临时测试覆盖层把会话快照和更新后的模板交给新宿主，四组重开后均拒绝写入；不是 Mortise SQLite 或原生桌面验收。
- **读取成本**：Windows 本地临时目录、CI 同时运行、无会话库查询，合成 `write_file` 允许判定每组 100 次。自定义小模板 0 / 2 / 20 份时平均约 3 / 12 / 31 ms。仅作量级参考，这是完整授权耗时，不是相对 I 的增量，也不是产品端到端延迟。
- **Mortise 待验**：下一候选核实远端下载、双和和 Go/Web 同源后，在隔离副本另跑 `client/modules/manage/testdata/mode_refresh_candidate_test.go.in` 的 `TestCandidateModeRefresh` 四组（含重载后），保留 T29 原三组对照。T12 仍独立阻断发布。

### P0 T29 会话档位（独立于 T12，未发版）

- **TC-T29**（会话创建 → 会话头 → 权限判定与协议查询，无界面改动）：新顶层会话把强制、定义、用户或内置缺省按优先级选出的 ID 随首次创建保存。普通分支继承来源选择，换定义分支重新选择；子会话只跟随顶层，定义上限仍逐层取严。
- **T29-1**：改全局默认只影响新会话；在创建钩子、空白会话、普通分叉和换定义分叉核对首个持久值。**T29-2**：旧头缺值或失效不猜当前默认、不迁移、不复用会话允许规则；无法确定授权时受控操作逐次确认。缺值不报已提交；失效 ID 保留作诊断，标签标明失效，不能当作可选模板。强制策略不得被普通切档绕过。
- **T29-3**：排队消费、后台唤醒及工具判定须覆盖发送前检查之后的配置变化，以审批和文件副作用验收。固定的是 ID，不冻结同名模板的内容。若复验失败，暂停推广，不以退回存在该问题的旧版本作为安全措施。

- **Tenon 证据**：[宿主回归](../../apphost/permission_binding_test.go) 用独立内存库及新宿主重开空白、已用、分支会话。另用脚本模型在入队后暂停，改默认或删除模板；后台唤醒和队列各出现一次写审批，拒绝后两处都没有文件，显式切回 `workspace` 后对照写入 5 字节。[权限回归](../../modules/security/permission/permission_test.go) 还覆盖持久值未更新、规则先提交及模板读取持续失败。不是 SQLite 或原生桌面实测。
- **补充边界**：临时 Go 测试覆盖层另验了 `InboxInput` 子会话唤醒信，以及内存存储拒绝 `read-only → full` 检查点。后者 `mode.get` 可见 `full / committed=false`，但沙箱和快照仍只读，父子写入判定均拒绝。失败后以持久头为准，不把未提交的目标当作已获授权。排队不冻结入队时的权限；明确切档提交后，后续判定用新档位。已执行的副作用不回滚。`session.unqueue` 只撤未认领的排队项，`session.cancel` 不能按指定输入或回合有条件取消；本候选不改取消协议。
- **Mortise 待验**：在 `72831f40598aec5bb448df6f7435bb2ed55b1da0` 隔离副本核实实际下载版本、双和与 Go/Web 同源，跑 `TestModeRuntime*` 和 `TestCandidateModeAfterReload` 的 `inherited`、`remove_default`、`remove_nondefault`。补测两进程重开、子会话、分支、定时任务和排队；同时记录审批、文件、SQLite 头及两种读数。新会话不再缺值，缺值用旧头样本测。`committed` 不等于模板可用，见[协议 10.2.2](<../01 - 设计文档/06 - 应用协议契约.md>)。T12 和 T29 分别复验后再议发版与试用包。

### 旧会话末条决定（2026-12-25，未发版）

- Mortise 在 `0f7aafa6` 上对照 A 与 H（`27899c1`）：A 回退截到非空位置后，库中 `LastEntryID` 仍指向被截掉的条目；H 打开这类旧记录不纠正，`session.followups` 返回空且不调用生成器。H 新回退正确，续聊一轮后旧记录自动更正。根因是 `v0.8.0` 的 `Core.Rewind`，修复在 `cccaab0`。
- **决定：不做兼容。** 接入方少，产品按新版接入。Tenon 不加读取时识别或迁移，不放宽 `SessionFollowups` 的一致性校验。旧会话续聊一轮即恢复建议，不需要的可删除；如产品要批量清理，自行在产品侧处理并先备份。
- 此项不阻塞 `v0.9.0`，Mortise 无需为它补兼容验收；仍按 T06 用 `27899c1` 复验回执专项与锁版检查。

### T06 更新（2026-12-25，未发版）

- Mortise `main` `ebee4649` 复验 Tenon `d964b1d`：下载来源与两项和一致，Go/Web 同源，已登记 `changes.rewind`；锁版检查通过，T05 原反例通过。回执专项 40 项中 30 通过、10 失败，即 T06。
- **T06**：`session.rewind` 与登记的 `changes.rewind` 各 5 种异常 WS 帧：成功帧带值为 `false`、`0`、`null`、`""` 的 `error` 仍当成功；同 ID 应答混入 `event` 时事件被派发、请求悬挂。仅离线注入。
- Tenon 修复 WS 传输：受保护请求按字段是否存在分类，关联帧在事件派发前处理，矛盾即 `conflict / rewind_unknown`，混入事件不派发、不重发。Web 接口无变化。由 Mortise 用新提交重跑回执专项与锁版检查，`v0.9.0` 继续暂缓。

### T05 更新（2026-12-25，未发版）

- Mortise 主线 `cf270301`、`e7425dc5` 已处理三组阻断项，仍锁 `v0.8.0`；正式锁与 `58f5792` 临时锁的独立消费者检查通过（数据见 Mortise 回传）。
- **T05**：异常 WS 应答同时带 `result` 和 `error` 时，原生 `session.rewind` 待核对，扩展 `changes.rewind` 误判成功或文件冲突。正常 Go 服务不生成此帧，属离线故障注入。
- Tenon 在 `@tenon/client` 增加可选 `rewindCommands` 登记（`createClient`、`wsTransport`、`wailsTransport`、`autoTransport`），登记命令复用原生回退的回执分类与连接换代保护，Tenon 不内置产品命令名。产品登记 `changes.rewind` 及成功结果校验后，重跑同源锁版与断连矩阵；双方确认后再决定是否发版。

### T-21 更新（2026-12-23，未发版）

- **先修产品，不先升依赖**。在 `v0.8.0` 处理原游标、写盘前检查、三态补偿、SQLite 和手动派发夹具。切换模型可能推进游标，须等新历史渲染后重新确认。Web、CLI 及声明式动作均须核对实际参数，不能只测直接构造的命令。
- **Tenon 只处理原生 `session.rewind`**。WS 断开或 Wails 换运行时等情形导致已发请求没有确定回执时，客户端按 `conflict / rewind_unknown` 停止重试。`changes.rewind` 由产品处理：结果未知时不自动撤盘、改用仅退对话、重发或继续发送。新候选须另测同时匹配租约冲突与 `host.ErrRewindUnknown` 的错误。
- **框架本机复验**：Go 全量及竞态清单、协议客户端 159 项、锁版脚本 4 项通过。另在独立合成消费者中以 `v0.8.0` 检查 Go 和 Web 同源、冻结安装、测试、构建及锁不漂移。不是 Mortise 或真实桌面验收。新候选锁准备好后，按 [SDK 接口 7.4.2](<../01 - 设计文档/框架设计/07 - SDK 接口.md>) 从产品根复验，额外核对 `Preview` 和 `RewindTransaction` 均实际执行，特别是截断后只剩状态条目时预览为空、尾 ID 非空。下文 A/E 为历史结果，不沿用其候选版本或校验和。

## 1. 固定比较对象

- 本轮 Mortise 主线为 `eefd888772ae0f88a21ddee79a4afc1c41e55165`；另在未合入的修复版 `e5edfb0c` 上定向复验。复跑时重查远端主线，若已移动，同步更换两组产品基线，保留本次结果，不要降级覆盖。
- `client/go.mod`、`client/go.sum` 已锁 `github.com/Sevyn17/tenon@v0.8.0`，**无需重复升级到 A**。`go.work` 将该版本替换到 `./.tenon`，`client/web/package.json` 与 `client/web/pnpm-lock.yaml` 使用 `link:../../.tenon/web`。联调通过不能证明按锁消费可用；Web 自身包版本也不能标识 SDK 来源。

| 核对项 | A：已发布对照 | E：本次未通过的候选 |
|---|---|---|
| 版本 | `v0.8.0` | `v0.8.1-0.20261222130723-91e8c8b8f3d6` |
| 源提交 | `158501325f57bf903a2ea8740aac8604a8cef71b` | `91e8c8b8f3d6e05ac776fe1a4b62bf1870e10f7e` |
| Sum | `h1:IOyLk3G9d6H6hbI8A/m0OSvALScUZqIqlpi+m6KSEiY=` | `h1:3o37h5DU9XpYzLmRWEgXm6urGw5HunemNS682eRZVFU=` |
| GoModSum | `h1:rdHTV/vpdNypi//+F84PkeCx8D83NRZLgDAFy/et5/g=` | `h1:IXQmdKqs4tUflZCYouJv1gllVSrCDIJtnwXrEw8gYY0=` |

A 核的是附注标签解引用后的提交。B（`v0.8.1-0.20261221162436-e7f366bb7118`，`e7f366bb711865ec8a84c9def10438b821903e30`）对应原核对点 `4ab57537`；C `b47e5a5e33eb` 引入 T-18，D `fa51a9488ecf` 引入 T-19。E 相对 B 多 17 个提交，包含依赖更新。B–E 均不是标签，不覆盖前轮记录。即使只改文档，也要重新确认提交与校验和。

### 本轮实测（Windows amd64，独立临时数据）

| 验证 | 结果 |
|---|---|
| Tenon E | 本地 Go 51 个有测试包、快照、竞态清单和 Web 145 项通过；[GitHub CI](https://github.com/Sevyn17/Tenon/actions/runs/51076494563) 和另一远端同 SHA 的两个任务均通过。公开下载的来源和两项和与本地模块打包相同 |
| Mortise 主线原有 Go 测试 | A 通过。E 含 `./testdata/vendor-e2e` 共 62 包：56 通过、4 无测试、2 失败，退出 1。失败包为 `store-sqlite/sqlitedb`、`modules/collab`。第 3 节的回退故障注入**另计**，不是这两个失败包之一 |
| Mortise Web | Go 1.26.10、Node 26.13.1。pnpm 12.21.0 直接解析到下载模块；再按产品 CI 的 9.15.9 复跑，对照同一模块 25 个 Web 文件的逐文件哈希。两轮冻结安装、类型、构建均通过；各 1695 通过、3 跳过、5 待办。首屏 JS gzip 286.6 kB，预算 290 kB |
| Windows 构建 | E 的 `production` 构建通过，二进制模块版本、Sum、无替换和内嵌页面、主脚本与本次构建一致。未启动或替换程序，未验证桌面重连、真实模型或客户数据 |
| 临时锁 | 从产品原始锁重新生成并 `go mod verify`，两次 `candidate.mod` / `candidate.sum` 逐字节相同。工作区模式可将本地 `.tenon` 选成 `Main:true`、无版本，即使 `Replace` 为空也不计锁版通过 |

**E 之后的框架修复**：原生 `session.rewind` 已优先识别同时包装的普通租约错误；但 `appapi.AsError` 遇到已归类的内层错误时可能把结果未知降成可重试的忙、租约冲突或关闭。已补[嵌套错误回归](<../../appapi/v2_test.go>)及优先级修正。该修改不在 E 中，且无法撤回产品在调用 `AsError` **之前**做出的文件补偿。须用新提交另验。

## 2. 建立可复查的 A/E 环境

1. 两组使用全新检出、独立临时用户目录、Go 模块缓存、产品数据目录、临时 SQLite 与一次性样例工程。禁用真实服务和外部写入。拒绝已有 `.tenon`（含失效链接）；不运行 `scripts/link-tenon.*`，不复用旧 `node_modules` 或在用的桌面实例。记录 OS、Go、Node、pnpm（产品 CI 为 9.15.9）版本。
2. **A**：在产品根目录原样运行 `node scripts/check-locked-client.mjs`。脚本硬校验正式标签、版本、两项和、工作区声明、实际模块与 Web 入口，跑 Web 类型/构建、Go 全量与 Windows 构建；它不跑 Web 单测或原生验收，退出会移除临时链接。补测时在独立环境按同一来源重建链接，不要退回相邻仓库。
3. **E**：单独的候选任务，不要直接改 A 的常量或跳过断言。仿照产品脚本使用独立空 `GOMODCACHE`、临时 `HOME/USERPROFILE` 和 `MORTISE_HOME/TENON_HOME`，清除联调覆盖。只禁止 Tenon 的 `replace`，保留产品原有的 `mortise.local/server/proto => ../server/proto`。以下命令在 **E 的临时 `client/`** 执行，每步非零即停：

```powershell
$env:GOWORK = 'off'
$env:GOFLAGS = '-modfile=candidate.mod'
Copy-Item -LiteralPath go.mod -Destination candidate.mod
Copy-Item -LiteralPath go.sum -Destination candidate.sum
$sdk = 'github.com/Sevyn17/tenon'
$commit = '91e8c8b8f3d6e05ac776fe1a4b62bf1870e10f7e'
$version = 'v0.8.1-0.20261222130723-91e8c8b8f3d6'
go mod download -json "$sdk@$commit"
```

先验证下载的 `Path`、`Version`、`Origin.Hash` 和两项和；代理未给出来源时需从可信源独立核实精确提交，不能只认短哈希。确认一致才继续：

```powershell
go mod edit "-require=$sdk@$version"
go mod download -json "$sdk@$version"
go mod tidy
go mod tidy -diff
go list -mod=readonly -m -json $sdk
go mod verify
git diff -- go.mod go.sum ../go.work ../go.work.sum web/package.json web/pnpm-lock.yaml
Get-FileHash candidate.mod,candidate.sum
```

只在 E 的临时锁中引入候选。核对版本、两项和、无 `Replace`、`Main` 不为真、下载与选中 `Dir` 真实路径相同，`candidate.sum` 含两条对应记录。逐项比较原锁与临时锁。保持工作区关闭，以下 Go 命令沿用 `-modfile=candidate.mod`；结束后复核临时锁哈希与原始文件，不用 `go work sync` 或全仓升级抹平差异。

本轮 `golang.org/x/` 下 `net` 0.62.0 → 0.65.0、`sys` 0.49.0 → 0.51.0、`text` 0.43.0 → 0.45.0、`crypto` 0.58.0 → 0.61.0、`term` 0.47.0 → 0.49.0。另一次开发模式试验中 `go.work.sum` 增删各 7 行，不把开发模式产生的差异直接移入正式锁。

4. **同源 Web**：仅在独立检出根临时创建 `.tenon` 目录链接（Windows junction）指向本组 `go list` 选中的模块目录，不能指向其 `web` 子目录。在 `client/web/` 冻结安装后，用从该目录的 `package.json` 创建的 `createRequire` 解析入口，取两边 `realpath` 后必须满足 `resolve("@tenon/client") == <选中模块>/web/src/index.ts`。链接有效期间完成：

```text
pnpm install --frozen-lockfile --ignore-scripts --package-import-method=copy --config.enableGlobalVirtualStore=false
pnpm run typecheck
pnpm test
pnpm run build
```

5. **构建核实**：行为复验后沿用锁版脚本的 Windows amd64、`CGO_ENABLED=0`、`-tags production`，输出到临时目录。用 `go version -m -json <临时程序>` 确认 `client/desktop` 嵌入的 Tenon 版本、Sum、无替换；再执行 `go mod verify` 和依赖差异检查。只解除本次创建且仍指向选中目录的链接，不删除链接目标，不安装、不替换现有程序。

## 3. 三组发布阻断项

先在 E 上复现，再在修复副本上复跑。`host.ErrRewindUnknown`、`prompt.Coding` 不在 A 中，引用新符号的测试仅用于隔离候选。A 已支持 `IfCursor`，传参和兼容两版的测试夹具可以先做。

### P0-1　回退已提交但回执丢失，文件不能自动反向还原

用产品 `changes.rewind`、脚本模型、内存会话库、磁盘临时文件和 `rewindDo` 注入点运行六个场景。主线与修复版均只有确认成功满足全部预期。另用写盘前钩子与状态集合原始记录复核，避免只对比最终文件。这不是客户事故记录，也不是桌面或 SQLite 丢回执实测。

| 场景 | 实测 | 修复要求 |
|---|---|---|
| 确认成功 | 两组日志 8 → 4，文件 `v1`，一次回退事件，状态版本 2 → 3 且文件摘要匹配 | 保留正向对照 |
| 已过期游标 | 看到 12，第三次输入后变 16；返回 `conflict / stale`，日志 10 → 10，但调用宿主时文件已是 `v1`，随后才撤回至 `v2` | 已知过期时写盘前拒绝，不能只看最终文件 |
| 省略游标 | 两组日志 10 → 4，期间新增输入一并被截断 | 协议允许省略，风险在产品调用端。用真实调用参数测试证明 Web 和 CLI 传了原值，或由产品显式拒绝无保护的操作 |
| 未知且未提交 / 已提交两种 | 主线均撤盘至 `v2`；修复版保留 `v1`，但返回 `internal / changes.rewind_unknown` | 两种情况均暂停，保留 `conflict / rewind_unknown`，不得猜测是否提交 |
| 未知同时包装 `store.ErrLeaseLost` | 已提交后两组都错误撤回到 `v2` | 先判断未知，再检查租约、忙、冲突等拒绝原因 |

修复版 `client/modules/changes/ext.go:51` 的拒绝判断不能优先于 `errors.Is(err, host.ErrRewindUnknown)`。两者可能同时成立，见 [Tenon 回退事务](<../../runtime/host/rewind.go>)。遇到新哨兵应保留原错误交给 `appapi.AsError`；旧产品专用原因和断线丢回执也必须停止自动操作。仅测试普通 `errors.New` 不能覆盖组合错误。

`client/modules/changes/ext.go:282` 的 `rewindCmd` 在 `rewindDo` 报错后调用 `done.Undo()`。若对话实际已截断而 Tenon 不能确认结果，把磁盘再写回就会使文件与会话分离。先区分三种结果，再决定是否补偿：

| 结果 | 产品行为 | 必验断言 |
|---|---|---|
| 明确拒绝且可确认未提交 | 若已还原文件，安全撤回文件改动；补偿失败单独报警 | 原历史、文件和变更状态一致，未发回退事件；仅改主题、重开仍保持原历史 |
| 已确认提交（含丢回执后证据充分） | 保持还原后的文件并提交变更状态；额外状态记录失败给出明确警告 | 仅保留第 2 轮起点之前的记录，尾 ID 正确，边界起待回信失效，回退事件仅一次 |
| 无法确认（含包装后的 `host.ErrRewindUnknown`） | 在通用错误补偿前用 `errors.Is` 区分；保留 `conflict` 和 `details.reason=rewind_unknown`。提示“回退结果待核对”，停止自动写入 | 不自动 Undo、不盲目标记成功、不重发或换新游标续写。刷新并比对日志尾、游标、事件、文件和变更状态；证据不足保持待核对，由用户明确决定 |

区分两个夹具：Tenon 三轮纯文本六条，拒绝后仍六条，成功后两条；Mortise 的 `twoWrites()` 是两轮带工具记录，按真实回合边界断言前缀，`a.txt` 明确拒绝后应为 `v2`，确认成功后应为 `v1`。未知结果时核对变更状态的原始记录、版本和内容，不以读取失败时返回的默认值作为未提交的证明。

在 `client/modules/changes/commit_test.go:53` 的 `rewindDo` 注入点，保留原“截断拒绝”“截断成功但状态保存失败”用例，补“先调用真实截断成功，再返回包装的 unknown”和“证据不足，无法证明是否落盘”。同时检查协议错误、界面提示、调用次数及重启后结果，不能只测返回文案。不要把普通 `stale` 和结果未知混为一谈。

### P0-2　SQLite 截断后预览必须与真实历史一致

`client/store-sqlite/sqlitedb/session_store.go:244` 的 `CASE WHEN ? = '' THEN preview ELSE ? END` 对空预览一律保留旧值。普通更新的空预览应保留，但 `TruncateFrom != nil` 时必须写入重算结果，即使为空。截到零时会话和列表预览、`LastEntryID` 均为空，日志长度为零。不能改成所有空值都清空。

E 的 `TestConformance` 主线 49/50，修复版 50/50。临时 SQLite 关闭重开后，普通空更新和回滚均正确；截零后两组均为日志长度 0、尾 ID 空、游标 3、一次事件、一次通知、回信失效、两条归档。主线的 `Load` 和 `ListSessions` 仍显示旧预览，修复版正确清空。应保留修复，但这不能证明回退与协作已经通过。

在 E 的 `client/` 用 `client/store-sqlite/sqlitedb/conformance_test.go` 已接入的 `storetest.Run` 执行：

```text
go test -mod=readonly -count=1 -v -run '^TestConformance$/^RewindTransaction$' ./store-sqlite/sqlitedb
go test -mod=readonly -count=1 -v -run '^TestConformance$' ./store-sqlite/sqlitedb
```

必须看见 `TestConformance/RewindTransaction` 实际 RUN 和 PASS；A 没有此子项，写“不适用”，不能以零匹配作为通过。对照 Tenon `runtime/store/storetest/storetest.go:142`。在提交、待回信作废处分别注入拒绝，核对事务回滚及重新打开后的读数；覆盖跨摘要截断、截在非空尾、清零、普通空更新。按 `client/store-sqlite/sqlitedb/substore.go:21` 只通过事务视图读写，提交成功后再通知一次，回滚不能发通知。

### 兼容性　协作手动派发测试不能关闭宿主来暂停派发

`client/modules/collab/deliver_test.go:93` 在初始化时调用 `rig.host.Close()`。A 上 6 个 `TestSessionSend*` 通过，E 上 6 个均在创建会话时报已关闭。`Host.Close()` 是终止操作，不能改回暂停；本次没有发现生产路径需要复用已关闭的宿主。

仅删除初始化关闭仍可能被后台抢先派发。测试专用包装在构造时接入，只有手动 `rig.flush` 的私有上下文标记允许 `ClaimOutbox`，保留真实 SQLite、分页替身和收尾关闭。隔离替身实验在 A、E 上各通过普通 5 轮、竞态 3 轮；8 次并发无标记派发后首次实际认领次数仍为 1。此结果不属于原版通过。另保留不带包装的自动投递、重启、权限和去重测试。

## 4. 接入层与真实行为

- Web：从 `client/web/src/shell/regions/conversation.tsx:335` 的已渲染游标取值，在首次异步查询或确认框之前固定会话、目标回合和游标（0 有效）。同一意图的二次确认、强制、仅对话、最后一轮重试都不重读较新的 `store.get()`。断线或回放未确认时停用破坏性动作；握手就绪或快照游标不代表已回放。结果未知不能继续 `send`。
- CLI：`client/mortise/changes_cmd.go:272` 用同次 `c.db.Load` 的 `Snapshot.Entries` 和 `Cursor` 计算绝对切点并传指针。需要压缩前历史时从零加载，不把旧条目与新游标拼接。
- 带文件回退：真正写盘前可用 `host.LoadHead` 与原游标比对；这不能消除之后的并发窗口，最终 `host.Command` 仍须传原游标。只有明确的文件冲突可进入二次选择，过期须刷新后重新确认。

| 项目 | 复现与通过条件 |
|---|---|
| 游标保护 | 核查 `client/web/src/shell/changes.tsx:121`、`client/web/src/shell/turn-actions.ts:65`、`client/mortise/changes_cmd.go:287`。当前相关调用未带 `if_cursor`，`client/proto/changes.go:119` 已有字段。将用户确认时所见历史的游标贯穿普通回退和带文件回退；还原文件前先核对，提交仍用同一值。确认后让另一输入提交并等到空闲，再用旧游标应返回 `conflict / stale`（执行中可能先报 `not_idle`）。保留新内容，重新确认，不能静默换游标重试。 |
| 分叉与重试 | 检查 `client/web/src/shell/turn-actions.ts:86` 及 `client/web/src/shell/builtin/core.tsx:208`。每次用户意图生成一个稳定 `client_id`；同次重发复用原来源、目标、切点、类型、游标和键。断线丢响应后，即便来源已回退，仍应返回原目标；针对同一已存在目标，同键改切点等参数应冲突。未传 `to` 时目标由来源与键派生，不保证换来源或换目标仍去重。新意图用新键，首次初始化失败无假成功。 |
| Web 回归 | 补 `client/web/src/shell/builtin/workpanels-changes.test.tsx` 和 `client/web/src/shell/turn-actions.test.ts`。交换订阅应答与 `synced` 到达顺序、插入旧订阅迟到事件和重复断线；当前订阅成功且回放完成后才判断是否重投。已入库插话不重复，来源不明不重投，回退后旧分页不回填。现有 5 处 `wire.SubscribeArgs` 已具名；新增 `wire.CursorRef`、`wire.SubscribeArgs` 调用继续用具名字段，兼容可选 `SubscriptionID`。 |
| 会话与接管 | 冷开、关闭后重开、存在待投递信件时快速关开；旧执行者在被接管后不能覆盖新设置。目录、配置和检查点提交失败后重开不漂移。开轮前显式取消与上下文取消都不调用工具，下一轮正常；挂起或拒绝不误报已接收，空答和纯工具轮不复用旧答。 |
| 模型与长对话 | 先用脚本模型。E 的框架默认提示为中性。产品主角色已由 `client/product/agents/platform/main/agent.toml` 指向 `@AGENT.md`，先验证仍生效；只有需要额外的框架编程提示时才显式设置 `tenon.WithConfig("prompt", map[string]any{"text": prompt.Coding})`，不批量重写旧会话。核对最终请求、摘要边界与工具组、单次输入超限停止、删除重建后旧压缩任务不污染新会话。执行中的外部写入结果未知时不得自动重做。 |

## 5. 验收顺序与停止条件

在隔离环境的 `client/` 执行，逐条记录退出码及实际执行用例：

```text
go test -mod=readonly -count=1 -p=2 ./store-sqlite/... ./modules/changes ./modules/collab ./mortise
go test -mod=readonly -race -count=3 -run '^TestSessionSend' ./modules/collab
go test -mod=readonly -count=1 -p=2 ./... ./testdata/vendor-e2e
```

- 来源、校验和、实际 Web 入口不符，或 A 基线失败：停止比较，先修复环境或报告基线问题。候选暴露断言失败时保留失败证据和修复差异，不把首次失败覆盖成全绿。
- 预览、回退补偿、并发保护、重投任一不符，或存在未解释的数据差异：停止推广。SQLite、Web、构建通过后再由产品负责人安排隔离桌面复验。构建成功不等于启动、重连、文件和重启验收成功。
- E 仅供重现。产品修复后双方固定**包含框架修复的新提交**，重新验候选。通过后 Tenon 再决定是否发正式标签，提供提交与两项和；Mortise 另起锁版变更，同步 `client/go.mod`、`client/go.sum`、`go.work`、`go.work.sum` 和 `scripts/check-locked-client.mjs` 的常量和断言，复核 Web 声明与锁文件（链接文本不变时记录同源证明，不制造空改动）。从干净检出重跑正式门禁和行为矩阵，不能移用伪版本的校验和。
- 本任务不授权调用付费模型、外部 MCP、发布、部署、替换桌面程序或迁移用户数据。真实供应商和真机结果单独记录，不用模拟通过代替。

## 6. 交回 Tenon 的最小记录

| 字段 | 请填写 |
|---|---|
| 基线 | Mortise SHA、A 和各候选的精确版本与提交、两项和、工具链、OS、临时库方案 |
| 同源证明 | Go 选中模块、无替换、Web 解析入口与模块一致、二进制模块信息、锁文件前后差异 |
| 三组阻断项 | E 原样结果 → 最小复现 → 修复提交 → 复跑结果；截断前后长度、尾 ID、预览、事件数、回信、文件、游标传参、变更状态及派发认领次数 |
| 其余验证 | 各项 A / E / 修复后分别填通过、失败、未跑或不适用并说明原因；附命令、退出码、脱敏证据位置 |
| 决策 | 产品侧待办、需要 Tenon 处理的最小反例、是否可进入正式锁版复验、未验证边界与负责人 |

仅提供合成样例和脱敏证据，不附客户会话、文件正文、凭据或环境变量全集。若需框架侧定位，参照 Tenon `docs/02 - 开发管理/21 - 可演化智能体运行时实施方案.md` 与 `runtime/host/rewind_acceptance_test.go`。

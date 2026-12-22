# 07 SDK 接口：公开面清单

> 状态：定稿（2026-11-09，16 - SDK 对外可用性方案阶段 B，原计划/08）。列出哪些包、哪些名字在稳定承诺里，以及它们怎样演进。
> 怎么用见 [上手](<../../00 - 上手指南/01 - 十分钟 - 带工具的智能体.md>)；完整签名以 `testdata/api.txt` 为准。
> 2026-11-01 的草案（`Send(to, body)`、`Events`、`Respond`、`Fork` 等设想）见本文件的 git 历史，未实现的部分列在 7.6。

## 7.1 承诺的包

模块路径是 `github.com/Sevyn17/tenon`（2026-11-09 定，16 方案阶段 C，原计划/08）。下表的 `tenon/…` 是简写，指 `github.com/Sevyn17/tenon/…`；根包的包名是 `tenon`。

| 包 | 给谁用 | 内容 |
|---|---|---|
| `tenon`（根包） | 应用 | `New` 与选项、`App`、`Session`、工具、组件点位与服务键、错误值 |
| `tenon/std` | 选用标准组件的应用 | `Default`、`Minimal` 预设和 `Adapters`、`PermModes` 协议适配 |
| `tenon/tenontest` | 应用的测试 | 脚本模型（`Model`、`Reply`、`CallTool`）、`New` / `NewOn` / `Stores`、`AssertToolCalled` |
| `tenon/transport/web` | 接前端 | HTTP + WebSocket 服务（`Config`、`New`、`NewToken`、`LoopbackHosts`、`WriteTokenFile`） |
| `tenon/transport/bind` | 接桌面壳 | 把应用协议绑到进程内调用（`NewService`） |
| `tenon/appapi/wire` | 前端与协议客户端 | 应用协议的帧、命令参数与事件结构（契约见 [06 - 应用协议契约](<../06 - 应用协议契约.md>)） |
| `tenon/apphost` | 应用宿主 | 加载 profile、`Start`、`OpenRuntimeManager`、运行时重载 |
| `tenon/adapters` | 应用宿主 | 用 `Fill`、`Parts`、`Register` 把运行时服务接到应用协议 |

以上八个包与 [`api_snapshot_test.go`](<../../../api_snapshot_test.go>) 的 `promised` 一致。根包不引入标准模块。`std.Default()` 包含模型、上下文、工具、权限与沙箱；`std.Minimal()` 只选模型和上下文组件。两者都不含存储，示例用 `tenon.WithStore(memstore.MemoryStore())` 注入内存实现。

### 不在承诺里

- `tenon/runtime/*`：包括示例用的 `runtime/store/memstore` 和 `runtime/component`，可能改名、拆分、换签名。
- `tenon/modules/*`：内置组件的实现。组件名和配置键见 [04 - 核心与扩展模块清单](<../04 - 核心与扩展模块清单.md>)，Go 代码可能变。
- `tenon/appapi`：应用协议的服务端实现。前端只依赖 `appapi/wire` 与协议契约；`App.API()` 返回的 `*appapi.App` 只拿来交给 `transport/*`。
- `App.Internals()` 返回的内核对象（Host、Bus、Assembly、Models、Definitions、DB、Blobs、Builder）：给应用宿主用，字段和类型跟着内核变。
- 根包里指向 `runtime/*` 的别名（`Registrar`、`Scope`、`SessionCx`、`ToolsEntry`……）：别名本身在承诺里，快照连同目标类型的导出字段一起记录；目标里没被别名带出来的类型（如 `SessionCx.Hub` 的 `*toolhub.Hub`）不在承诺里。

## 7.2 根包分组

根包 godoc 按下面的分组写成目录页。

| 组 | 名字 |
|---|---|
| 建应用 | `New`、`App.Start` / `Open` / `Close`；`WithComponents` 按名选已注册组件，`With` 加应用组件，`Without` 从预设移除组件 |
| 应用选项 | 存储 `WithStore`；模型 `WithOpenAI`、`WithOpenAIResponses`、`WithAnthropic`、`WithModel`、`WithModels`、`WithModelCatalog`、`WithSecrets`、`Env`；智能体 `WithAgent`、`WithAgents`、`WithDefaultAgent`；工具 `WithTools`；其余 `WithWorkdir`、`WithUI`、`WithConfig`、`WithUserConfig`、`WithProtocolUI`、`WithSleepAfter`、`WithKernel` |
| 应用宿主选项 | `SetAppID`、`CurrentAppID`、`WithProfile`、`WithService`、`WithSessionHooks`、`WithProtocolOptions`、`WithReadyErrors`；`WithProfile` 与预设、`WithComponents`、`Without` 互斥 |
| 会话 | `App.Ask` / `NewSession` / `Session` / `History`、`Session.Send` / `Stream` / `History` / `Cancel`、`Event` 与 `Event*`、`Reply`、`Meta`、`WithTenant`、`WithUser` |
| 工具 | `Func`、`Raw`、`SchemaOf`、`Tool` 的修饰方法、`CallInfoFrom` |
| 写组件 | `Component`、`ComponentInfo`、`Registrar`、`Scope`；`RegisterAt` 配合 `PointTools` / `ToolsOf`、`PointSystemBlock`、`PointSessionInit`、`PointAfterTurn`；服务 `Key`、`NewKey`、`Provide`、`Get`、`GetOptional`；判定类型见 7.5 |
| 前端 | `App.API()` 交给 `transport/web` 或 `transport/bind`；可用同一 tag 的 `@tenon/client` 连接，界面由应用提供 |
| 错误 | `ErrNotStarted`、`ErrInvalid`、`ErrNotFound`、`ErrConflict`、`ErrDenied`，用 `errors.Is` 判断 |

## 7.3 快照

`api_snapshot_test.go` 用 `go list -export` 取承诺包的编译导出数据，`go/importer` 读出类型，把全部导出名与签名写进 `testdata/api.txt`（每行一项，按包、按名排序）。不依赖要联网安装的工具，约 3 秒。

- 不一致时测试失败，列出多出和少掉的行，提示"公开接口变了：更新快照并写决策日志"。
- 有意改公开面：`go test -run TestAPISnapshot -update-api .` 重录，同一个提交里在 [决策日志](<../../02 - 开发管理/02 - 决策日志.md>) 写一行：改了什么、为什么。
- `-short` 下跳过。
- 承诺的包有变动时同步改测试里的 `promised` 列表和本篇 7.1。

## 7.4 版本规则

- **标签**：框架在仓库根，标签不带前缀（`v0.1.1`、`v0.2.0`…）。`v0.1.0` 因文档文件名含全角标点无法 `go get`，作废（见决策日志 2026-11-09）；仓库里的文件名只用 Go 模块接受的字符，`scripts/ci.sh` 会检查。
- **v0（现在）**：接口可以改，但每次改都要过快照、写决策日志。能加的不改：加选项、加方法、加字段优先于改签名。
- **v1 起**：小版本只加不删、不改含义；不兼容改动只在大版本，大版本换模块路径（`…/v2`）。
- **弃用**：标 `// Deprecated:` 并写替代方式，至少保留两个小版本，在下一个大版本删除。
- 应用协议（`appapi/wire`）有自己的 `protocol` 号（06 应用协议契约）：加命令、加事件、加字段不升号；改语义或删字段升号。
- 定义包格式有自己的版本（03 3.4）：新 SDK 读旧格式必须兼容，读到不认识的新格式直接拒绝。
- `meta` 与 `x.*` 的内容框架原样保存，不解释。

### 7.4.1 什么时候该发版（2026-11-13 补）

原版本规则只写了「版本号怎么定」，没写「什么时候该打 tag」，结果是 v0.1.2 之后
积压 133 个提交、公开面已有破坏性变更却没发版。补一节判据。

**发版的三个触发条件（满足任一就准备候选，不跳过检查）：**

1. **公开面有变化**。`testdata/api.txt` 与上一个 tag 有差异，无论增删。
   这是最主要的触发条件——下游只看得到 tag，看不到 `main`。
2. **有下游要用**。任何外部项目/产品要 `go get` 一个还没发过的行为时，
   先发版再让对方引用，不要让对方依赖伪版本（`v0.0.0-<时间>-<hash>`）。
3. **修了安全或正确性问题**。即使公开面没变也要发，让下游能拿到修复。

**不需要发版的情况**：纯文档、注释、测试、CI 调整；内部重构而公开面未变
（这类可以攒着，等下一次公开面变化一起发）。

**发版检查（按顺序，缺一不可）：**

| # | 检查 | 怎么验 |
|---|---|---|
| 1 | 工作区干净、本地与两个远程同步 | `git status --short` 空；分别用 `git ls-remote origin refs/heads/main` 和 `git ls-remote gitea refs/heads/main` 核对远端提交均为待发的 `git rev-parse HEAD` |
| 2 | 全量测试与两套快照通过 | `go test ./...`、`apphost` 回归快照、`TestAPISnapshot` |
| 3 | `gofmt -l .` 与 `go vet ./...` 干净 | 同上 |
| 4 | 双仓库 CI 在待发提交上全绿 | GitHub Actions + Gitea 两个 job |
| 5 | **公开面差异已过目** | `git diff <上个tag> HEAD -- testdata/api.txt web/`，逐条确认是有意改动 |
| 6 | **CHANGELOG 写好了** | 未发布区写清破坏性变更与迁移方式，README 安装命令仍指向最近的正式标签 |
| 7 | 版本号与改动性质匹配 | 见下表 |
| 8 | **发版前：真实下游验证候选** | 将待发提交按 Go 模块打包，在隔离的下游副本中临时锁定候选，执行下面的独立验证。不要改正式锁文件。失败即暂停，后续提交（含文档）不能沿用旧 SHA、校验和或放行结论 |
| 9 | 打**附注 tag**（`git tag -a`，带一句说明），推两个远程 | `git push origin <tag> && git push gitea <tag>`；核对两端 tag 指向同一待发提交 |
| 10 | **发版后：真实下游验证正式 tag** | 通过正式下载源在空模块缓存解析新 tag，同步更新下游的依赖声明、校验和及相关锁文件，重跑独立验证。候选结果不能代替这一步 |
| 11 | **README 版本提示与最新 tag 一致** | 核对 `README.md` 的安装命令、版本提示和 `CHANGELOG.md` 的最新发布条目 |

**独立验证怎么做**：公开面快照不覆盖所有下游实际调用，例如 `runtime/host` 和 `runtime/store` 的新增方法。即使快照未变，也要用真实下游代码验证：

1. 记录框架与下游的提交、目标版本。在下游模块中全程设置 `GOWORK=off`，禁止对框架的 `replace`。用 `go list -mod=readonly -m -json github.com/Sevyn17/tenon` 核对实际选中的版本与声明和目标一致、没有 `Replace`、`Main` 不为真；用 `go mod download -json github.com/Sevyn17/tenon` 核对模块与 `go.mod` 的校验和均匹配已锁定的 `go.sum`。工作区中的本地模块即使没有 `Replace`，也可能没有版本。
2. 运行 `go test -mod=readonly ./...`，显式补跑下游放在 `testdata/` 等目录的消费测试。使用 Web 客户端时，令 `@tenon/client` 解析到上述下载结果的 `Dir/web`，或经核对的同一提交的 `web/`；按锁文件冻结安装，核对实际解析路径，再跑类型检查和构建。不能借用开发目录的链接或已装依赖。
3. 准备锁文件时单独审查间接依赖的版本变化、`go.work` 和 `go.work.sum`、CI 固定值及 Web 声明和锁文件。验证期间不应再产生锁文件差异。将实际版本、校验和、Web 来源和结果记入下游 CI；仅在本地工作区联调成功时，不得判定锁版通过。

**版本号怎么定（v0 期间）：**

| 改动性质 | 版本号 | 例子 |
|---|---|---|
| 只有修 bug / 内部重构，公开面不变 | patch（`v0.1.3`） | 修 flake、改注释 |
| **公开面有增删或签名变化** | **minor（`v0.2.0`）** | 删 `MemoryStore`、`GuardRule` 体系重构 |
| 只增不删（加选项、加方法、加字段） | patch 或 minor 均可，倾向 patch | 加 `WithUserConfig` |

> **注意**：v0 期间「接口可以改」说的是**允许改**，不是说**不用升 minor**。
> semver 的 `v0.x.y` 里 `x` 是 minor，破坏性变更该动 `x`。把破坏性变更塞进 patch 号
> 会让下游以为是「无痛升级」而直接 `go get -u`，升级后编译失败——这是最该避免的体验。

**一个已核实的坑（2026-11-13）**：`retract v0.1.0` 写在 `go.mod` 里，
按 Go 的规则（`go help modules`：取 `@latest` 版本的 `go.mod` 读 retract 列表），
它在 **v0.1.2 发布时就已生效**，不需要等新版本。实测：

```console
$ go list -m -versions github.com/Sevyn17/tenon
github.com/Sevyn17/tenon v0.1.1 v0.1.2          # v0.1.0 已被隐藏
$ go list -m -versions -retracted github.com/Sevyn17/tenon
github.com/Sevyn17/tenon v0.1.0 v0.1.1 v0.1.2   # 加 -retracted 才看得到
```

所以「retract 要等下一个版本才生效」是**误解**，不要拿它当发版理由。

### 7.4.2 独立锁版验证脚本

从**可信、全新、一次性的下游仓库根目录**运行 [check-locked-consumer.mjs](../../../scripts/check-locked-consumer.mjs)，不要在 Tenon 仓库或产品 `client/` 中运行下面的例子。脚本会执行产品的测试与构建，不是沙箱。使用独立测试账号或隔离环境，禁用真实服务和外部写入。准备 Node 22、项目要求的 Go 工具链及固定版本的 pnpm；仅有 Go 的产品不需要 pnpm。

先按已核实的候选信息在模块旁准备 `candidate.mod` 和 `candidate.sum`。`$version`、`$commit`（完整 40 位）、`$sum`、`$goModSum` 来自独立核实的版本记录，不能从当前选中的模块反推预期。PowerShell 示例：

```powershell
node $check --module client --modfile candidate.mod --web client/web `
  --extra-package ./testdata/vendor-e2e --pnpm-version 9.15.9 `
  --version $version --commit $commit --sum $sum --go-mod-sum $goModSum
if ($LASTEXITCODE -ne 0) { throw '独立锁版验证失败' }
```

- `$check` 为上述脚本的绝对路径。验证既有正式锁时省略 `--modfile`；模块在根目录时省略 `--module`。纯 Go 用 `--go-only` 替换 Web 和 pnpm 参数。`--extra-package` 可重复，路径相对模块；无额外包时省略。`./...` 不覆盖 `testdata/`。
- 关闭 Go 工作区及全局 Go 配置，使用空模块缓存；允许指定可信 `GOPROXY` 和 `GOSUMDB`，不接受 `GOSUMDB=off`。先核原锁，再核下载来源、两项和、实际选中的模块目录及测试依赖图。缺少 `Origin.Hash` 须换能提供来源的下载源复验，不按短哈希放行。
- Web 模式要求声明 `link:` 指向检出根的 `.tenon/web`。脚本临时链接到下载的模块，冻结安装后核对 `@tenon/client` 的实际入口，再跑 `typecheck`、`test` 和 `build`。Go 运行原样测试及模块校验，退出前检查清单与锁是否变化。
- 不要复用 `.tenon` 或安装目录。脚本只清理自己创建的链接和临时目录，保留安装及构建产物；下一次换干净副本。它不核实远端正式标签、产品工作区声明的业务含义或桌面二进制，不能代替产品自身的发布检查与行为验收。

## 7.5 守卫执行的位置

根包导出 `GuardPoint`、`GuardRequest`、`Verdict` 和相关常量。登记判定规则要使用 `runtime/component` 的 `component.WrapGuard`，不是 `tenon.RegisterAt`。标准装配的三处判定如下：

| 登记点位 | 判定函数的请求类型 | 被拒时 |
|---|---|---|
| `component.Deliver` | `tenon.GuardRequest`，`Point` 为 `tenon.GuardDeliver` | 投递失败，记 `guard.denied` |
| `component.SessionOpen` | `tenon.GuardRequest`，`Point` 为 `tenon.GuardSessionOpen` | 带信封新建会话时拒绝；`NewSession` 只准备句柄，首次 `Send` / `Stream` 或 `Ask` 才报告 `ErrDenied` |
| `component.ToolCall` | `component.ToolCallReq` | 不执行工具，失败结果交给模型。见[订单示例](<../../../examples/component/main.go>) |

同步 SDK 等待本次输入的结果。会话挂起时不把新输入留到恢复后执行，投递中间件未接收或 `BeforeTurn` 拒绝时也不返回空成功；调用方可用 `errors.Is(err, tenon.ErrDenied)` 判断。主动 `RecordOnly` 仍可返回空文本。宿主普通异步信件继续按挂起保留、恢复处理。已被执行者认领但仍在开轮钩子中的输入，可以通过 `Session.Cancel` 取消；取消不撤销已完成的外部操作。

`component.EvalPoint` 合并结论：任一 `Deny` 即拒绝，否则有 `Allow` 则允许，全为 `Abstain` 时按默认规则处理。`Allow` 不代替工具授权。判定函数的请求类型必须与上表匹配；类型不匹配时该规则按 `Abstain` 处理。中间件 `component.Wrap` 使用自己的请求和响应类型，不要与判定函数混用。

> **历史说明**：本节原写「`Registrar.Guard` 登记的规则在三处执行」并列出 `GuardToolCall`。
> 那套 `GuardRule` / `Registrar.Guard` 机制在 2026-11-12 的 H4 治理中**整套删除**——
> 核查发现它在生产代码里零登记、整套空转（详见 17 篇第二节 H4）。现在统一走判定区。

## 7.6 现状差距

| 现状 | 目标 | 处理 |
|---|---|---|
| `WrapGuard` / `Wrap` 未在根包导出（2026-11-13 发现） | 仅靠稳定接口登记判定与中间件 | 当前需引入 `runtime/component`，升级时复验点位和请求类型；不把内部接口当作根包承诺 |
| `Send(to, body)` 发信封、`Events(after)` 订阅、`Respond(corr)` 回答 | 应用用信封与地址和其他会话通信 | 未做。现在由 `Session.Send` / `Stream` 和应用协议覆盖；有外部需求再加到根包 |
| `Fork` / `Rewind` / `Migrate` / `SetMeta` | 会话操作 | 根包未暴露这些方法。协议提供 `session.fork`、`session.rewind`；`session.update` 的 `meta` 只允许写 `ui.*`，没有通用迁移命令 |
| 多租户鉴权（`WithAuthenticator`） | 服务按请求取租户和用户 | v1 后（T4）；现在 `transport/web` 只有令牌 + Host / Origin 检查 |
| 判定区只接入投递、带信封建会话、工具调用 | 回合与模型调用扩展 | `GuardTurn` / `GuardModelCall` 已在 2026-11-12 的 H4 治理中删除（零调用点）。现有 `component.Turn`、`component.ModelCall` 是中间件点位 |

## 7.7 框架负责什么、应用负责什么

框架是库不是服务：它提供机制，不替应用做部署决策。安全与数据两类责任最容易混淆，
所以各列一张清单。

### 安全

**框架负责**：

| 项 | 实现位置 |
|---|---|
| SSRF 拦截：`web` 工具在**实际连接的 IP** 上校验，不在 URL 上校验（DNS 重绑定绕不过） | `modules/tools/web/web.go` 的 `publicAddr` + `Dialer.Control` |
| 路径穿越防护：`fs` 工具按字面路径与**真实路径**双重检查（防 junction / symlink 逃逸） | `modules/tools/fs/tools.go` 的 `resolve` |
| 命令执行和进程管理由标准模块提供，不由会话内核直接执行 | `modules/tools/shell`、`pkg/proc` |
| 沙箱 **fail-closed**：无法强制执行时返回 `ErrUnavailable`，调用方必须拒绝，不降级 | `modules/security/sandbox` |
| 权限默认 `AskUser`，不是默认放行 | `modules/security/permission` |
| 标记当前回合是否包含不可信输入，供宿主与组件查询 | `runtime/host` 的 `Host.Untrusted` |

**应用负责**（框架不做）：

| 项 | 为什么框架不做 |
|---|---|
| 传输加密（TLS）、证书管理 | 部署层决定，框架不持有证书 |
| 存储加密 | 库文件由应用保管，密钥管理方案属应用 |
| 持久化实现的 SQL 参数化与标识符处理 | 具体存储实现已迁出框架；`store.SQL` 只定义接口 |
| PII 清单、数据分级、留存期限、跨境评估 | 框架不知道业务数据含义与合规要求 |
| 身份认证与会话鉴权（多租户） | v1 后（T4）；现在 `transport/web` 只有令牌与 Host / Origin 检查 |
| 审计留存的期限与导出 | 框架记录事件，怎么留、留多久由应用定 |

### 数据与备份

**应用/产品负责**：会话数据的持久化存储、备份与恢复。框架只定义存储接口，
SQLite 等实现已迁出框架（见 20 篇）；存哪、如何备份由应用随所选存储实现决定。
框架的 `export` 导出 JSONL 供**排查与轨迹投影**。

> **`export` 的 JSONL 不可反向导入。** 在已迁出的 SQLite 实现中，`Import` 是库对库并表
> （`ATTACH` 后按列名 `INSERT`），与 `Export` 的 JSONL 不是一对格式。
> 要恢复整库，请按产品所选存储实现的备份恢复方案操作。

**以 SQLite 实现为例（实现已迁出框架，见 20 篇）**：以下操作由采用该实现的应用/产品执行，
具体路径与运维流程以产品仓库的说明为准。

**SQLite 会话库的备份方式**：

```sql
-- 方式一（推荐）：生成一致的快照文件，不阻塞写
VACUUM INTO '/path/to/backup.db';

-- 方式二：先合并 WAL 再拷文件
PRAGMA wal_checkpoint(TRUNCATE);
-- 然后拷 state.db（此时 -wal 已空）
```

**不要直接拷 `state.db`**：库用 WAL 模式（`journal_mode=WAL`），
未合并的数据在 `state.db-wal` 里。只拷 `.db` 会拿到一个缺最近提交的旧快照，
而且看起来「能打开」，问题要等恢复后才发现。

**恢复（由应用执行）**：停进程 → 用备份文件替换 `state.db` → 删掉残留的 `state.db-wal` / `state.db-shm`
→ 启动。启动时迁移会校验 schema 版本，版本过高会拒绝打开（不会静默改坏数据）。

**写入是串行的**：SQLite 单写者语义，存储实现用单写连接
（`SetMaxOpenConns(1)`）+ 4 个只读连接。高并发写会排队，这是 SQLite 的固有特性，
不是缺陷；需要更高写吞吐时换存储实现。

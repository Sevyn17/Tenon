# Tenon

Go 智能体框架。运行时负责会话、信封、检查点、崩溃恢复和守卫。应用经根包 `tenon` 装配，按需引入 `std` 标准组件、存储与传输。

**不含产品界面。** 只用 Go SDK 不需要 Node。根目录 [web/](web/README.md) 是 TypeScript 协议 SDK；[transport/web](transport/web/) 是 Go 服务；[modules/tools/web](modules/tools/web/) 是模型工具。选型和依赖边界见[核心与扩展模块清单](<docs/01 - 设计文档/04 - 核心与扩展模块清单.md>)。

```bash
go get github.com/Sevyn17/tenon@v0.8.0
```

> **正式版：`v0.8.0`（2026-12-21）。** `v0.9.0` 是下一版目标，尚未发布；[下游验证](<docs/02 - 开发管理/22 - Mortise 主线接入与候选复验交接.md>)发现回退、存储与测试兼容性问题，暂缓发版。
> 升级前请读 [CHANGELOG](<CHANGELOG.md>) 的破坏性变更、权限与参数校验说明。从 `v0.3.0` 起，持久化存储由产品提供，框架不再自带 SQLite 实现。
> 正式接入请锁定已发布的 tag，
> 前端协议客户端 `@tenon/client` 也取自同一 tag 的 `web/`。本地联调通过不代表锁定版本可用，
> 验证步骤见 [SDK 接口 7.4.1](<docs/01 - 设计文档/框架设计/07 - SDK 接口.md>)。

**未发布源码**：见[可演化运行时产品说明](<docs/01 - 设计文档/07 - 可演化智能体运行时产品说明.md>)。默认提示改为中性；需要编程助手时导入 `github.com/Sevyn17/tenon/modules/context/prompt`，并为启用该组件的装配添加 `tenon.WithConfig("prompt", map[string]any{"text": prompt.Coding})`。该选项中的 `prompt.Coding` 不在 `v0.8.0` 中。

```go
import (
    "github.com/Sevyn17/tenon"
    "github.com/Sevyn17/tenon/std" // 标准模块套装：std.Default() / std.Minimal()
    "github.com/Sevyn17/tenon/runtime/store/memstore"
)

app, err := tenon.New(std.Default(),
    tenon.WithStore(memstore.MemoryStore()),
    tenon.WithTools(lookup),
    tenon.WithOpenAI(baseURL, model, tenon.Env("TENON_API_KEY")))
```

要求 Go 1.26 及以上。v0 期间接口可能变，每次变动记在[决策日志](<docs/02 - 开发管理/02 - 决策日志.md>)里。

## 上手

1. [十分钟：带工具的智能体](<docs/00 - 上手指南/01 - 十分钟 - 带工具的智能体.md>)
2. [多轮与流式](<docs/00 - 上手指南/02 - 多轮与流式.md>)
3. [写组件](<docs/00 - 上手指南/03 - 写组件.md>)
4. [测试](<docs/00 - 上手指南/04 - 测试.md>)
5. [接前端](<docs/00 - 上手指南/05 - 接前端.md>)

示例在 [examples/](examples/)：`chat`、`hello`、`tools`、`component`、`web-server`。公开面（哪些包、哪些名字在稳定承诺里）见 [07 SDK 接口](<docs/01 - 设计文档/框架设计/07 - SDK 接口.md>)。

## 代码目录

| 目录 | 职责 |
|---|---|
| [runtime/](runtime/) | 内核机制：会话、宿主与回合循环、信封投递、注入、工具/模型枢纽、存储接口、装配 |
| [modules/](modules/) | 可选组件：文件、命令、Web、MCP、权限、沙箱、提示词、压缩与模型适配等。持久化存储由产品提供，框架提供内存实现和契约测试 |
| [appapi/](appapi/) | 应用协议：命令、事件与线上类型（`wire`，前端 TS 类型由它生成） |
| 根包（`*.go`） | SDK 装配入口，见 [doc.go](doc.go)；可选预设见 [std/](std/presets.go) |
| [apphost/](apphost/) | 应用宿主装配：读 profile、装内置插件（命令行 / 桌面端 / 网页服务共用） |
| [adapters/](adapters/) | 插件能力 → 协议接口的适配器（模型列表、权限档位、建议追问、自动标题） |
| [transport/](transport/) | 协议载体：`web`（HTTP + WebSocket 服务）、`bind`（桌面壳进程内绑定） |
| [tenontest/](tenontest/) | 应用端到端测试套件：内存存储 + 脚本模型 + 断言 |
| [web/](web/) | 协议客户端 `@tenon/client`；界面由应用实现 |
| [examples/](examples/) | 上手文档的可运行对应物，CI 里编译并跑 |
| [docs/](docs/00%20-%20索引.md) | 按阶段分目录：设计文档、开发管理、上手指南、调研报告 |

依赖方向有测试强制（`runtime/assemble/deps_test.go`）：内核不 import 模块，模块之间不互相 import，装配层不被反向依赖。

## 文档

从 [00 - 索引](<docs/00 - 索引.md>) 读起：

| 目录 / 文件 | 内容 |
|---|---|
| [上手](<docs/00 - 上手指南/>) | 用框架写应用 |
| [框架设计](<docs/01 - 设计文档/框架设计/00 - 索引.md>) | 框架目标态设计 |
| [可演化运行时](<docs/02 - 开发管理/21 - 可演化智能体运行时实施方案.md>) | 会话、请求、生命周期、长对话与接入的实施及验收 |
| [计划](<docs/02 - 开发管理/01 - 开发计划.md>) | 开发计划、进度与决策日志 |
| [03 - 约束清单](<docs/01 - 设计文档/03 - 约束清单.md>) | 内核与插件的分界原则、所有限制和可调参数 |
| [06 - 应用协议契约](<docs/01 - 设计文档/06 - 应用协议契约.md>) | 前端与服务端之间的协议 |
| [web/](web/README.md) | TypeScript 协议 SDK（不含 UI） |

## 检查

```bash
bash scripts/ci.sh   # Go 模块、格式、文档、vet、测试与 -race
node --test scripts/check-locked-consumer.test.mjs
cd web               # 维护客户端时另跑，使用 pnpm 9.15.9
pnpm install --frozen-lockfile
pnpm run typecheck
pnpm test
```

测试不调用真实模型。首次准备依赖需要可用的模块源或完整缓存。脚本测试不替代真实下游的独立锁版验证，操作见 [SDK 接口 7.4.2](<docs/01 - 设计文档/框架设计/07 - SDK 接口.md>)。

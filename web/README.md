# @tenon/client · TypeScript 协议 SDK

`web/` 是客户端源码目录，不是网站。包入口是 [src/index.ts](src/index.ts)，不提供页面、组件、样式或构建产物。只用 Go SDK 的应用不需要安装这里的依赖。

## 在应用里使用

包为私有源码包。将应用依赖 `@tenon/client` 指向**与 Go 模块同一版本**的 `web/`，例如在已把该版本放在相邻 `tenon/` 的项目中用 `link:../tenon/web`。应用的打包器要能处理 TypeScript 源码。正式验收时核对解析后的 `web/src/index.ts` 和 Go 模块来源；本地链接、包内版本号和一次绿色测试都不能代替锁版验证。见 [SDK 接口 7.4.1](<../docs/01 - 设计文档/框架设计/07 - SDK 接口.md>)。

```ts
import { createClient } from "@tenon/client";

const client = createClient();
await client.start();
const session = client.session("my-session");
await session.open({ create: true });
render(session.get());
const unsubscribe = session.subscribe(render);
await session.send("你好");
```

`render` 是应用提供的回调。`subscribe` 只通知后续变化，首次渲染先读取 `get()`。发送返回不代表回合结束；继续观察会话状态。视图卸载时调用 `unsubscribe()`；确定不再共享该会话时调用 `session.close()`，宿主退出时调用 `client.close()`。

- 浏览器中，`autoTransport()` 优先读非空 `?ws=`，其次在有 `?token=`（含空值）时使用同源 `/api`，否则使用 Wails。Wails 运行时由桌面壳提供，不是包依赖。
- 没有浏览器环境时，显式传入 `createClient({ transport })` 并提供所需平台能力。附件上传依赖浏览器文件和 HTTP 接口。连接方式见 [接入指南](<../docs/00 - 上手指南/05 - 接前端.md>)。
- 重连退避期间点击重试不会把输入排到新连接上，失败项保留。重连后，只有同一次订阅成功且回放完成，才能判断是否重投；新快照本身不代表回放完成。列表事件是易失的，重连后重新查询。
- 插话仅在首次收到 `invalid` 且 `ApiError.reason === "no_active_turn"`、输入仍待发且本地回合和订阅未换代时，才改用普通发送。旧端不带原因时保留失败项，不能按错误文案猜测。反过来，旧客户端仍可能误发，建议两端一起升级。
- `session.retry(client_id)` 不会把失败的插话升级成普通消息。原回合不可确认时，重试可直接返回，应用应检查 `session.get().outbox`，交由用户核对、丢弃或重新输入。若已改用普通发送但回执丢失，重试沿用普通发送和原键。
- 回退前固定用户所见的会话、目标回合和 `if_cursor`（`0` 有效）。`stale` 表示所见历史已过期，刷新后重新确认；`{to: 0}` 是成功。原生 `session.rewind` 在 WS 或 Wails 发出后丢失回执时，`ApiError.reason` 为 `rewind_unknown`，`retry` 为 `false`。这不表示未提交。先核对历史和事件，不自动重发、补偿或发送下一条消息。产品自定义命令默认不做此分类；需要时在创建传输时登记，例如 `createClient({ rewindCommands: { "x.changes.rewind": isRewindResult } })` 或 `wsTransport(url, { rewindCommands })`。登记后，已发出未确认、应答同时带 `result` 与 `error`（按字段是否存在判断，`error: null` 也算）、回执混入 `event`、成功结果未通过校验都返回 `rewind_unknown`，明确拒绝保留原错误。

## 维护边界

| 职责 | 入口 |
|---|---|
| 传输、连接与心跳 | [transport.ts](src/transport.ts) |
| 会话快照、订阅、队列与事件合成 | [session.ts](src/session.ts)、[session-reducer.ts](src/session-reducer.ts) |
| 列表、未结束交互、通知与订阅 | [sessions.ts](src/sessions.ts)、[interactions.ts](src/interactions.ts)、[notices.ts](src/notices.ts)、[store.ts](src/store.ts) |
| 类型与命令 | [wire.gen.ts](src/wire.gen.ts) 由 Go 生成；[commands.ts](src/commands.ts) 手工维护，命令名由 Go 测试比对 |

改动协议时，从仓库根执行 `go test ./appapi/wire -run '^TestTypeScript$' -update` 重新生成类型，用 `go test ./appapi/wire ./transport/bind` 校验。不要手改生成物。客户端在本目录执行：

```bash
pnpm install --frozen-lockfile
pnpm run typecheck
pnpm test
```

与 CI 对齐使用 pnpm 9.15.9。测试依赖不进入应用运行时。此包没有 `build` 脚本，产品界面单独构建。

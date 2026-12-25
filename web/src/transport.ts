// 传输层（protocol 2，docs/01 - 设计文档/06 - 应用协议契约.md 10.9）：对上只暴露 call(cmd, args) 与 onEvent(fn)，外加连接状态。
// 两种实现：
//   - Wails（桌面端）：绑定方法 main.Service.Call(cmd, argsJSON) + Wails 事件 "tenon:event"；不走网络端口。
//     换运行时后后端另发 "tenon:reconnected"（能力 reconnect_event），本层转成与 WebSocket 重连相同的通知。
//   - WebSocket（网页服务）：请求帧 {"id","cmd","args"}，应答帧 {"id","ok","result"|"error"}，事件帧 {"event": Envelope}。
//
// 事件只推连接订阅了的会话。WebSocket 断线重连后服务端的订阅全部丢失：传输层发本地事件 local.reconnected，
// 订阅方从最后收到的游标重新订阅（不漏不重）。本文件不依赖 React 与任何界面代码。

import { ApiError, LOCAL_RECONNECTED, type CommandMap } from "./commands";
import { createStore, type ReadStore } from "./store";
import type { Envelope, ProtocolError } from "./wire.gen";

export type Listener = (e: Envelope) => void;

/** 连接状态：connecting 首次连接中；open 可用；reconnecting 断线后重连中；closed 已关闭（close() 或 Wails 运行时加载失败）。 */
export type ConnectionState = "connecting" | "open" | "reconnecting" | "closed";

export interface Transport {
  call(cmd: string, args: unknown): Promise<unknown>;
  start(emit: Listener, state: (s: ConnectionState) => void): void;
  close(): void;
}

/** Wails 绑定方法的缺省名（Go 端 transport/bind 的 Service.Call）。 */
export const WAILS_METHOD = "main.Service.Call";
/** 装 Envelope 的 Wails 事件缺省名（Go 端 bind 的事件名）。 */
export const WAILS_EVENT = "tenon:event";

export function toApiError(err: unknown): ApiError {
  return callError(err, false);
}

function rewindUnknown(): ApiError {
  return new ApiError({ code: "conflict", message: "rewind acknowledgement lost", retry: false, details: { reason: "rewind_unknown" } });
}

function validRewindResult(result: unknown): boolean {
  const target = (result as { to?: unknown } | null)?.to;
  return typeof target === "number" && Number.isSafeInteger(target) && target >= 0;
}

/** 判断扩展命令的成功结果能否确认；返回 true 才算成功。 */
export type ResultCheck = (result: unknown) => boolean;

/** 回执保护：登记的命令与原生 session.rewind 一样，发出后回执不确定时返回不可重试的 conflict / rewind_unknown。 */
export interface ReceiptOptions {
  /**
   * 扩展命令名 → 成功结果校验。适合发出后可能已产生副作用、不能自动重发或补偿的产品命令（如带文件的回退）。
   * 以下情形按结果未知处理：已发出后断线、关闭或 Wails 换运行时；应答同时带 result 与 error；
   * ok 不是布尔值；失败缺少错误码；成功结果未通过校验或校验抛错。明确的协议拒绝保留原错误。
   * 传输创建时复制登记表，之后修改原对象不生效。session.rewind 固定使用内置校验，不能登记。
   */
  rewindCommands?: Record<string, ResultCheck>;
}

function receiptGuard(opts: ReceiptOptions = {}): (cmd: string) => ResultCheck | undefined {
  const checks = new Map<string, ResultCheck>();
  for (const [name, check] of Object.entries(opts.rewindCommands ?? {})) {
    if (!name || name === "session.rewind" || typeof check !== "function") {
      throw new TypeError(`invalid rewind command registration: ${JSON.stringify(name)}`);
    }
    checks.set(name, check);
  }
  return (cmd) => (cmd === "session.rewind" ? validRewindResult : checks.get(cmd));
}

function confirmed(check: ResultCheck, result: unknown): boolean {
  try {
    return check(result) === true;
  } catch {
    return false;
  }
}

function callError(err: unknown, rewind: boolean): ApiError {
  if (err instanceof ApiError) return err;
  const msg = err instanceof Error ? err.message : String(err);
  try {
    const b = JSON.parse(msg) as ProtocolError;
    if (b && typeof b.code === "string" && b.code) return new ApiError(b);
  } catch {
    /* 非 JSON 错误文本 */
  }
  if (rewind) return rewindUnknown();
  return new ApiError({ code: "internal", message: msg, retry: false });
}

function local(kind: string): Envelope {
  return { v: 2, session: "", kind, at: Date.now(), data: {} };
}

// ---- Wails ----

/** Wails 运行时里传输层用到的部分（测试可传假的）。 */
export interface WailsRuntime {
  Call: { ByName(name: string, ...args: unknown[]): Promise<unknown> };
  Events: { On(name: string, cb: (ev: { data: unknown }) => void): () => void };
}

/**
 * 桌面端换了运行时（runtime.reload，后端 bind.SwapAPI）之后发的 Wails 事件；与 Go 端 bind.ReconnectedEvent 同值。
 * 旧连接上的订阅已作废。传输层收到后按 WebSocket 重连的同一条路径通知上层：状态 reconnecting → open，再发 local.reconnected。
 * 后端在 hello 里报能力 reconnect_event 表示会发这个通知。
 */
export const WAILS_RECONNECTED_EVENT = "tenon:reconnected";

/** Wails 传输用到的名字；缺省与 Go 端 transport/bind 一致，后端改了登记名时才需要传。 */
export interface WailsNames {
  /** 绑定方法名，缺省 WAILS_METHOD。 */
  method?: string;
  /** 事件名，缺省 WAILS_EVENT。 */
  event?: string;
  /** 换运行时通知的事件名，缺省 WAILS_RECONNECTED_EVENT。 */
  reconnectedEvent?: string;
}

/**
 * Wails 传输。运行时由 Wails 资源服务器在 /wails/runtime.js 提供；不打包、不引 npm 依赖。
 * 参数可以是运行时地址，也可以直接给运行时（测试用）；names 覆盖方法与事件名；opts 登记需要回执保护的扩展命令。
 */
export function wailsTransport(
  runtime: string | Promise<WailsRuntime> = "/wails/runtime.js",
  names: WailsNames = {},
  opts: ReceiptOptions = {},
): Transport {
  const guard = receiptGuard(opts);
  const WAILS_METHOD_NAME = names.method ?? WAILS_METHOD;
  const WAILS_EVENT_NAME = names.event ?? WAILS_EVENT;
  const WAILS_RECONNECTED_NAME = names.reconnectedEvent ?? WAILS_RECONNECTED_EVENT;
  const loading = typeof runtime === "string" ? (import(/* @vite-ignore */ runtime) as Promise<WailsRuntime>) : runtime;
  let stopLoading!: () => void;
  const stopped = new Promise<undefined>((resolve) => { stopLoading = () => resolve(undefined); });
  const rt = Promise.race([loading, stopped]).catch(error => { throw toApiError(error); });
  let off: (() => void) | null = null;
  let closed = false;
  let rewinds = new Set<(error: ApiError) => void>();
  const invalidateRewinds = () => {
    for (const reject of rewinds) reject(rewindUnknown());
    rewinds = new Set();
  };
  return {
    async call(cmd, args) {
      const check = guard(cmd);
      const rewind = check !== undefined;
      const current = rewinds;
      const bridge = await rt;
      if (!bridge || closed || (rewind && current !== rewinds)) {
        throw new ApiError({ code: "internal", message: closed ? "connection closed" : "runtime changed", retry: false });
      }
      let sent = false;
      let cancel: ((error: ApiError) => void) | undefined;
      try {
        const payload = args === undefined ? "" : JSON.stringify(args);
        const invalidated = rewind ? new Promise<never>((_, reject) => {
          cancel = reject;
          current.add(reject);
        }) : undefined;
        const request = bridge.Call.ByName(WAILS_METHOD_NAME, cmd, payload);
        sent = true;
        const out = invalidated ? await new Promise<unknown>((resolve, reject) => {
          request.then(resolve, reject);
          invalidated.then(resolve, reject);
        }) : await request;
        const result = typeof out === "string" && out !== "" ? JSON.parse(out) : out;
        if (check && !confirmed(check, result)) throw rewindUnknown();
        return result;
      } catch (error) {
        throw callError(error, rewind && sent);
      } finally {
        if (cancel) current.delete(cancel);
      }
    },
    start(emit, state) {
      state("connecting");
      rt.then(
        (r) => {
          if (closed || !r) return;
          const offEvent = r.Events.On(WAILS_EVENT_NAME, (ev) => {
            if (closed) return;
            const d = ev?.data;
            if (d && typeof d === "object") emit(d as Envelope);
          });
          // 与 wsTransport 断线重连同一条路径（onclose → reconnecting，onopen → open + local.reconnected）：
          // 后端已在新连接上，没有订阅；订阅方从最后收到的游标重新订阅，外壳据此重新 hello。
          const offReconnected = r.Events.On(WAILS_RECONNECTED_NAME, () => {
            if (closed) return;
            invalidateRewinds();
            state("reconnecting");
            if (closed) return;
            state("open");
            if (closed) return;
            emit(local(LOCAL_RECONNECTED));
          });
          off = () => {
            offEvent();
            offReconnected();
          };
          state("open");
        },
        () => {
          if (!closed) state("closed");
        },
      );
    },
    close() {
      closed = true;
      stopLoading();
      invalidateRewinds();
      off?.();
      off = null;
    },
  };
}

// ---- WebSocket ----

interface Pending {
  check?: ResultCheck;
  resolve(v: unknown): void;
  reject(e: unknown): void;
}

/** 心跳间隔：每隔这么久发一次 {"ping":n}（服务端 HeartbeatInterval 同值；服务端 60 s 收不到任何帧就断开）。 */
export const HEARTBEAT_MS = 25_000;
/** 发出心跳后这么久没收到任何帧，判定连接已死（电脑休眠、网络切换留下的半开连接），主动关掉走重连。 */
export const HEARTBEAT_TIMEOUT_MS = 10_000;

/** WebSocket 传输选项。 */
export interface WSOptions extends ReceiptOptions {
  heartbeatMs?: number;
  heartbeatTimeoutMs?: number;
}

/** WebSocket 传输。断线后按退避自动重连（1s 起，最多 10s）；心跳见 HEARTBEAT_MS；回执保护见 ReceiptOptions。 */
export function wsTransport(url: string, opts: WSOptions = {}): Transport {
  const guard = receiptGuard(opts);
  const beatMs = opts.heartbeatMs ?? HEARTBEAT_MS;
  const beatTimeoutMs = opts.heartbeatTimeoutMs ?? HEARTBEAT_TIMEOUT_MS;
  let ws: WebSocket | null = null;
  let open: Promise<WebSocket> | null = null;
  let rejectOpen: ((error: ApiError) => void) | undefined;
  let reconnect: ReturnType<typeof setTimeout> | undefined;
  let seq = 0;
  let everOpen = false;
  let closed = false;
  let delay = 1000;
  let emit: Listener = () => {};
  let setState: (s: ConnectionState) => void = () => {};
  const pending = new Map<string, Pending>();
  let beat: ReturnType<typeof setInterval> | undefined;
  let deadline: ReturnType<typeof setTimeout> | undefined;
  const stopBeat = () => {
    clearInterval(beat);
    clearTimeout(deadline);
    beat = deadline = undefined;
  };
  // 收到任何帧都算活着：取消等 pong 的计时。
  const alive = () => {
    clearTimeout(deadline);
    deadline = undefined;
  };
  const startBeat = (s: WebSocket) => {
    stopBeat();
    beat = setInterval(() => {
      if (s.readyState !== WebSocket.OPEN) return;
      s.send(JSON.stringify({ ping: ++seq }));
      if (deadline === undefined) deadline = setTimeout(() => s.close(), beatTimeoutMs);
    }, beatMs);
  };

  const disconnected = () => new ApiError({ code: "internal", message: closed ? "connection closed" : "connection lost", retry: !closed });
  const reset = () => {
    stopBeat();
    ws = null;
    open = null;
    rejectOpen?.(disconnected());
    rejectOpen = undefined;
    for (const request of pending.values()) {
      request.reject(request.check ? rewindUnknown() : new ApiError({ code: "internal", message: "connection lost", retry: true }));
    }
    pending.clear();
  };

  const connect = (): Promise<WebSocket> => {
    if (closed) return Promise.reject(disconnected());
    if (open) return open;
    clearTimeout(reconnect);
    open = new Promise((resolve, reject) => {
      const socket = new WebSocket(url);
      ws = socket;
      rejectOpen = reject;
      socket.onopen = () => {
        if (socket !== ws) {
          socket.close();
          return;
        }
        rejectOpen = undefined;
        delay = 1000;
        startBeat(socket);
        resolve(socket);
        setState("open");
        if (everOpen && !closed) emit(local(LOCAL_RECONNECTED)); // 新连接上没有订阅：通知订阅方重新订阅
        everOpen = true;
      };
      socket.onerror = () => reject(new ApiError({ code: "internal", message: "websocket connect failed", retry: true }));
      socket.onclose = () => {
        if (socket !== ws) return;
        reset();
        reconnect = setTimeout(() => void connect().catch(() => {}), delay * (0.8 + 0.4 * Math.random()));
        delay = Math.min(delay * 2, 10000);
        setState(everOpen ? "reconnecting" : "connecting");
      };
      socket.onmessage = (message) => {
        if (socket !== ws) return;
        alive();
        let f: { id?: string; ok?: boolean; result?: unknown; error?: ProtocolError; event?: Envelope };
        try {
          f = JSON.parse(String(message.data));
        } catch {
          return;
        }
        if (!f || typeof f !== "object") return;
        // 受保护的请求按字段是否存在判断：值为 false / 0 / null / "" 也算出现。关联到它的帧混入 event 时
        // 先于事件派发拒绝为结果未知，混入的事件不派发。
        const has = (key: string) => Object.hasOwn(f, key);
        const guarded = typeof f.id === "string" ? pending.get(f.id) : undefined;
        if (guarded?.check) {
          pending.delete(f.id!);
          const success = f.ok === true && !has("error") && !has("event") && confirmed(guarded.check, f.result);
          const failure = f.ok === false && has("error") && !has("result") && !has("event")
            && typeof f.error?.code === "string" && f.error.code !== "";
          if (success) guarded.resolve(f.result);
          else if (failure) guarded.reject(new ApiError(f.error!));
          else guarded.reject(rewindUnknown());
          return;
        }
        if (f.event) {
          emit(f.event);
          return;
        }
        if (f.id === undefined) return;
        const p = pending.get(f.id);
        if (!p) return;
        pending.delete(f.id);
        if (f.ok) p.resolve(f.result);
        else p.reject(new ApiError(f.error ?? { code: "internal", message: "unknown error", retry: false }));
      };
    });
    return open;
  };

  return {
    async call(cmd, args) {
      const socket = ws?.readyState === WebSocket.OPEN ? ws : await connect();
      if (socket !== ws || socket.readyState !== WebSocket.OPEN) throw disconnected();
      const id = String(++seq);
      return new Promise((resolve, reject) => {
        pending.set(id, { check: guard(cmd), resolve, reject });
        try {
          socket.send(JSON.stringify({ id, cmd, args: args ?? {} }));
        } catch (e) {
          pending.delete(id);
          reject(toApiError(e));
        }
      });
    },
    start(fn, state) {
      emit = fn;
      setState = state;
      state("connecting");
      void connect().catch(() => {});
    },
    close() {
      if (closed) return;
      closed = true;
      clearTimeout(reconnect);
      const socket = ws;
      reset();
      socket?.close();
      setState("closed");
    },
  };
}

/** 按页面地址选择传输：URL 带 ?ws=<地址> 或 ?token=<令牌>（同源 /api）时用 WebSocket，否则用 Wails。opts 对两种传输都生效。 */
export function autoTransport(loc: Location = location, opts: ReceiptOptions = {}): Transport {
  const q = new URLSearchParams(loc.search);
  const ws = q.get("ws");
  const token = q.get("token");
  if (ws) return wsTransport(ws, opts);
  if (token !== null) {
    const proto = loc.protocol === "https:" ? "wss:" : "ws:";
    return wsTransport(`${proto}//${loc.host}/api?token=${encodeURIComponent(token)}`, opts);
  }
  return wailsTransport(undefined, {}, opts);
}

/** 连接：类型化的 call、事件订阅与连接状态。由 createClient 持有；也可直接用。 */
export interface Connection {
  call<K extends keyof CommandMap>(cmd: K, args: CommandMap[K][0]): Promise<CommandMap[K][1]>;
  onEvent(fn: Listener): () => void;
  state: ReadStore<ConnectionState>;
  close(): void;
}

export function connect(t: Transport): Connection {
  const listeners = new Set<Listener>();
  const state = createStore<ConnectionState>("connecting");
  t.start(
    (e) => {
      for (const l of [...listeners]) l(e);
    },
    (s) => state.set(s),
  );
  return {
    call: (cmd, args) => t.call(cmd, args) as never,
    onEvent(fn) {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
    state,
    close() {
      listeners.clear();
      t.close();
      state.set("closed");
    },
  };
}

/** 客户端幂等键（send / steer / create / fork / interaction.respond 的 client_id）。 */
export function clientID(): string {
  const c = globalThis.crypto as Crypto | undefined;
  if (c && "randomUUID" in c) return c.randomUUID();
  return Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 10);
}

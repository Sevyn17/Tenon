// 一个会话的客户端状态（protocol 2，docs/01 - 设计文档/06 - 应用协议契约.md 10.2）。负责 I/O，状态合成交给纯 reducer（session-reducer.ts）。
//
// 一致性：先 session.get 取快照，再取日志尾部，再从快照的 cursor 往后 session.subscribe——快照之后的变化一定在 cursor 之后，
// 订阅回放不漏不重。session.lagged（背压断开）与 local.reconnected（断线重连）时从最后收到的持久游标重新订阅；
// 游标过期（cursor_expired）时整个重新加载。
//
// 发送：每条输入带 client_id（幂等键）；失败的留在 outbox 里可重发，成功后等 turn.started.inputs / 条目的 client_ids 收掉。
// 已打开、订阅还在建立时，send 先等订阅建好再发（否则很快结束的回合，其 turn.ended 等事件会在订阅前发完）。

import type { Connection } from "./transport";
import { clientID } from "./transport";
import { ApiError, LOCAL_RECONNECTED } from "./commands";
import { createStore, type ReadStore } from "./store";
import { applySnapshot, initialState, mergeEntries, reduce, type SessionState } from "./session-reducer";
import type { CursorRef, Entry, EntryAppended, Envelope, InvalidReason, Part, SessionSnapshot, TurnStarted } from "./wire.gen";

const NO_ACTIVE_TURN: InvalidReason = "no_active_turn";

/** 首屏与每次向上翻页取多少条。 */
export const PAGE = 50;

/** 一条待发送 / 发送失败的输入。 */
export interface Outgoing {
  client_id: string;
  text: string;
  content?: Part[];
  state: "sending" | "sent" | "failed";
  steer: boolean;
  /** 回合中按排队发送（session.send {queue: true}，能力 send.queue）：不插进当前回合。 */
  queue?: boolean;
  error?: string;
}

export interface SendOptions {
  /** 回合进行中时排队（回合结束后按顺序各开一回合）而不是插话；空闲时等同普通发送。需要能力 send.queue。 */
  queue?: boolean;
}

export interface SessionView extends SessionState {
  outbox: Outgoing[];
  loadingOlder: boolean;
}

export interface SessionStore extends ReadStore<SessionView> {
  readonly id: string;
  /** 取快照、日志尾部并订阅。create 为真时会话不存在就新建（显式新建，服务端不隐式建）。 */
  open(opts?: { create?: boolean }): Promise<void>;
  /** 取消订阅；之后的事件不再合成。与 open 成对调用（引用计数，最后一个 close 才真正退订）。 */
  close(): void;
  /** 向上翻一页。 */
  loadOlder(): Promise<void>;
  /** 发送：空闲时开回合；回合中按插话（steer），opts.queue 时排队。 */
  send(text: string, content?: Part[], opts?: SendOptions): Promise<void>;
  /** 取消一条排队中的输入（session.unqueue）；false = 已经开始处理或已取消。 */
  unqueue(id: string): Promise<boolean>;
  /** 重发一条失败的输入。 */
  retry(clientID: string): Promise<void>;
  /** 丢掉一条失败的输入。 */
  discard(clientID: string): void;
  cancel(): Promise<void>;
}

export interface SessionStoreOptions {
  /** 每次取到快照时调用（交互 store 用它补上快照里的 interactions：订阅前就打开的交互不会漏掉）。 */
  onSnapshot?: (snap: SessionSnapshot) => void;
  /** 最后一个打开者关闭后调用（client 据此淘汰 opened 里的实例）。 */
  onClose?: () => void;
}

interface Subscription {
  id: string;
  generation: number;
  allowUntagged: boolean;
  confirmed: boolean;
  synced?: Envelope;
}

function acknowledge(outbox: Outgoing[], ids: string[]) {
  if (!outbox.length || !ids.length) return outbox;
  const confirmed = new Set(ids);
  return outbox.filter((message) => !confirmed.has(message.client_id));
}

function acknowledgeEntries(outbox: Outgoing[], entries: Entry[]) {
  return outbox.length ? acknowledge(outbox, entries.flatMap((item) => item.client_ids ?? [])) : outbox;
}

export function createSessionStore(conn: Connection, id: string, hooks: SessionStoreOptions = {}): SessionStore {
  const store = createStore<SessionView>({ ...initialState(id), outbox: [], loadingOlder: false });
  let gen = 0; // 加载代次：重新加载或关闭后，旧请求的结果丢弃
  let off: (() => void) | null = null;
  let refs = 0;
  let pageReady = false;
  let pageGeneration = 0;
  let refillTo = 0;
  let subscription: Subscription | undefined;
  let replay: Promise<void> | undefined;
  let finishReplay: (() => void) | undefined;
  let turnFailures = new WeakSet<Outgoing>();
  let createIfMissing = false;
  // 正在进行的加载（快照 → 尾部 → 订阅）。send 先等它：订阅建立之前发出的输入，回合很快结束时
  // turn.ended、interaction.opened 会在订阅前发完，本端就收不到（docs/50 M2，协议T3）。
  let loading: Promise<void> | null = null;

  const patch = (f: (v: SessionView) => SessionView) => store.update(f);
  const setState = (f: (s: SessionState) => SessionState) =>
    patch((v) => ({ ...v, ...f(v) }));

  const loadOlder = async () => {
    const view = store.get();
    const to = view.entries[0]?.idx ?? refillTo;
    if (!pageReady || view.loadingOlder || to <= 0) return;
    const from = Math.max(to - PAGE, 0);
    const generation = pageGeneration;
    patch((state) => ({ ...state, loadingOlder: true }));
    try {
      const page = await conn.call("session.entries", { session: id, from, to });
      if (generation !== pageGeneration) return;
      const before = Math.min(to, store.get().entries[0]?.idx ?? to);
      const entries = (page.entries ?? []).filter((item) => item.idx >= from && item.idx < before);
      if (entries.length) refillTo = 0;
      patch((state) => ({ ...state, ...mergeEntries(state, entries), outbox: acknowledgeEntries(state.outbox, entries) }));
    } catch (error) {
      if (generation === pageGeneration) throw error;
    } finally {
      if (generation === pageGeneration) patch((state) => ({ ...state, loadingOlder: false }));
    }
  };

  const refill = () => {
    if (refillTo > 0) void loadOlder().catch(() => {});
  };

  const loadError = async (error: unknown, generation: number) => {
    // 只等待明确的换代冲突。重连或关闭会结束旧 replay；通知未到也不能永久卡住加载。
    if (error instanceof ApiError && error.code === "conflict" && error.reason === "runtime_rebuilding") {
      let timer: ReturnType<typeof setTimeout>;
      await Promise.race([replay, new Promise<void>(resolve => { timer = setTimeout(resolve, 10_000); })]);
      clearTimeout(timer!);
    }
    if (generation === gen) setState((s) => ({ ...s, status: "error", error: error instanceof Error ? error.message : String(error) }));
  };

  const subscribe = async (after: number, generation: number, retryExpired: boolean) => {
    if (generation !== gen) return;
    const attempt: Subscription = {
      id: clientID(), generation, confirmed: false, allowUntagged: !subscription || !!subscription.synced,
    };
    subscription = attempt;
    try {
      await conn.call("session.subscribe", { session: id, after, subscription_id: attempt.id });
      if (generation !== gen) return;
      attempt.confirmed = true;
      setState((state) => ({ ...(attempt.synced ? reduce(state, attempt.synced) : state), status: "ready", error: undefined }));
      refill();
    } catch (error) {
      if (generation !== gen) return;
      subscription = undefined;
      if (retryExpired && error instanceof ApiError && error.code === "cursor_expired") return load(false, undefined, false);
      return loadError(error, generation);
    }
  };

  const onEvent = (ev: Envelope) => {
    if (ev.kind === LOCAL_RECONNECTED || (ev.session === id && ev.kind === "session.lagged")) {
      let after = store.get().cursor;
      if (ev.kind === "session.lagged") {
        const lagged = ev.data as CursorRef;
        if (lagged.subscription_id && (subscription?.generation !== gen || lagged.subscription_id !== subscription.id)) return;
        subscription = undefined;
        after = Math.min(after, lagged.cursor);
      }
      void (pageReady ? load(false, after) : load(createIfMissing));
      return;
    }
    if (ev.session !== id) return;
    if (ev.kind === "session.synced") {
      if (subscription?.generation !== gen || subscription.synced) return;
      const { subscription_id } = ev.data as CursorRef;
      if (subscription_id ? subscription_id !== subscription.id : !subscription.allowUntagged) {
        if (!subscription_id) finishReplay?.();
        return;
      }
      subscription.synced = ev;
      if (!subscription.confirmed) return;
      finishReplay?.();
    }
    const view = store.get();
    const next = reduce(view, ev);
    if (next === view) return;
    if (ev.kind === "turn.started" || ev.kind === "log.rewound" || (view.runState === "idle" && next.runState === "running")) {
      turnFailures = new WeakSet();
    }
    let { outbox, loadingOlder } = view;
    if (ev.kind === "turn.started") {
      outbox = acknowledge(outbox, (ev.data as TurnStarted).inputs ?? []);
    } else if (ev.kind === "entry.appended") {
      outbox = acknowledgeEntries(outbox, [(ev.data as EntryAppended).entry]);
    } else if (ev.kind === "log.rewound") {
      pageGeneration++;
      loadingOlder = false;
      refillTo = next.entries.length ? 0 : next.len;
    }
    store.set({ ...view, ...next, outbox, loadingOlder });
    if (ev.kind === "log.rewound") refill();
  };

  const load = (create: boolean, after?: number, retryExpired = true): Promise<void> => {
    const g = ++gen;
    turnFailures = new WeakSet();
    finishReplay?.();
    replay = new Promise<void>((resolve) => { finishReplay = resolve; });
    pageGeneration++;
    if (after === undefined) {
      pageReady = false;
      refillTo = 0;
      createIfMissing = create;
    }
    const p = (async () => {
      patch((state) => ({ ...state, status: "loading", loadingOlder: false, error: undefined, streams: [], tools: [], retry: null, queued: [] }));
      try {
        let snap: SessionSnapshot;
        try {
          snap = await conn.call("session.get", { session: id });
        } catch (e) {
          if (g !== gen) return;
          if (!(create && e instanceof ApiError && e.code === "not_found")) throw e;
          snap = await conn.call("session.create", { session: id });
        }
        if (g !== gen) return;
        if (after !== undefined && snap.cursor < store.get().cursor) {
          await subscribe(after, g, retryExpired);
          return;
        }
        hooks.onSnapshot?.(snap);
        if (after !== undefined) {
          setState((state) => ({ ...applySnapshot(state, snap), cursor: state.cursor }));
          await subscribe(after, g, retryExpired);
          return;
        }
        const page = await conn.call("session.entries", { session: id, tail: PAGE });
        if (g !== gen) return;
        pageReady = true;
        const entries = page.entries ?? [];
        const fresh = mergeEntries(applySnapshot(initialState(id), snap), entries, page.base, page.len);
        patch((view) => ({ ...view, ...fresh, status: "ready", error: undefined, closed: undefined, outbox: acknowledgeEntries(view.outbox, entries) }));
        await subscribe(snap.cursor, g, retryExpired);
      } catch (e) {
        if (g !== gen) return;
        return loadError(e, g);
      }
    })();
    loading = p;
    void p.finally(() => {
      if (loading === p) loading = null;
      if (g === gen && (subscription?.generation !== g || subscription.synced)) finishReplay?.();
    });
    return p;
  };

  const disconnected = () => ["reconnecting", "closed"].includes(conn.state.get());

  const deliver = async (o: Outgoing, origin: WeakSet<Outgoing>, retrying = false) => {
    let steer = o.steer;
    const current = () => origin === turnFailures && !disconnected() && !store.get().closed && store.get().outbox.includes(o);
    try {
      if ((retrying || o.steer) && !current()) throw new ApiError({ code: "conflict", message: "turn changed", retry: false, details: { reason: "stale" } });
      if (o.queue) {
        const r = await conn.call("session.send", {
          session: id,
          client_id: o.client_id,
          queue: true,
          ...(o.content?.length ? { content: o.content } : { text: o.text }),
        });
        // 进了服务端队列：由 queued（快照 / queue.changed）显示，outbox 不再挂着
        if (r?.queued) {
          patch((v) => ({ ...v, outbox: v.outbox.filter((x) => x.client_id !== o.client_id) }));
          return;
        }
      } else if (o.steer) {
        try {
          await conn.call("session.steer", { session: id, text: o.text, client_id: o.client_id });
        } catch (error) {
          if (retrying || !current() || !(error instanceof ApiError) || error.code !== "invalid" || error.reason !== NO_ACTIVE_TURN) throw error;
          steer = false;
          await conn.call("session.send", { session: id, text: o.text, client_id: o.client_id });
        }
      } else {
        await conn.call("session.send", {
          session: id,
          client_id: o.client_id,
          ...(o.content?.length ? { content: o.content } : { text: o.text }),
        });
      }
      patch((view) => ({ ...view, outbox: view.outbox.map((item) => item === o ? { ...item, steer, state: "sent" } : item) }));
    } catch (error) {
      const failed: Outgoing = { ...o, steer, state: "failed", error: error instanceof Error ? error.message : String(error) };
      if (steer) origin.add(failed);
      patch((view) => ({ ...view, outbox: view.outbox.map((item) => item === o ? failed : item) }));
      throw error;
    }
  };

  return {
    id,
    get: store.get,
    subscribe: store.subscribe,
    async open(opts) {
      // 引用计数：对话区与面板可能同时打开同一会话，只有第一个打开者加载、最后一个关闭者退订。
      refs++;
      if (refs > 1) {
        if (opts?.create && store.get().status === "error") await load(true);
        return;
      }
      if (!off) off = conn.onEvent(onEvent);
      await load(!!opts?.create);
    },
    close() {
      if (refs === 0) return;
      refs--;
      if (refs > 0) return;
      gen++;
      turnFailures = new WeakSet();
      finishReplay?.();
      pageGeneration++;
      pageReady = false;
      subscription = undefined;
      off?.();
      off = null;
      hooks.onClose?.();
      void conn.call("session.unsubscribe", { session: id }).catch(() => {});
    },
    loadOlder,
    async send(text, content, opts) {
      const t = text.trim();
      if (!t && !content?.length) return;
      const running = store.get().runState === "running";
      const queue = !!opts?.queue && running;
      const o: Outgoing = { client_id: clientID(), text: t, content, state: "sending", steer: running && !queue && !content?.length, ...(queue ? { queue } : {}) };
      const origin = turnFailures;
      patch((v) => ({ ...v, outbox: [...v.outbox, o] }));
      // 已有人打开本会话、订阅还没建好：等它建好再发（加载失败也照发，失败原因由加载自己报）。
      while (refs > 0 && loading) await loading;
      await deliver(o, origin);
    },
    async retry(cid) {
      if (disconnected()) return;
      const failed = () => store.get().outbox.find((item) => item.client_id === cid && item.state === "failed");
      if (gen > 0) {
        if (!refs || !failed()) return;
        const generation = gen;
        if (loading) await Promise.race([loading, replay]);
        if (generation !== gen || !failed()) return;
        await replay;
        if (generation !== gen || subscription?.generation !== gen || !subscription.confirmed || !subscription.synced) return;
      }
      const o = failed();
      if (!o || disconnected()) return;
      const origin = turnFailures;
      if (o.steer && (!origin.has(o) || store.get().runState !== "running" || store.get().closed)) return;
      const again = { ...o, state: "sending" as const, error: undefined };
      patch((v) => ({ ...v, outbox: v.outbox.map((x) => (x.client_id === cid ? again : x)) }));
      await deliver(again, origin, true);
    },
    discard(cid) {
      patch((v) => ({ ...v, outbox: v.outbox.filter((x) => x.client_id !== cid) }));
    },
    async cancel() {
      await conn.call("session.cancel", { session: id });
    },
    async unqueue(qid) {
      const r = await conn.call("session.unqueue", { session: id, id: qid });
      if (r.removed) setState((s) => ({ ...s, queued: s.queued.filter((q) => q.id !== qid) }));
      return !!r.removed;
    },
  };
}

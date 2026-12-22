import { describe, expect, it } from "vitest";
import { ApiError, LOCAL_RECONNECTED } from "./commands";
import { createClient, hasOlder } from "./index";
import type { Transport } from "./transport";
import type { Entry, Envelope, SessionSnapshot } from "./wire.gen";

const snap = (over: Partial<SessionSnapshot> = {}): SessionSnapshot => ({
  id: "s",
  title: "",
  run_state: "idle",
  settings: { max_steps: 0 },
  log: { base: 0, len: 0 },
  interactions: [],
  cursor: 5,
  ...over,
});

const entry = (idx: number, client_ids?: string[]): Entry => ({
  id: `e${idx}`,
  idx,
  turn: 1,
  at: 0,
  item: { kind: "assistant" },
  ...(client_ids ? { client_ids } : {}),
});

type Handler = (args: Record<string, unknown>) => unknown;

function fake(handlers: Record<string, Handler>) {
  const calls: { cmd: string; args: Record<string, unknown> }[] = [];
  let emit: (e: Envelope) => void = () => {};
  const t: Transport = {
    async call(cmd, args) {
      calls.push({ cmd, args: args as Record<string, unknown> });
      const h = handlers[cmd];
      return h ? await h(args as Record<string, unknown>) : {};
    },
    start(e) {
      emit = e;
    },
    close() {},
  };
  return { t, calls, emit: (e: Envelope) => emit(e) };
}

const flush = () => new Promise((resolve) => setTimeout(resolve, 0));
const reconnect: Envelope = { v: 2, session: "", kind: LOCAL_RECONNECTED, at: 0, data: {} };
const event = (kind: string, data: unknown, cursor?: number): Envelope => ({ v: 2, session: "s", kind, at: 0, data, cursor });
const page = (from: number, to: number) => ({ base: 0, len: to, entries: Array.from({ length: to - from }, (_, offset) => entry(from + offset)) });

function pending<Result>() {
  let resolve!: (result: Result) => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<Result>((accept, fail) => { resolve = accept; reject = fail; });
  return { promise, resolve, reject };
}

describe("SessionStore断线 /背压恢复", () => {
  it("仅在回放完成后接纳被过滤事件的游标，兼容未回显订阅标识的旧端", async () => {
    let current = snap({ cursor: 8 });
    const transport = fake({ "session.get": () => current, "session.entries": () => page(0, 0) });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(event("session.synced", { cursor: 8 }));
    current = snap({ cursor: 9 });
    transport.emit(reconnect);
    await flush();
    expect(session.get().cursor).toBe(8);
    transport.emit(event("session.synced", { cursor: 9 }));
    expect(session.get().cursor).toBe(9);
    transport.emit(reconnect);
    await flush();
    expect(transport.calls.filter((call) => call.cmd === "session.subscribe").map((call) => call.args.after)).toEqual([8, 8, 9]);
    client.close();
  });

  it("同步帧可以先于订阅应答，失败丢弃、成功再接纳，不能倒退", async () => {
    const failed = pending<void>();
    const accepted = pending<void>();
    const attempts: unknown[] = [];
    const transport = fake({
      "session.get": () => snap({ cursor: attempts.length ? 9 : 5 }),
      "session.entries": () => page(0, 0),
      "session.subscribe": ({ subscription_id }) => {
        attempts.push(subscription_id);
        if (attempts.length > 1) {
          transport.emit(event("session.synced", { cursor: 9, subscription_id }));
          return attempts.length === 2 ? failed.promise : accepted.promise;
        }
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(reconnect);
    await flush();
    expect(session.get().cursor).toBe(5);
    failed.reject(new Error("响应丢失"));
    await flush();
    expect(session.get()).toMatchObject({ cursor: 5, status: "error" });
    transport.emit(reconnect);
    await flush();
    expect(session.get().cursor).toBe(5);
    accepted.resolve();
    await flush();
    expect(session.get()).toMatchObject({ cursor: 9, status: "ready" });
    transport.emit(event("session.synced", { cursor: 7, subscription_id: attempts[2] }));
    expect(session.get().cursor).toBe(9);
    expect(transport.calls.filter((call) => call.cmd === "session.subscribe").map((call) => call.args.after)).toEqual([5, 5, 5]);
    client.close();
  });

  it("重叠订阅只认当前同步和背压帧，旧应答、旧帧及来源不明的同步帧均不能跳过回放", async () => {
    const older = pending<void>();
    const attempts: unknown[] = [];
    const transport = fake({
      "session.get": () => snap({ cursor: attempts.length ? 9 : 5 }),
      "session.entries": () => page(0, 0),
      "session.subscribe": ({ subscription_id }) => {
        attempts.push(subscription_id);
        if (attempts.length === 2) return older.promise;
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(reconnect);
    await flush();
    transport.emit(reconnect);
    await flush();
    expect(new Set(attempts).size).toBe(3);
    transport.emit(event("session.synced", { cursor: 99, subscription_id: attempts[1] }));
    transport.emit(event("session.synced", { cursor: 99 }));
    transport.emit(event("session.lagged", { cursor: 2, subscription_id: attempts[1] }));
    older.resolve();
    await flush();
    expect(attempts).toHaveLength(3);
    expect(session.get().cursor).toBe(5);
    transport.emit(event("entry.appended", { entry: entry(0) }, 8));
    transport.emit(event("session.synced", { cursor: 9, subscription_id: attempts[2] }));
    expect(session.get()).toMatchObject({ entries: [entry(0)], cursor: 9 });
    client.close();
  });

  it("订阅失败后只从已应用的游标重连，迟到的回退不截断新条目", async () => {
    let current = snap();
    let fail = false;
    const transport = fake({
      "session.get": () => current,
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
      "session.subscribe": () => {
        if (fail) throw new Error("断线");
        return {};
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    current = snap({ cursor: 9, log: { base: 0, len: 1 } });
    fail = true;
    transport.emit(reconnect);
    await flush();
    expect(session.get()).toMatchObject({ status: "error", cursor: 5 });
    fail = false;
    transport.emit(reconnect);
    await flush();
    expect(session.get()).toMatchObject({ status: "ready", cursor: 5 });
    const rewind = { v: 2, session: "s", kind: "log.rewound", at: 0, cursor: 8, data: { to: 0 } };
    transport.emit(rewind);
    transport.emit({ v: 2, session: "s", kind: "entry.appended", at: 0, cursor: 9, data: { entry: entry(0) } });
    transport.emit(rewind);
    transport.emit({ v: 2, session: "s", kind: "entry.appended", at: 0, cursor: 9, data: { entry: entry(2) } });
    expect(session.get().entries).toEqual([entry(0)]);
    transport.emit(reconnect);
    await flush();
    expect(transport.calls.filter((call) => call.cmd === "session.subscribe").map((call) => call.args.after)).toEqual([5, 5, 5, 9]);
    client.close();
  });

  it("过期后用新尾页替换旧记录与长度，不能由快照先行推进游标", async () => {
    let current = snap({ log: { base: 0, len: 3 } });
    let release!: () => void;
    const gate = new Promise<void>((resolve) => (release = resolve));
    const transport = fake({
      "session.get": () => current,
      "session.entries": async () => {
        if (current.cursor === 5) return { entries: [entry(0), entry(1), entry(2)], base: 0, len: 3 };
        await gate;
        return { entries: [entry(0)], base: 0, len: 1 };
      },
      "session.subscribe": ({ after }) => {
        if (after === 5 && current.cursor === 9) throw new ApiError({ code: "cursor_expired", message: "过期", retry: false });
        return {};
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    current = snap({ cursor: 9, log: { base: 0, len: 1 } });
    transport.emit({ v: 2, session: "s", kind: "session.lagged", at: 0, data: { cursor: 7 } });
    await flush();
    expect(session.get().cursor).toBe(5);
    const sending = session.send("新消息");
    await flush();
    expect(transport.calls.some((call) => call.cmd === "session.send")).toBe(false);
    release();
    await sending;
    expect(session.get()).toMatchObject({ status: "ready", cursor: 9, len: 1, entries: [entry(0)] });
    expect(transport.calls.filter((call) => call.cmd === "session.subscribe").map((call) => call.args.after)).toEqual([5, 5, 9]);
    client.close();
  });

  it("恢复期间收到的更新不能被同一次恢复的迟到快照覆盖", async () => {
    const stale = pending<SessionSnapshot>();
    let reads = 0;
    const transport = fake({
      "session.get": () => ++reads === 1 ? snap() : stale.promise,
      "session.entries": () => page(0, 0),
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(reconnect);
    const latest = event("session.settings_changed", { settings: { max_steps: 13, model: "new" } }, 7);
    transport.emit(latest);
    expect(session.get()).toMatchObject({ cursor: 7, maxSteps: 13, model: "new" });
    stale.resolve(snap({ cursor: 6, settings: { max_steps: 2, model: "old" } }));
    await flush();
    transport.emit(latest);
    expect(session.get()).toMatchObject({ status: "ready", cursor: 7, maxSteps: 13, model: "new" });
    expect(transport.calls.filter((call) => call.cmd === "session.subscribe").map((call) => call.args.after)).toEqual([5, 5]);
    client.close();
  });

  it.each(["应答先返回", "同步先到", "只收到条目和应答"])("重试须等订阅应答和回放，已确认的插话不开新回合：%s", async (order) => {
    const replay = pending<object>();
    const attempts: unknown[] = [];
    const transport = fake({
      "session.get": () => attempts.length ? snap({ cursor: 7, log: { base: 0, len: 1 } }) : snap({ run_state: "running" }),
      "session.entries": () => page(0, 0),
      "session.subscribe": ({ subscription_id }) => {
        attempts.push(subscription_id);
        return attempts.length === 1 ? {} : replay.promise;
      },
      "session.steer": () => {
        if (attempts.length === 1) throw new Error("回执丢失");
        throw new ApiError({ code: "invalid", message: "回合已结束", retry: false });
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    await expect(session.send("已入库")).rejects.toThrow("回执丢失");
    const message = session.get().outbox[0];
    transport.emit(reconnect);
    await flush();
    const retry = session.retry(message.client_id);
    if (order === "应答先返回") {
      replay.resolve({});
      await flush();
      transport.emit(event("session.synced", { cursor: 7, subscription_id: attempts[0] }));
      await flush();
    }
    transport.emit(event("entry.appended", { entry: entry(0, [message.client_id]) }, 6));
    if (order !== "只收到条目和应答") transport.emit(event("session.synced", { cursor: 7, subscription_id: attempts[1] }));
    if (order !== "应答先返回") replay.resolve({});
    await retry;
    expect(session.get().outbox).toEqual([]);
    expect(transport.calls.filter((call) => call.cmd === "session.steer")).toHaveLength(1);
    expect(transport.calls.filter((call) => call.cmd === "session.send")).toHaveLength(0);
    client.close();
  });

  it.each([true, false])("未确认的消息在应答和旧端同步帧均到达后才重试，应答先返回=%s", async (responseFirst) => {
    const replay = pending<object>();
    let subscriptions = 0;
    let sends = 0;
    const transport = fake({
      "session.get": () => snap(),
      "session.entries": () => page(0, 0),
      "session.subscribe": () => ++subscriptions === 1 ? {} : replay.promise,
      "session.send": () => { if (++sends === 1) throw new Error("未送达"); },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(event("session.synced", { cursor: 5 }));
    await expect(session.send("需重发")).rejects.toThrow("未送达");
    const message = session.get().outbox[0];
    transport.emit(reconnect);
    await flush();
    const retry = session.retry(message.client_id);
    const sync = () => transport.emit(event("session.synced", { cursor: 5 }));
    if (responseFirst) replay.resolve({});
    else sync();
    await flush();
    expect(sends).toBe(1);
    if (responseFirst) sync();
    else replay.resolve({});
    await retry;
    expect(sends).toBe(2);
    expect(session.get().outbox[0]).toMatchObject({ client_id: message.client_id, state: "sent" });
    client.close();
  });

  it.each(["失败", "换代", "关闭", "同步来源不明"])("订阅%s时中止在等回放的重试", async (reason) => {
    const replay = pending<object>();
    let subscriptions = 0;
    const transport = fake({
      "session.get": () => snap(),
      "session.entries": () => page(0, 0),
      "session.subscribe": () => ++subscriptions === 2 ? replay.promise : {},
      "session.send": () => { throw new Error("回执丢失"); },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    await expect(session.send("未确认")).rejects.toThrow("回执丢失");
    const message = session.get().outbox[0];
    transport.emit(reconnect);
    await flush();
    const retry = session.retry(message.client_id);
    if (reason === "失败") replay.reject(new Error("订阅失败"));
    if (reason === "换代") transport.emit(reconnect);
    if (reason === "关闭") session.close();
    if (reason === "同步来源不明") {
      replay.resolve({});
      transport.emit(event("session.synced", { cursor: 9 }));
    }
    await retry;
    expect(session.get().outbox).toEqual([message]);
    expect(transport.calls.filter((call) => call.cmd === "session.send")).toHaveLength(1);
    client.close();
  });

  it("重连交错时丢弃晚到的旧快照与旧订阅失败", async () => {
    let resolveOld!: (snapshot: SessionSnapshot) => void;
    let rejectOld!: (reason: Error) => void;
    let gets = 0;
    let subscriptions = 0;
    const transport = fake({
      "session.get": () => ++gets === 2 ? new Promise<SessionSnapshot>((resolve) => (resolveOld = resolve)) : snap({ title: `版本${gets}` }),
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
      "session.subscribe": () => ++subscriptions === 2 ? new Promise((_, reject) => (rejectOld = reject)) : {},
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(reconnect);
    transport.emit(reconnect);
    await flush();
    transport.emit(reconnect);
    await flush();
    resolveOld(snap({ title: "过期", cursor: 30 }));
    rejectOld(new Error("过期"));
    await flush();
    expect(session.get()).toMatchObject({ title: "版本4", cursor: 5, status: "ready" });
    expect(subscriptions).toBe(3);
    client.close();
  });

  it("背压后用快照覆盖 queued/run_state，清易失状态；订阅失败后可恢复 ready", async () => {
    let current = snap({ run_state: "running" });
    let failSubscribe = false;
    const f = fake({
      "session.get": () => current,
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
      "session.subscribe": () => {
        if (failSubscribe) throw new Error("订阅失败");
        return {};
      },
    });
    const client = createClient({ transport: f.t });
    const st = client.session("s");
    await st.open();
    const event = (kind: string, data: unknown) => f.emit({ v: 2, session: "s", kind, at: 0, data });

    event("turn.started", { turn: 1, inputs: [] });
    event("message.started", { stream_id: "stream", entry_id: "e1", part: "text", attempt: 1 });
    event("tool.started", { call_id: "tool", name: "shell", entry_id: "e2" });
    event("model.retrying", { attempt: 2, max: 3, wait_ms: 100, reason: "HTTP500" });
    event("queue.changed", { queued: [{ id: "stale", content: [{ kind: "text", text: "old" }], at: 1 }] });
    expect(st.get().streams).toHaveLength(1);
    expect(st.get().tools).toHaveLength(1);
    expect(st.get().retry).not.toBeNull();
    expect(st.get().queued.map((q) => q.id)).toEqual(["stale"]);

    current = snap({
      run_state: "idle",
      cursor: 7,
      queued: [{ id: "fresh", content: [{ kind: "text", text: "new" }], at: 2 }],
    });
    failSubscribe = true;
    event("session.lagged", { cursor: 5 });
    await flush();

    expect(st.get().status).toBe("error");
    expect(st.get().error).toBe("订阅失败");
    expect(st.get().streams).toEqual([]);
    expect(st.get().tools).toEqual([]);
    expect(st.get().retry).toBeNull();
    expect(st.get().runState).toBe("idle");
    expect(st.get().queued.map((q) => q.id)).toEqual(["fresh"]);

    failSubscribe = false;
    event("session.lagged", { cursor: 5 });
    await flush();
    expect(st.get().status).toBe("ready");
    expect(st.get().error).toBeUndefined();
    expect(st.get().queued.map((q) => q.id)).toEqual(["fresh"]);
    expect(f.calls.filter((c) => c.cmd === "session.get")).toHaveLength(3);
    //快照游标已到7，仍从断点5回放，避免漏掉快照前落库的持久条目。
    expect(f.calls.filter((c) => c.cmd === "session.subscribe").map((c) => c.args.after)).toEqual([5, 5, 5]);
    client.close();
  });
});

describe("SessionStore回退与翻页", () => {
  it("深回退自动补齐保留的日志，失效的历史页不会覆盖新条目、确认消息或清新页的加载标记", async () => {
    const obsolete = pending<ReturnType<typeof page>>();
    const retained = pending<ReturnType<typeof page>>();
    const transport = fake({
      "session.get": () => snap({ log: { base: 0, len: 60 } }),
      "session.entries": ({ tail, to }) => tail ? page(10, 60) : to === 10 ? obsolete.promise : retained.promise,
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    await session.send("待确认");
    const message = session.get().outbox[0];
    const loading = session.loadOlder();
    transport.emit(event("log.rewound", { to: 2 }, 6));
    expect(transport.calls.at(-1)?.args).toEqual({ session: "s", from: 0, to: 2 });
    const replacement = { ...entry(2), id: "new-2" };
    transport.emit(event("entry.appended", { entry: replacement }, 7));
    transport.emit(event("log.rewound", { to: 2 }, 6));
    const oldPage = page(0, 10);
    oldPage.entries[2] = entry(2, [message.client_id]);
    obsolete.resolve(oldPage);
    await loading;
    expect(session.get()).toMatchObject({ loadingOlder: true, cursor: 7, len: 3, entries: [replacement], outbox: [message] });
    retained.resolve(page(0, 2));
    await flush();
    expect(session.get()).toMatchObject({ loadingOlder: false, cursor: 7, len: 3, entries: [entry(0), entry(1), replacement], outbox: [message] });
    client.close();
  });

  it("连续深回退按最新断点补页，中途重连重试被打断的补页，截到零不发请求", async () => {
    const first = pending<ReturnType<typeof page>>();
    const second = pending<ReturnType<typeof page>>();
    let current = snap({ log: { base: 0, len: 120 } });
    const transport = fake({
      "session.get": () => current,
      "session.entries": ({ tail, to }) => {
        if (tail) return page(70, 120);
        if (to === 60) return first.promise;
        return current.cursor === 5 ? second.promise : page(0, 2);
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    transport.emit(event("log.rewound", { to: 60 }, 6));
    expect(transport.calls.at(-1)?.args).toEqual({ session: "s", from: 10, to: 60 });
    transport.emit(event("log.rewound", { to: 2 }, 7));
    current = snap({ log: { base: 0, len: 2 }, cursor: 7 });
    transport.emit(reconnect);
    await flush();
    first.resolve(page(10, 60));
    second.reject(new Error("旧页失败"));
    await flush();
    expect(session.get()).toMatchObject({ status: "ready", len: 2, entries: [entry(0), entry(1)], loadingOlder: false });
    transport.emit(event("log.rewound", { to: 0 }, 8));
    await session.loadOlder();
    expect(session.get()).toMatchObject({ len: 0, cursor: 8, entries: [] });
    expect(transport.calls.filter((call) => call.cmd === "session.entries")).toHaveLength(4);
    client.close();
  });

  it("深回退补页失败后可以手动重试，补页只确认有凭据的消息", async () => {
    let fail = true;
    let confirmed = "";
    const transport = fake({
      "session.get": () => snap({ log: { base: 0, len: 60 } }),
      "session.entries": ({ tail }) => {
        if (tail) return page(10, 60);
        if (fail) throw new Error("翻页失败");
        return { ...page(0, 2), entries: [entry(0, [confirmed]), entry(1)] };
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    await session.send("待确认");
    confirmed = session.get().outbox[0].client_id;
    transport.emit(event("log.rewound", { to: 2 }, 6));
    await flush();
    expect(hasOlder(session.get())).toBe(true);
    fail = false;
    await session.loadOlder();
    expect(session.get()).toMatchObject({ len: 2, entries: [entry(0, [confirmed]), entry(1)], outbox: [] });
    expect(hasOlder(session.get())).toBe(false);
    client.close();
  });
});

describe("SessionStore条目与实例清理", () => {
  it.each([true, false])("过期重载与翻页按 client_ids 确认，保留未确认的同文输入，不自动重发，回执丢失=%s", async (lostReply) => {
    let current = snap();
    const ids: string[] = [];
    const transport = fake({
      "session.get": () => current,
      "session.entries": ({ tail }) => {
        if (current.cursor === 5) return page(0, 0);
        const result = tail ? page(2, 52) : page(0, 2);
        result.entries[0] = tail ? entry(2, [ids[0], "other"]) : entry(0, [ids[1]]);
        return result;
      },
      "session.send": ({ client_id }) => {
        ids.push(String(client_id));
        if (lostReply) throw new Error("回执丢失");
      },
      "session.subscribe": ({ after }) => {
        if (after === 5 && current.cursor === 9) throw new ApiError({ code: "cursor_expired", message: "过期", retry: false });
      },
    });
    const client = createClient({ transport: transport.t });
    const session = client.session("s");
    await session.open();
    for (let sent = 0; sent < 3; sent++) {
      const sending = session.send("相同内容");
      if (lostReply) await expect(sending).rejects.toThrow("回执丢失");
      else await sending;
    }
    const before = session.get().outbox;
    expect(before.map((message) => message.state)).toEqual(Array(3).fill(lostReply ? "failed" : "sent"));
    current = snap({ cursor: 9, log: { base: 0, len: 52 } });
    transport.emit(reconnect);
    await flush();
    expect(session.get().outbox).toEqual(before.slice(1));
    await session.loadOlder();
    expect(session.get().outbox).toEqual(before.slice(2));
    expect(ids).toHaveLength(3);
    client.close();
  });

  it("entry.appended按本次事件的 client_ids收 outbox，即使它不是排序后的尾条目", async () => {
    const f = fake({
      "session.get": () => snap({ log: { base: 0, len: 6 } }),
      "session.entries": () => ({ entries: [entry(5, ["other"])], base: 0, len: 6 }),
      "session.send": () => ({}),
    });
    const client = createClient({ transport: f.t });
    const st = client.session("s");
    await st.open();
    await st.send("待确认");
    const cid = st.get().outbox[0].client_id;

    f.emit({ v: 2, session: "s", kind: "entry.appended", at: 0, cursor: 6, data: { entry: entry(4, [cid]) } });
    expect(st.get().entries.map((e) => e.idx)).toEqual([4, 5]);
    expect(st.get().outbox).toEqual([]);
    client.close();
  });

  it("同 id打开期间复用；最后 close淘汰，client.close也清空 opened", async () => {
    const f = fake({
      "session.get": () => snap(),
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
    });
    const client = createClient({ transport: f.t });
    const first = client.session("s");
    await first.open();
    await first.open();
    expect(client.session("s")).toBe(first);

    first.close();
    expect(client.session("s")).toBe(first);
    first.close();
    const second = client.session("s");
    expect(second).not.toBe(first);

    await second.open();
    await first.open();
    first.close();
    expect(client.session("s")).toBe(second);
    client.close();
    expect(client.session("s")).not.toBe(second);
  });
});

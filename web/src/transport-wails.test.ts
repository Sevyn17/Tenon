import { describe, expect, it } from "vitest";
import { LOCAL_RECONNECTED } from "./commands";
import { createClient } from "./index";
import { connect, wailsTransport, WAILS_RECONNECTED_EVENT, type WailsRuntime } from "./transport";
import type { Envelope, SessionSnapshot } from "./wire.gen";

// 客户端改进 M5：桌面端 bind.SwapAPI 之后发 Wails 事件 tenon:reconnected，传输层按 WebSocket 重连的同一条路径
// 通知上层（状态 reconnecting → open，再发 local.reconnected），上层重新拉列表、重新订阅。

/** 假 Wails 运行时：记录命令，测试手动触发事件。 */
function fakeRuntime(caps: string[] = ["reconnect_event"]) {
  const handlers = new Map<string, Set<(ev: { data: unknown }) => void>>();
  const calls: string[] = [];
  const rt: WailsRuntime = {
    Call: {
      async ByName(_name: string, ...args: unknown[]) {
        const cmd = String(args[0]);
        calls.push(cmd);
        switch (cmd) {
          case "hello":
            return JSON.stringify({ protocol: 2, server: "t", principal: { id: "local", role: "operator" }, capabilities: caps });
          case "sessions.list":
            return JSON.stringify({ items: [], next: 0 });
          case "interactions.list":
            return JSON.stringify({ items: [] });
          default:
            return "{}";
        }
      },
    },
    Events: {
      On(name, cb) {
        let set = handlers.get(name);
        if (!set) handlers.set(name, (set = new Set()));
        set.add(cb);
        return () => set.delete(cb);
      },
    },
  };
  const fire = (name: string, data: unknown) => {
    for (const cb of [...(handlers.get(name) ?? [])]) cb({ data });
  };
  const listening = () => [...handlers.values()].reduce((n, s) => n + s.size, 0);
  return { rt, calls, fire, listening };
}

const flush = () => new Promise((r) => setTimeout(r, 0));

describe("wailsTransport 换运行时通知", () => {
  it.each(["新握手已完成", "新握手失败", "客户端已关闭"])("%s 时旧握手不能改写工作目录、能力或重新拉取列表", async (scenario) => {
    const runtime = fakeRuntime();
    let release!: () => void;
    let attempts = 0;
    const original = runtime.rt.Call.ByName;
    runtime.rt.Call.ByName = async (name, ...args) => {
      if (args[0] !== "hello") return original(name, ...args);
      if (++attempts === 1) {
        await new Promise<void>(resolve => { release = resolve; });
        return JSON.stringify({ capabilities: ["previous"], workdir: "/previous" });
      }
      if (scenario === "新握手失败") throw new Error("offline");
      return JSON.stringify({ capabilities: ["current"], workdir: "/current" });
    };
    const client = createClient({ transport: wailsTransport(Promise.resolve(runtime.rt)) });
    const pending = client.start();
    await flush();
    if (scenario === "客户端已关闭") client.close();
    else if (scenario === "新握手失败") await expect(client.start()).rejects.toThrow();
    else await client.start();
    await flush();
    const before = runtime.calls.length;
    release();
    await pending;
    await flush();
    expect(client.hello.get()?.workdir).toBe(scenario === "新握手已完成" ? "/current" : undefined);
    expect(client.can("previous")).toBe(false);
    expect(runtime.calls).toHaveLength(before);
    if (scenario !== "客户端已关闭") client.close();
  });

  it("收到 tenon:reconnected：状态 reconnecting → open，再发 local.reconnected", async () => {
    const f = fakeRuntime();
    const conn = connect(wailsTransport(Promise.resolve(f.rt)));
    const states: string[] = [];
    conn.state.subscribe((s) => states.push(s));
    const kinds: string[] = [];
    conn.onEvent((e) => kinds.push(e.kind));
    await flush();
    expect(conn.state.get()).toBe("open");

    // 普通协议事件照常转发，不算重连
    const ev: Envelope = { v: 2, session: "s1", kind: "turn.started", at: 1, data: {} };
    f.fire("tenon:event", ev);
    expect(kinds).toEqual(["turn.started"]);

    states.length = 0;
    f.fire(WAILS_RECONNECTED_EVENT, {});
    expect(states).toEqual(["reconnecting", "open"]);
    expect(kinds).toEqual(["turn.started", LOCAL_RECONNECTED]);
    expect(conn.state.get()).toBe("open");
    conn.close();
  });

  it("close 之后两个事件都退订", async () => {
    const f = fakeRuntime();
    const conn = connect(wailsTransport(Promise.resolve(f.rt)));
    await flush();
    expect(f.listening()).toBe(2);
    conn.close();
    expect(f.listening()).toBe(0);
    const kinds: string[] = [];
    conn.onEvent((e) => kinds.push(e.kind));
    f.fire(WAILS_RECONNECTED_EVENT, {});
    expect(kinds).toEqual([]);
    expect(conn.state.get()).toBe("closed");
  });

  it("上层看到重连：会话列表、待办交互重新拉取；hello 报 reconnect_event", async () => {
    const f = fakeRuntime();
    const client = createClient({ transport: wailsTransport(Promise.resolve(f.rt)) });
    await client.start();
    await flush();
    expect(client.can("reconnect_event")).toBe(true);
    const before = (cmd: string) => f.calls.filter((c) => c === cmd).length;
    const lists = before("sessions.list");
    const inter = before("interactions.list");

    f.fire(WAILS_RECONNECTED_EVENT, {});
    await flush();
    expect(before("sessions.list")).toBeGreaterThan(lists);
    expect(before("interactions.list")).toBe(inter + 1);
    client.close();
  });

  it("旧后端不报能力：can 为 false（前端退回整页刷新）", async () => {
    const f = fakeRuntime([]);
    const client = createClient({ transport: wailsTransport(Promise.resolve(f.rt)) });
    await client.start();
    expect(client.can("reconnect_event")).toBe(false);
    client.close();
  });
});

describe("wailsTransport生命周期与恢复快照", () => {
  const rewindArgs = { session: "s", to_turn: 2, if_cursor: 0 };
  const unknown = { code: "conflict", reason: "rewind_unknown", retry: false };

  it.each(["切换运行时", "关闭"])("回退已发出，%s 时停止等待，迟到的成功不能改变结果", async (action) => {
    const runtime = fakeRuntime();
    let finish!: (value: string) => void;
    let count = 0;
    runtime.rt.Call.ByName = () => new Promise<string>((resolve) => {
      count++;
      finish = resolve;
    });
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt)));
    const pending = connection.call("session.rewind", rewindArgs);
    await flush();
    expect(count).toBe(1);
    if (action === "关闭") connection.close();
    else runtime.fire(WAILS_RECONNECTED_EVENT, {});
    await expect(pending).rejects.toMatchObject(unknown);
    finish('{"to":0}');
    await flush();
    expect(count).toBe(1);
    connection.close();
  });

  it("尚未派发就关闭或换代时不调用旧回退", async () => {
    const runtime = fakeRuntime();
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt)));
    await flush();
    const waiting = connection.call("session.rewind", rewindArgs);
    runtime.fire(WAILS_RECONNECTED_EVENT, {});
    await expect(waiting).rejects.toMatchObject({ code: "internal", reason: "", retry: false });
    connection.close();
    await expect(connection.call("session.rewind", rewindArgs)).rejects.toMatchObject({ code: "internal", reason: "", retry: false });
    expect(runtime.calls).toEqual([]);
  });

  it.each(["原生", "派生"])("%s Promise 已收到回执时，紧随的运行时切换不覆盖成功或明确拒绝", async (kind) => {
    class BridgePromise<Value> extends Promise<Value> {}
    const Request = kind === "原生" ? Promise : BridgePromise;
    const runtime = fakeRuntime();
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt)));
    let success!: (value: string) => void;
    let failure!: (error: Error) => void;
    runtime.rt.Call.ByName = () => new Request<string>((resolve, reject) => {
      success = resolve;
      failure = reject;
    });
    const first = connection.call("session.rewind", rewindArgs);
    await flush();
    success('{"to":0}');
    runtime.fire(WAILS_RECONNECTED_EVENT, {});
    await expect(first).resolves.toEqual({ to: 0 });
    const second = connection.call("session.rewind", rewindArgs);
    await flush();
    failure(new Error('{"code":"conflict","details":{"reason":"stale"}}'));
    runtime.fire(WAILS_RECONNECTED_EVENT, {});
    await expect(second).rejects.toMatchObject({ code: "conflict", reason: "stale" });
    connection.close();
  });

  it("回退保留合法零值和明确的拒绝，只有丢回执或无效回执才待核对", async () => {
    const runtime = fakeRuntime();
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt)));
    runtime.rt.Call.ByName = async () => '{"to":0}';
    await expect(connection.call("session.rewind", rewindArgs)).resolves.toEqual({ to: 0 });
    runtime.rt.Call.ByName = async () => { throw new Error('{"code":"conflict","details":{"reason":"stale"}}'); };
    await expect(connection.call("session.rewind", rewindArgs)).rejects.toMatchObject({ code: "conflict", reason: "stale" });
    runtime.rt.Call.ByName = async () => { throw new Error("bridge gone"); };
    await expect(connection.call("session.rewind", rewindArgs)).rejects.toMatchObject(unknown);
    await expect(connection.call("session.get", { session: "s" })).rejects.toMatchObject({ code: "internal", reason: "" });
    for (const invalid of ["{", "{}", "", '{"to":-1}', '{"to":"0"}']) {
      runtime.rt.Call.ByName = async () => invalid;
      await expect(connection.call("session.rewind", rewindArgs)).rejects.toMatchObject(unknown);
    }
    connection.close();
  });

  it("已归类的回退结果未知优先于错误的 retry 标记", async () => {
    const runtime = fakeRuntime();
    runtime.rt.Call.ByName = async (_method, command, payload) => {
      expect(command).toBe("session.rewind");
      expect(JSON.parse(String(payload)).if_cursor).toBe(0);
      throw new Error(JSON.stringify({ code: "conflict", message: "uncertain", retry: true, details: { reason: "rewind_unknown" } }));
    };
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt)));
    await expect(connection.call("session.rewind", { session: "s", to_turn: 2, if_cursor: 0 }))
      .rejects.toMatchObject({ code: "conflict", reason: "rewind_unknown", retry: false });
    connection.close();
  });

  it("close后 runtime才 resolve：不注册事件，也不重新打开", async () => {
    const f = fakeRuntime();
    let resolve!: (rt: WailsRuntime) => void;
    const runtime = new Promise<WailsRuntime>((r) => (resolve = r));
    const conn = connect(wailsTransport(runtime));
    conn.close();
    resolve(f.rt);
    await flush();
    expect(f.listening()).toBe(0);
    expect(conn.state.get()).toBe("closed");
  });

  it("尚未初始化的运行时被关闭时，待发回退立即失败且不调用", async () => {
    let resolve!: (runtime: WailsRuntime) => void;
    const runtime = new Promise<WailsRuntime>((done) => { resolve = done; });
    const connection = connect(wailsTransport(runtime));
    const pending = connection.call("session.rewind", { session: "s", to_turn: 1, if_cursor: 0 });
    connection.close();
    await expect(pending).rejects.toMatchObject({ code: "internal", reason: "", retry: false });
    const current = fakeRuntime();
    resolve(current.rt);
    await flush();
    expect(current.calls).toEqual([]);
    expect(current.listening()).toBe(0);
  });

  it("事件监听期间同步关闭：断开后的迟到通知不恢复 open 或发事件", async () => {
    const runtime = fakeRuntime();
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt)));
    const kinds: string[] = [];
    const states: string[] = [];
    connection.onEvent((event) => kinds.push(event.kind));
    connection.state.subscribe((state) => {
      states.push(state);
      if (state === "reconnecting") connection.close();
    });
    await flush();
    runtime.fire(WAILS_RECONNECTED_EVENT, {});
    runtime.fire("tenon:event", { kind: "late" });
    expect(states.slice(-2)).toEqual(["reconnecting", "closed"]);
    expect(connection.state.get()).toBe("closed");
    expect(kinds).toEqual([]);
  });

  it("运行时 Promise rejected 的回退在未派发前保持可确认的内部错误", async () => {
    const connection = connect(wailsTransport(Promise.reject(new Error("runtime load failed"))));
    await expect(connection.call("session.rewind", { session: "s", to_turn: 1, if_cursor: 0 }))
      .rejects.toMatchObject({ code: "internal", reason: "", retry: false });
    connection.close();
  });

  it("runtime加载失败进入 closed终态", async () => {
    const conn = connect(wailsTransport(Promise.reject(new Error("运行时缺失"))));
    await flush();
    expect(conn.state.get()).toBe("closed");
    conn.close();
  });

  it("断线时回合结束且队列变化：重连后无幽灵流/工具，queued与快照一致", async () => {
    const handlers = new Map<string, Set<(ev: { data: unknown }) => void>>();
    const subscribeAfter: number[] = [];
    let gets = 0;
    let snapshot: SessionSnapshot = {
      id: "s",
      title: "",
      run_state: "running",
      settings: { max_steps: 0 },
      log: { base: 0, len: 0 },
      interactions: [],
      cursor: 5,
    };
    const rt: WailsRuntime = {
      Call: {
        async ByName(_name, ...args) {
          const cmd = String(args[0]);
          const payload = args[1] ? JSON.parse(String(args[1])) : {};
          if (cmd === "session.get") {
            gets++;
            return JSON.stringify(snapshot);
          }
          if (cmd === "session.entries") return JSON.stringify({ entries: [], base: 0, len: 0 });
          if (cmd === "session.subscribe") {
            subscribeAfter.push(payload.after);
            return "{}";
          }
          return "{}";
        },
      },
      Events: {
        On(name, cb) {
          let set = handlers.get(name);
          if (!set) handlers.set(name, (set = new Set()));
          set.add(cb);
          return () => set.delete(cb);
        },
      },
    };
    const fire = (name: string, data: unknown) => {
      for (const cb of [...(handlers.get(name) ?? [])]) cb({ data });
    };
    const event = (kind: string, data: unknown) => fire("tenon:event", { v: 2, session: "s", kind, at: 0, data });
    const client = createClient({ transport: wailsTransport(Promise.resolve(rt)) });
    const st = client.session("s");
    await st.open();
    await flush();

    event("turn.started", { turn: 1, inputs: [] });
    event("message.started", { stream_id: "ghost-stream", entry_id: "e1", part: "text", attempt: 1 });
    event("tool.started", { call_id: "ghost-tool", name: "shell", entry_id: "e2" });
    event("model.retrying", { attempt: 2, max: 2, wait_ms: 100, reason: "offline" });
    event("queue.changed", { queued: [{ id: "stale", content: [{ kind: "text", text: "old" }], at: 1 }] });
    expect(st.get().streams).toHaveLength(1);
    expect(st.get().tools).toHaveLength(1);
    expect(st.get().queued.map((q) => q.id)).toEqual(["stale"]);

    snapshot = {
      ...snapshot,
      run_state: "idle",
      cursor: 8,
      queued: [{ id: "fresh", content: [{ kind: "text", text: "new" }], at: 2 }],
    };
    fire(WAILS_RECONNECTED_EVENT, {});
    await flush();

    expect(st.get().status).toBe("ready");
    expect(st.get().error).toBeUndefined();
    expect(st.get().runState).toBe("idle");
    expect(st.get().streams).toEqual([]);
    expect(st.get().tools).toEqual([]);
    expect(st.get().retry).toBeNull();
    expect(st.get().queued.map((q) => q.id)).toEqual(["fresh"]);
    expect(gets).toBe(2);
    expect(subscribeAfter).toEqual([5, 5]);
    client.close();
  });
});

describe("wailsTransport 扩展命令回执保护", () => {
  const ext = "x.changes.rewind";
  const unknown = { code: "conflict", reason: "rewind_unknown", retry: false };
  const opts = { rewindCommands: { [ext]: (r: unknown) => typeof (r as { to?: unknown } | null)?.to === "number" } };

  it.each(["切换运行时", "关闭"])("已发出后%s：待核对，迟到成功不改变结果", async (action) => {
    const runtime = fakeRuntime();
    let finish!: (value: string) => void;
    runtime.rt.Call.ByName = () => new Promise<string>((resolve) => { finish = resolve; });
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt), {}, opts));
    const pending = connection.call(ext as never, {} as never);
    await flush();
    if (action === "关闭") connection.close();
    else runtime.fire(WAILS_RECONNECTED_EVENT, {});
    await expect(pending).rejects.toMatchObject(unknown);
    finish('{"to":0}');
    await flush();
    connection.close();
  });

  it("保留确定的成功与明确的拒绝，无效结果和无法解析的错误待核对", async () => {
    const runtime = fakeRuntime();
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt), {}, opts));
    runtime.rt.Call.ByName = async () => '{"to":0}';
    await expect(connection.call(ext as never, {} as never)).resolves.toEqual({ to: 0 });
    runtime.rt.Call.ByName = async () => { throw new Error('{"code":"conflict","details":{"reason":"file_conflict"}}'); };
    await expect(connection.call(ext as never, {} as never)).rejects.toMatchObject({ code: "conflict", reason: "file_conflict" });
    runtime.rt.Call.ByName = async () => { throw new Error("bridge gone"); };
    await expect(connection.call(ext as never, {} as never)).rejects.toMatchObject(unknown);
    for (const invalid of ["{", "{}", "", '{"to":"0"}']) {
      runtime.rt.Call.ByName = async () => invalid;
      await expect(connection.call(ext as never, {} as never)).rejects.toMatchObject(unknown);
    }
    runtime.rt.Call.ByName = async () => "{}";
    await expect(connection.call("x.plain" as never, {} as never)).resolves.toEqual({});
    connection.close();
  });

  it("尚未派发就换代时不调用旧命令；createClient 拒绝重复登记方式", async () => {
    const runtime = fakeRuntime();
    const connection = connect(wailsTransport(Promise.resolve(runtime.rt), {}, opts));
    await flush();
    const waiting = connection.call(ext as never, {} as never);
    runtime.fire(WAILS_RECONNECTED_EVENT, {});
    await expect(waiting).rejects.toMatchObject({ code: "internal", reason: "" });
    expect(runtime.calls).toEqual([]);
    connection.close();
    expect(() => createClient({ transport: wailsTransport(Promise.resolve(runtime.rt)), rewindCommands: opts.rewindCommands })).toThrow(TypeError);
  });
});

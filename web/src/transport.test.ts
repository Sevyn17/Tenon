import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./commands";
import { createSessionStore } from "./session";
import { connect, wsTransport, type ReceiptOptions, type Transport } from "./transport";
import type { Envelope } from "./wire.gen";

/** 假 WebSocket：记录发出的帧，测试手动触发 open / message / close。 */
class FakeWS {
  static OPEN = 1;
  static all: FakeWS[] = [];
  readyState = 0;
  sent: string[] = [];
  onopen: (() => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: ((m: { data: string }) => void) | null = null;
  constructor(public url: string) {
    FakeWS.all.push(this);
  }
  send(s: string) {
    this.sent.push(s);
  }
  close() {
    if (this.readyState === 3) return;
    this.readyState = 3;
    this.onclose?.();
  }
  open() {
    this.readyState = FakeWS.OPEN;
    this.onopen?.();
  }
  recv(f: unknown) {
    this.onmessage?.({ data: JSON.stringify(f) });
  }
  pings() {
    return this.sent.filter((s) => "ping" in JSON.parse(s)).length;
  }
}

beforeEach(() => {
  FakeWS.all = [];
  vi.useFakeTimers();
  vi.stubGlobal("WebSocket", FakeWS);
  vi.spyOn(Math, "random").mockReturnValue(0.5);
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// 穿插项 9：WebSocket 心跳。
describe("wsTransport 心跳", () => {
  const start = () => {
    const t = wsTransport("ws://x/ws", { heartbeatMs: 1000, heartbeatTimeoutMs: 300 });
    const states: string[] = [];
    t.start(
      () => {},
      (s) => states.push(s),
    );
    const s = FakeWS.all[0]!;
    s.open();
    return { t, s, states };
  };

  it("连上后按间隔发 ping，收到回应不断开", () => {
    const { s } = start();
    vi.advanceTimersByTime(1000);
    expect(s.pings()).toBe(1);
    s.recv({ pong: 1 });
    vi.advanceTimersByTime(1000);
    expect(s.pings()).toBe(2);
    s.recv({ pong: 2 });
    vi.advanceTimersByTime(500);
    expect(s.readyState).toBe(FakeWS.OPEN);
  });

  it("ping 之后超时没有任何帧，关掉连接并重连", () => {
    const { s, states } = start();
    vi.advanceTimersByTime(1000 + 300);
    expect(s.readyState).toBe(3);
    expect(states).toContain("reconnecting");
    vi.advanceTimersByTime(1000); // 重连退避 1 s
    expect(FakeWS.all.length).toBe(2);
  });

  it("任何帧（事件、应答）都算活着", () => {
    const { s } = start();
    vi.advanceTimersByTime(1000);
    s.recv({ event: { kind: "x" } });
    vi.advanceTimersByTime(900);
    expect(s.readyState).toBe(FakeWS.OPEN);
  });

  it("关闭后不再发心跳", () => {
    const { t, s } = start();
    t.close();
    vi.advanceTimersByTime(5000);
    expect(s.pings()).toBe(0);
    expect(FakeWS.all.length).toBe(1);
  });
});

describe("wsTransport 建连与关闭", () => {
  it.each(["首次连接", "重新连接"])("%s尚未打开就关闭：中止等待，不接受迟到的 open", async (phase) => {
    const transport = wsTransport("ws://x/ws", { heartbeatMs: 1000 });
    const events = vi.fn();
    const states: string[] = [];
    transport.start(events, (state) => states.push(state));
    if (phase === "重新连接") {
      FakeWS.all[0].open();
      FakeWS.all[0].close();
      vi.advanceTimersByTime(1000);
    }
    const socket = FakeWS.all.at(-1)!;
    const rejected = vi.fn();
    void transport.call("hello", {}).catch(rejected);
    const delayedClose = socket.onclose;
    socket.onclose = null;
    transport.close();
    expect(socket.readyState).toBe(3);
    socket.open();
    await vi.advanceTimersByTimeAsync(1000);
    expect(rejected).toHaveBeenCalledWith(expect.objectContaining({ message: "connection closed", retry: false }));
    delayedClose?.();
    expect(states.at(-1)).toBe("closed");
    expect(socket.sent).toEqual([]);
    expect(events).not.toHaveBeenCalled();
    expect(vi.getTimerCount()).toBe(0);
    await expect(transport.call("hello", {})).rejects.toMatchObject({ retry: false });
  });

  it("打开后在等待方恢复前关闭，不补发请求", async () => {
    const connection = connect(wsTransport("ws://x/ws"));
    const rejected = vi.fn();
    void connection.call("session.get", { session: "s" }).catch(rejected);
    const socket = FakeWS.all[0];
    socket.open();
    connection.close();
    await vi.advanceTimersByTimeAsync(0);
    expect(socket.sent).toEqual([]);
    expect(rejected).toHaveBeenCalledWith(expect.objectContaining({ retry: false }));
  });

  it("未打开就断线且没有 error 事件，等待方收到可重试错误", async () => {
    const connection = connect(wsTransport("ws://x/ws"));
    const rejected = vi.fn();
    void connection.call("session.get", { session: "s" }).catch(rejected);
    FakeWS.all[0].close();
    await vi.advanceTimersByTimeAsync(0);
    expect(rejected).toHaveBeenCalledWith(expect.objectContaining({ retry: true }));
    connection.close();
  });

  it.each(["session.steer", "session.send"])("%s 丢回执后在重连退避期点重试，不把旧订阅的输入带到新连接", async (command) => {
    const connection = connect(wsTransport("ws://x/ws"));
    const socket = FakeWS.all[0];
    socket.open();
    const session = createSessionStore(connection, "s");
    const opening = session.open();
    const reply = async (cmd: string, result: unknown) => {
      const frame = JSON.parse(socket.sent.at(-1)!);
      expect(frame.cmd).toBe(cmd);
      socket.recv({ id: frame.id, ok: true, result });
      await vi.advanceTimersByTimeAsync(0);
    };
    await reply("session.get", {
      id: "s", title: "", run_state: command === "session.steer" ? "running" : "idle",
      settings: { max_steps: 0 }, log: { base: 0, len: 0 }, interactions: [], cursor: 5,
    });
    await reply("session.entries", { entries: [], base: 0, len: 0 });
    await reply("session.subscribe", {});
    socket.recv({ event: { v: 2, session: "s", kind: "session.synced", at: 0, data: { cursor: 5 } } });
    await opening;
    const sending = session.send("输入");
    expect(JSON.parse(socket.sent.at(-1)!).cmd).toBe(command);
    socket.close();
    await expect(sending).rejects.toThrow("connection lost");
    const failed = session.get().outbox[0];
    const retried = session.retry(failed.client_id);
    await vi.advanceTimersByTimeAsync(1000);
    const next = FakeWS.all[1];
    next.open();
    await vi.advanceTimersByTimeAsync(0);
    expect(next.sent.map((frame) => JSON.parse(frame).cmd)).toEqual(["session.get"]);
    await retried;
    expect(session.get().outbox).toEqual([failed]);
    connection.close();
    session.close();
  });

  it.each(["断线", "主动关闭"])("回退已发送后%s：结果待核对，不重试或重放", async (action) => {
    const connection = connect(wsTransport("ws://x/ws"));
    const socket = FakeWS.all[0];
    socket.open();
    const reading = connection.call("session.get", { session: "s" });
    const rewind = connection.call("session.rewind", { session: "s", to_turn: 1, if_cursor: 0 });
    const frame = JSON.parse(socket.sent[1]);
    expect(frame.args.if_cursor).toBe(0);
    if (action === "断线") socket.close();
    else connection.close();
    await expect(reading).rejects.toMatchObject({ code: "internal", retry: true });
    await expect(rewind).rejects.toMatchObject({ code: "conflict", reason: "rewind_unknown", retry: false });
    await vi.advanceTimersByTimeAsync(1000);
    if (action === "断线") {
      const next = FakeWS.all[1];
      next.open();
      socket.recv({ id: frame.id, ok: true, result: { to: 0 } });
      await vi.advanceTimersByTimeAsync(0);
      expect(next.sent).toEqual([]);
    }
    expect(socket.sent).toHaveLength(2);
    connection.close();
  });

  it("回退未发送时断线不是结果未知，明确拒绝也不被覆盖", async () => {
    const connection = connect(wsTransport("ws://x/ws"));
    const args = { session: "s", to_turn: 2, if_cursor: 12 };
    const first = connection.call("session.rewind", args);
    FakeWS.all[0].close();
    await expect(first).rejects.toMatchObject({ code: "internal", reason: "" });
    expect(FakeWS.all[0].sent).toEqual([]);
    await vi.advanceTimersByTimeAsync(1000);
    const socket = FakeWS.all[1];
    socket.open();
    const second = connection.call("session.rewind", args);
    const frame = JSON.parse(socket.sent[0]);
    socket.recv({ id: frame.id, ok: false, error: { code: "conflict", details: { reason: "stale" }, retry: false } });
    socket.close();
    await expect(second).rejects.toMatchObject({ code: "conflict", reason: "stale", retry: false });
    connection.close();
  });

  it("回退回执必须有确定的目标或明确的错误，同步发送失败不算丢回执", async () => {
    const connection = connect(wsTransport("ws://x/ws"));
    const socket = FakeWS.all[0];
    socket.open();
    const args = { session: "s", to_turn: 1, if_cursor: 0 };
    const reply = (response: object) => {
      const pending = connection.call("session.rewind", args);
      const { id } = JSON.parse(socket.sent.at(-1)!);
      socket.recv({ id, ...response });
      return pending;
    };
    await expect(reply({ ok: true, result: { to: 0 } })).resolves.toEqual({ to: 0 });
    const busy = { code: "busy", retry: true };
    for (const invalid of [
      { ok: false }, { ok: true, result: {} }, { ok: true, result: { to: 0.5 } }, { ok: false, error: {} },
      { error: busy }, { ok: false, error: busy, result: { to: 0 } }, { ok: true, error: busy, result: { to: 0 } },
    ]) {
      await expect(reply(invalid)).rejects.toMatchObject({ code: "conflict", reason: "rewind_unknown", retry: false });
    }
    socket.send = () => { throw new Error("not sent"); };
    await expect(connection.call("session.rewind", args)).rejects.toMatchObject({ code: "internal", reason: "" });
    connection.close();
  });

  it("重连退避时关闭清除计时器，不再建连", () => {
    const connection = connect(wsTransport("ws://x/ws"));
    FakeWS.all[0].open();
    FakeWS.all[0].close();
    expect(connection.state.get()).toBe("reconnecting");
    connection.close();
    expect(vi.getTimerCount()).toBe(0);
    vi.advanceTimersByTime(10000);
    expect(FakeWS.all).toHaveLength(1);
    expect(connection.state.get()).toBe("closed");
  });

  it("已经发出的请求仍按连接丢失处理，关闭后不接受新请求", async () => {
    const connection = connect(wsTransport("ws://x/ws"));
    const socket = FakeWS.all[0];
    socket.open();
    const request = connection.call("session.get", { session: "s" });
    expect(socket.sent).toHaveLength(1);
    connection.close();
    await expect(request).rejects.toMatchObject({ message: "connection lost", retry: true });
    await expect(connection.call("session.get", { session: "s" })).rejects.toMatchObject({ retry: false });
    expect(socket.sent).toHaveLength(1);
  });
});

describe("wsTransport异常与重连退避", () => {
  it("send同步抛 DOMException时包装 ApiError，后续调用可正常应答", async () => {
    const t = wsTransport("ws://x/ws");
    t.start(
      () => {},
      () => {},
    );
    const s = FakeWS.all[0]!;
    s.open();
    const send = s.send.bind(s);
    s.send = () => {
      throw new DOMException("socket is closing", "InvalidStateError");
    };
    let thrown: unknown;
    try {
      await t.call("session.get", { session: "s" });
    } catch (e) {
      thrown = e;
    }
    expect(thrown).toBeInstanceOf(ApiError);
    expect(thrown).toMatchObject({ code: "internal", message: "socket is closing", retry: false });

    s.send = send;
    const next = t.call("session.get", { session: "s2" });
    const frame = JSON.parse(s.sent[0]);
    s.recv({ id: frame.id, ok: true, result: { id: "s2" } });
    await expect(next).resolves.toEqual({ id: "s2" });
    t.close();
  });

  it("重连延迟带 jitter：random=0时使用退避的0.8倍", () => {
    vi.mocked(Math.random).mockReturnValue(0);
    const t = wsTransport("ws://x/ws");
    t.start(
      () => {},
      () => {},
    );
    const s = FakeWS.all[0]!;
    s.open();
    s.close();
    vi.advanceTimersByTime(799);
    expect(FakeWS.all).toHaveLength(1);
    vi.advanceTimersByTime(1);
    expect(FakeWS.all).toHaveLength(2);
    t.close();
  });
});

describe("connect关闭", () => {
  it("close立即清空事件监听，即使底层之后还 emit也不再投递", () => {
    let emit: (e: Envelope) => void = () => {};
    const transport: Transport = {
      async call() {
        return {};
      },
      start(fn) {
        emit = fn;
      },
      close() {},
    };
    const conn = connect(transport);
    const seen: string[] = [];
    conn.onEvent((e) => seen.push(e.kind));
    conn.close();
    emit({ v: 2, session: "s", kind: "turn.ended", at: 0, data: {} });
    expect(seen).toEqual([]);
  });
});

describe("wsTransport 扩展命令回执保护", () => {
  const ext = "x.changes.rewind";
  const unknown = { code: "conflict", reason: "rewind_unknown", retry: false };
  const fileConflict = { code: "conflict", message: "file conflict", retry: false, details: { reason: "file_conflict" } };
  const check = (result: unknown) => typeof (result as { to?: unknown } | null)?.to === "number";

  const setup = (opts: ReceiptOptions = { rewindCommands: { [ext]: check } }) => {
    const connection = connect(wsTransport("ws://x/ws", opts));
    const socket = FakeWS.all[0];
    socket.open();
    const reply = (cmd: string, response: object) => {
      const pending = connection.call(cmd as never, { session: "s", to_turn: 1, if_cursor: 0 } as never);
      const { id } = JSON.parse(socket.sent.at(-1)!);
      socket.recv({ id, ...response });
      return pending;
    };
    return { connection, socket, reply };
  };

  it("T05：应答同时带 result 和 error 时按结果未知处理，不当成功或文件冲突", async () => {
    const { connection, reply } = setup();
    await expect(reply(ext, { ok: true, result: { to: 1 }, error: fileConflict })).rejects.toMatchObject(unknown);
    await expect(reply(ext, { ok: false, result: { to: 1 }, error: fileConflict })).rejects.toMatchObject(unknown);
    await expect(reply("session.rewind", { ok: true, result: { to: 1 }, error: fileConflict })).rejects.toMatchObject(unknown);
    connection.close();
  });

  it("登记的扩展命令保留确定的成功与明确的拒绝，其余回执待核对", async () => {
    const { connection, reply } = setup();
    await expect(reply(ext, { ok: true, result: { to: 0 } })).resolves.toEqual({ to: 0 });
    await expect(reply(ext, { ok: false, error: fileConflict })).rejects.toMatchObject({ code: "conflict", reason: "file_conflict" });
    for (const invalid of [{ ok: true }, { ok: true, result: {} }, { ok: "true", result: { to: 0 } }, { ok: false }, { ok: false, error: {} }, { result: { to: 0 } }]) {
      await expect(reply(ext, invalid)).rejects.toMatchObject(unknown);
    }
    connection.close();
  });

  it("校验函数抛错或返回非 true 时待核对", async () => {
    const { connection, reply } = setup({
      rewindCommands: {
        [ext]: () => { throw new Error("bad"); },
        "x.other": (() => 1) as never,
      },
    });
    await expect(reply(ext, { ok: true, result: { to: 0 } })).rejects.toMatchObject(unknown);
    await expect(reply("x.other", { ok: true, result: { to: 0 } })).rejects.toMatchObject(unknown);
    connection.close();
  });

  it.each(["断线", "主动关闭"])("登记的扩展命令已发送后%s：待核对，迟到成功不改变结果，不重发", async (action) => {
    const { connection, socket } = setup();
    const pending = connection.call(ext as never, {} as never);
    const frame = JSON.parse(socket.sent[0]);
    if (action === "断线") socket.close();
    else connection.close();
    await expect(pending).rejects.toMatchObject(unknown);
    socket.recv({ id: frame.id, ok: true, result: { to: 0 } });
    await vi.advanceTimersByTimeAsync(1000);
    if (action === "断线") {
      FakeWS.all[1].open();
      await vi.advanceTimersByTimeAsync(0);
      expect(FakeWS.all[1].sent).toEqual([]);
    }
    expect(socket.sent).toHaveLength(1);
    connection.close();
  });

  it("未登记的扩展命令行为不变；发送前失败不是结果未知", async () => {
    const { connection, socket, reply } = setup();
    await expect(reply("x.plain", { ok: true, result: { to: 1 }, error: fileConflict })).resolves.toEqual({ to: 1 });
    const lost = connection.call("x.plain" as never, {} as never);
    socket.close();
    await expect(lost).rejects.toMatchObject({ code: "internal", retry: true });
    await vi.advanceTimersByTimeAsync(1000);
    const next = FakeWS.all[1];
    next.open();
    next.send = () => { throw new Error("not sent"); };
    await expect(connection.call(ext as never, {} as never)).rejects.toMatchObject({ code: "internal", reason: "" });
    connection.close();
  });

  it("登记表在创建时复制并校验", async () => {
    const rewindCommands: Record<string, (r: unknown) => boolean> = { [ext]: check };
    const { connection, reply } = setup({ rewindCommands });
    delete rewindCommands[ext];
    await expect(reply(ext, { ok: true, result: {} })).rejects.toMatchObject(unknown);
    connection.close();
    expect(() => wsTransport("ws://x/ws", { rewindCommands: { "session.rewind": check } })).toThrow(TypeError);
    expect(() => wsTransport("ws://x/ws", { rewindCommands: { "": check } })).toThrow(TypeError);
    expect(() => wsTransport("ws://x/ws", { rewindCommands: { [ext]: "yes" as never } })).toThrow(TypeError);
  });
});

describe("wsTransport T06 受保护请求的矛盾帧", () => {
  const ext = "x.changes.rewind";
  const unknown = { code: "conflict", reason: "rewind_unknown", retry: false };
  const isRewind = (r: unknown) => typeof (r as { to?: unknown } | null)?.to === "number";
  const event: Envelope = { v: 2, kind: "session.synced", session: "s", at: 1, data: { cursor: 0 } };

  const setup = () => {
    const connection = connect(wsTransport("ws://x/ws", { rewindCommands: { [ext]: isRewind } }));
    const socket = FakeWS.all[0];
    socket.open();
    const events: Envelope[] = [];
    connection.onEvent((e) => events.push(e));
    const send = (cmd: string) => {
      const pending = connection.call(cmd as never, { session: "s", to_turn: 1, if_cursor: 0 } as never);
      const { id } = JSON.parse(socket.sent.at(-1)!);
      return { pending, id };
    };
    return { connection, socket, events, send };
  };

  it.each(["session.rewind", ext])("%s：成功帧带任意值的 error 字段都待核对", async (cmd) => {
    const { connection, socket, send } = setup();
    for (const error of [false, 0, null, "", {}, undefined]) {
      const { pending, id } = send(cmd);
      socket.onmessage?.({ data: `{"id":${JSON.stringify(id)},"ok":true,"result":{"to":1},"error":${error === undefined ? "null" : JSON.stringify(error)}}` });
      await expect(pending).rejects.toMatchObject(unknown);
    }
    expect(socket.sent.filter((s) => JSON.parse(s).cmd === cmd)).toHaveLength(6);
    connection.close();
  });

  it.each(["session.rewind", ext])("%s：失败帧带任意值的 result 字段都待核对", async (cmd) => {
    const { connection, socket, send } = setup();
    for (const result of [null, false, 0, ""]) {
      const { pending, id } = send(cmd);
      socket.recv({ id, ok: false, error: { code: "conflict", details: { reason: "stale" } }, result });
      await expect(pending).rejects.toMatchObject(unknown);
    }
    connection.close();
  });

  it.each(["session.rewind", ext])("%s：回执混入 event 时立即待核对，不派发混入的事件，之后正常事件照常派发", async (cmd) => {
    const { connection, socket, events, send } = setup();
    for (const frame of [
      { ok: true, result: { to: 1 }, event },
      { ok: false, error: { code: "conflict", details: { reason: "stale" } }, event },
      { event },
      { event: null },
    ]) {
      const { pending, id } = send(cmd);
      let settled = false;
      void pending.then(() => (settled = true), () => (settled = true));
      socket.recv({ id, ...frame });
      await vi.advanceTimersByTimeAsync(0);
      expect(settled).toBe(true);
      await expect(pending).rejects.toMatchObject(unknown);
    }
    expect(events).toEqual([]);
    socket.recv({ event });
    expect(events).toEqual([event]);
    expect(socket.sent.filter((s) => JSON.parse(s).cmd === cmd)).toHaveLength(4);
    connection.close();
  });

  it("确定的成功与明确的拒绝、迟到的重复回执、普通命令语义保持不变", async () => {
    const { connection, socket, events, send } = setup();
    const ok = send("session.rewind");
    socket.recv({ id: ok.id, ok: true, result: { to: 0 } });
    await expect(ok.pending).resolves.toEqual({ to: 0 });
    const denied = send(ext);
    socket.recv({ id: denied.id, ok: false, error: { code: "conflict", details: { reason: "file_conflict" }, retry: false } });
    await expect(denied.pending).rejects.toMatchObject({ code: "conflict", reason: "file_conflict" });
    socket.recv({ id: ok.id, ok: true, result: { to: 0 }, event });
    expect(events).toEqual([event]);
    const plain = send("session.get");
    socket.recv({ id: plain.id, event });
    expect(events).toEqual([event, event]);
    socket.recv({ id: plain.id, ok: true, result: { id: "s" }, error: null });
    await expect(plain.pending).resolves.toEqual({ id: "s" });
    connection.close();
  });
});

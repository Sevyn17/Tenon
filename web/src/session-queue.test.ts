// M12：真排队（能力 send.queue）在客户端 SDK 里的部分：
// send {queue} 的参数、回合中缺省仍是插话、unqueue、reducer 记 queued（快照覆盖、queue.changed 全量）。
import { describe, expect, it } from "vitest";
import { ApiError, LOCAL_RECONNECTED } from "./commands";
import { createClient } from "./index";
import { applySnapshot, initialState, reduce } from "./session-reducer";
import type { Transport } from "./transport";
import type { Envelope, SessionSnapshot } from "./wire.gen";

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

const running = {
  "session.get": () => snap({ run_state: "running" }),
  "session.entries": () => ({ entries: [], base: 0, len: 0 }),
};

describe("SessionStore 排队发送", () => {
  it("回合中带 queue：session.send {queue:true}，进了队列后不挂在 outbox 里", async () => {
    const f = fake({ ...running, "session.send": (a) => ({ client_id: a.client_id, queued: true }) });
    const st = createClient({ transport: f.t }).session("s");
    await st.open();
    await st.send("下一件事", undefined, { queue: true });
    const sent = f.calls.find((c) => c.cmd === "session.send")!;
    expect(sent.args).toMatchObject({ session: "s", text: "下一件事", queue: true });
    expect(typeof sent.args.client_id).toBe("string");
    expect(f.calls.some((c) => c.cmd === "session.steer")).toBe(false);
    expect(st.get().outbox).toEqual([]);
  });

  it("回合中不带 queue：仍是插话（session.steer）", async () => {
    const f = fake({ ...running, "session.steer": () => ({}) });
    const st = createClient({ transport: f.t }).session("s");
    await st.open();
    await st.send("插一句");
    expect(f.calls.find((c) => c.cmd === "session.steer")?.args).toMatchObject({ text: "插一句" });
    expect(f.calls.some((c) => c.cmd === "session.send")).toBe(false);
  });

  it.each([
    ["invalid", undefined],
    ["invalid", "unrelated"],
    ["not_idle", "no_active_turn"],
    ["denied", undefined],
  ])("插话失败 %s / %s 不得代用户开启新回合", async (code, reason) => {
    const error = new ApiError({ code, message: "no active turn", retry: false, details: { reason } });
    const transport = fake({ ...running, "session.steer": () => { throw error; } });
    const session = createClient({ transport: transport.t }).session("s");
    await session.open();
    await expect(session.send("插话")).rejects.toBe(error);
    expect(transport.calls.some((call) => call.cmd === "session.send")).toBe(false);
    expect(session.get().outbox).toMatchObject([{ steer: true, state: "failed" }]);
  });

  it("只有明确无活动回合才改为普通发送，丢回执后重试仍沿用相同发送方式和 client_id", async () => {
    let attempts = 0;
    const transport = fake({
      ...running,
      "session.steer": () => { throw new ApiError({ code: "invalid", message: "idle", retry: false, details: { reason: "no_active_turn" } }); },
      "session.send": () => { if (++attempts === 1) throw new Error("回执丢失"); },
    });
    const session = createClient({ transport: transport.t }).session("s");
    await session.open();
    transport.emit({ v: 2, session: "s", kind: "session.synced", at: 0, data: { cursor: 5 } });
    await expect(session.send("插话")).rejects.toThrow("回执丢失");
    const message = session.get().outbox[0];
    expect(message).toMatchObject({ steer: false, state: "failed" });
    await session.retry(message.client_id);
    const calls = transport.calls.filter((call) => ["session.send", "session.steer"].includes(call.cmd));
    expect(calls.map((call) => call.cmd)).toEqual(["session.steer", "session.send", "session.send"]);
    for (const call of calls) expect(call.args).toEqual({ session: "s", text: "插话", client_id: message.client_id });
  });

  it.each(["close", "reconnect", "discard", "next-turn", "ended-next-turn", "rewind", "closed-event"])("插话等待期间 %s：迟到的无活动回合错误不触发发送", async (action) => {
    const rejected = new ApiError({ code: "invalid", message: "idle", retry: false, details: { reason: "no_active_turn" } });
    let rejectSteer!: (error: Error) => void;
    const transport = fake({ ...running, "session.steer": () => new Promise((_, reject) => { rejectSteer = reject; }) });
    const session = createClient({ transport: transport.t }).session("s");
    await session.open();
    const send = session.send("插话");
    if (action === "close") session.close();
    if (action === "reconnect") transport.emit({ v: 2, session: "", kind: LOCAL_RECONNECTED, at: 0, data: {} });
    if (action === "discard") session.discard(session.get().outbox[0].client_id);
    if (action.endsWith("next-turn")) transport.emit({ v: 2, session: "s", kind: "turn.started", at: 1, data: { turn: 2, inputs: [] } });
    if (action === "ended-next-turn") transport.emit({ v: 2, session: "s", kind: "turn.ended", at: 2, data: { turn: 2, kind: "done" } });
    if (action === "rewind") transport.emit({ v: 2, session: "s", kind: "log.rewound", at: 1, cursor: 6, data: { to: 0 } });
    if (action === "closed-event") transport.emit({ v: 2, session: "s", kind: "session.closed", at: 1, data: { reason: "deleted" } });
    rejectSteer(rejected);
    await expect(send).rejects.toBe(rejected);
    expect(transport.calls.some((call) => call.cmd === "session.send")).toBe(false);
  });

  it.each(["same-turn", "next-turn", "idle", "rewind", "reconnect"])("丢回执后重试插话必须仍在原回合，不能转换为普通发送：%s", async (action) => {
    const failure = new ApiError({ code: "invalid", message: "idle", retry: false, details: { reason: "no_active_turn" } });
    let attempts = 0;
    const transport = fake({
      ...running,
      "session.steer": () => { if (++attempts === 1) throw new Error("回执丢失"); throw failure; },
    });
    const session = createClient({ transport: transport.t }).session("s");
    await session.open();
    const synced = { v: 2, session: "s", kind: "session.synced", at: 0, data: { cursor: 5 } };
    transport.emit(synced);
    await expect(session.send("插话")).rejects.toThrow("回执丢失");
    const message = session.get().outbox[0];
    if (action === "next-turn") transport.emit({ v: 2, session: "s", kind: "turn.started", at: 1, data: { turn: 2, inputs: [] } });
    if (action === "idle") transport.emit({ v: 2, session: "s", kind: "turn.ended", at: 1, data: { turn: 1, kind: "done" } });
    if (action === "rewind") transport.emit({ v: 2, session: "s", kind: "log.rewound", at: 1, cursor: 6, data: { to: 0 } });
    if (action === "reconnect") {
      transport.emit({ v: 2, session: "", kind: LOCAL_RECONNECTED, at: 0, data: {} });
      await new Promise((resolve) => setTimeout(resolve, 0));
      transport.emit(synced);
    }
    if (action === "same-turn") await expect(session.retry(message.client_id)).rejects.toBe(failure);
    else await session.retry(message.client_id);
    expect(attempts).toBe(action === "same-turn" ? 2 : 1);
    expect(transport.calls.some((call) => call.cmd === "session.send")).toBe(false);
    expect(session.get().outbox).toMatchObject([{ steer: true, state: "failed" }]);
  });

  it("空闲时带 queue：普通发送，不带 queue 字段", async () => {
    const f = fake({ "session.send": () => ({ queued: false }) });
    await createClient({ transport: f.t }).session("s").send("你好", undefined, { queue: true });
    expect(f.calls.map((c) => c.cmd)).toEqual(["session.send"]);
    expect(f.calls[0].args.queue).toBeUndefined();
  });

  it("unqueue：removed=true 时从 queued 里拿掉；false 原样返回", async () => {
    let removed = true;
    const f = fake({
      "session.get": () => snap({ run_state: "running", queued: [{ id: "q1", content: [{ kind: "text", text: "a" }], at: 1 }] }),
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
      "session.unqueue": () => ({ removed }),
    });
    const st = createClient({ transport: f.t }).session("s");
    await st.open();
    expect(st.get().queued.map((q) => q.id)).toEqual(["q1"]);
    removed = false;
    expect(await st.unqueue("q1")).toBe(false);
    expect(st.get().queued.map((q) => q.id)).toEqual(["q1"]);
    removed = true;
    expect(await st.unqueue("q1")).toBe(true);
    expect(f.calls.find((c) => c.cmd === "session.unqueue")?.args).toEqual({ session: "s", id: "q1" });
    expect(st.get().queued).toEqual([]);
  });
});

describe("reducer：queued", () => {
  const ev = (kind: string, data: unknown): Envelope => ({ v: 2, session: "s", kind, at: 0, data }) as Envelope;
  const q = (id: string) => ({ id, content: [{ kind: "text", text: id }], at: 1 });

  it("queue.changed 全量替换；空数组清空；快照覆盖", () => {
    let s = initialState("s");
    expect(s.queued).toEqual([]);
    s = reduce(s, ev("queue.changed", { queued: [q("a"), q("b")] }));
    expect(s.queued.map((x) => x.id)).toEqual(["a", "b"]);
    s = reduce(s, ev("queue.changed", { queued: [] }));
    expect(s.queued).toEqual([]);
    s = reduce(s, ev("queue.changed", { queued: [q("x")] }));
    s = applySnapshot(s, snap({ queued: [q("c")] }));
    expect(s.queued.map((x) => x.id)).toEqual(["c"]);
    s = applySnapshot(s, snap());
    expect(s.queued).toEqual([]);
  });
});

import { describe, expect, it, vi } from "vitest";
import { ApiError, createClient } from "./index";
import type { Transport } from "./transport";
import type { Envelope, Interaction, SessionSnapshot } from "./wire.gen";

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

const inter = (id: string, session = "s", opened_at = 1): Interaction => ({
  id,
  session,
  kind: "approval",
  title: "确认",
  approval: { tool: "shell" },
  responders: [],
  opened_at,
});

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((r) => (resolve = r));
  return { promise, resolve };
}

type Handler = (args: Record<string, unknown>) => unknown;

/** 假传输：记下命令顺序；handlers 决定返回值（可返回 Promise 控制时序）。 */
function fake(handlers: Record<string, Handler>) {
  const calls: string[] = [];
  let emit: (e: Envelope) => void = () => {};
  const t: Transport = {
    async call(cmd, args) {
      calls.push(cmd);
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

const tick = () => new Promise((r) => setTimeout(r, 0));

describe("T12 运行时重建", () => {
  const retired = () => new ApiError({ code: "conflict", message: "reconnect", retry: false, details: { reason: "runtime_rebuilding" } });
  const reconnect = { kind: "local.reconnected" } as Envelope;

  it.each(["session.get", "session.entries", "session.subscribe"])("%s 退役后等新连接，不读旧库", async (cmd) => {
    let swapped = false;
    const f = fake(Object.fromEntries(["session.get", "session.entries", "session.subscribe"].map((name) => [name, () => {
      if (!swapped && name === cmd) throw retired();
      return name === "session.get" ? snap() : {};
    }])));
    const st = createClient({ transport: f.t }).session("s");
    const opening = st.open();
    await tick();
    expect(st.get().status).not.toBe("error");
    expect(f.calls.filter(x => x === "session.get")).toHaveLength(1);
    swapped = true;
    f.emit(reconnect);
    await opening;
    await tick();
    expect(st.get().status).toBe("ready");
    expect(f.calls.filter(x => x === "session.get")).toHaveLength(2);
  });

  it.each(["runtime_unavailable", "internal"])("%s 立即报错，不等待重连", async (reason) => {
    const f = fake({ "session.get": () => {
      throw new ApiError({ code: reason === "internal" ? "internal" : "conflict", message: reason, retry: false, details: { reason } });
    } });
    const st = createClient({ transport: f.t }).session("s");
    await st.open();
    expect(st.get()).toMatchObject({ status: "error", error: reason });
  });

  it("没有换代通知时有界报错", async () => {
    vi.useFakeTimers();
    try {
      const f = fake({ "session.get": () => { throw retired(); } });
      const st = createClient({ transport: f.t }).session("s");
      const opening = st.open();
      await vi.advanceTimersByTimeAsync(10_000);
      await opening;
      expect(st.get()).toMatchObject({ status: "error", error: "reconnect" });
      expect(f.calls).toEqual(["session.get"]);
    } finally { vi.useRealTimers(); }
  });

  it.each([true, false])("旧代读迟到不覆盖新快照，失败=%s", async (failure) => {
    const gate = deferred();
    let swapped = false;
    const f = fake({ "session.get": () => swapped ? snap({ cursor: 8 }) : gate.promise.then(() => {
      if (failure) throw Error("old failure");
      return snap();
    }) });
    const st = createClient({ transport: f.t }).session("s");
    const opening = st.open();
    await tick();
    swapped = true;
    f.emit(reconnect);
    await tick();
    gate.resolve();
    await opening;
    expect(st.get()).toMatchObject({ cursor: 8, status: "ready" });
    expect(f.calls.filter(x => x === "session.subscribe")).toHaveLength(1);
  });
});

describe("SessionStore 发送时序", () => {
  it("open 还没订阅好时 send 先等订阅建立（首页先订阅再发送）", async () => {
    const gate = deferred();
    const f = fake({
      "session.get": () => snap(),
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
      "session.subscribe": () => gate.promise.then(() => ({})),
      "session.send": () => ({}),
    });
    const c = createClient({ transport: f.t });
    const st = c.session("s");
    const opening = st.open();
    const sending = st.send("你好");
    await tick();
    expect(f.calls).toContain("session.subscribe");
    expect(f.calls).not.toContain("session.send");
    expect(st.get().outbox.map((o) => o.state)).toEqual(["sending"]); // 先出现在待发区
    gate.resolve();
    await Promise.all([opening, sending]);
    expect(f.calls.indexOf("session.send")).toBeGreaterThan(f.calls.indexOf("session.subscribe"));
  });

  it("没有人打开会话时照常立即发送", async () => {
    const f = fake({ "session.send": () => ({}) });
    const c = createClient({ transport: f.t });
    await c.session("s").send("你好");
    expect(f.calls).toEqual(["session.send"]);
  });

  it("加载失败也照发，不卡住", async () => {
    const f = fake({
      "session.get": () => Promise.reject(new Error("断了")),
      "session.send": () => ({}),
    });
    const c = createClient({ transport: f.t });
    const st = c.session("s");
    const opening = st.open();
    await st.send("你好");
    await opening;
    expect(f.calls).toEqual(["session.get", "session.send"]);
    expect(st.get().status).toBe("error");
  });
});

describe("交互 store 读会话快照", () => {
  it("订阅前就打开的交互（只在快照里）也出现在 open 里", async () => {
    const f = fake({
      "session.get": () => snap({ interactions: [inter("i1")] }),
      "session.entries": () => ({ entries: [], base: 0, len: 0 }),
    });
    const c = createClient({ transport: f.t });
    await c.session("s").open();
    expect(c.interactions.get().open.map((x) => x.id)).toEqual(["i1"]);
    expect(c.interactions.forSession("s").map((x) => x.id)).toEqual(["i1"]);
  });

  it("快照是本会话树的全集：不在快照里的移出 open，别的会话不动；已 resolved 的不复活", () => {
    const f = fake({});
    const c = createClient({ transport: f.t });
    const opened = (it: Interaction): Envelope => ({ v: 2, session: it.session.split("/")[0], kind: "interaction.opened", at: 0, cursor: 1, data: it });
    f.emit(opened(inter("stale", "s", 1)));
    f.emit(opened(inter("other", "t", 2)));
    f.emit(opened(inter("gone", "s/sub", 3)));
    f.emit({ v: 2, session: "s", kind: "interaction.resolved", at: 0, cursor: 2, data: { id: "gone", session: "s/sub", outcome: "approved" } });
    c.interactions.absorb("s", [inter("child", "s/sub", 4), inter("gone", "s/sub", 3)]);
    expect(c.interactions.get().open.map((x) => x.id)).toEqual(["other", "child"]);
  });

  it("快照与现状相同时不触发更新", () => {
    const f = fake({});
    const c = createClient({ transport: f.t });
    c.interactions.absorb("s", [inter("i1")]);
    const before = c.interactions.get();
    c.interactions.absorb("s", [inter("i1")]);
    expect(c.interactions.get()).toBe(before);
  });
});

describe("交互列表与在途更新", () => {
  it("刷新期间重复的打开事件不阻止服务端移除旧项或更新内容", async () => {
    const gate = deferred();
    const updated = { ...inter("kept"), title: "新标题" };
    const transport = fake({ "interactions.list": () => gate.promise.then(() => ({ items: [updated] })) });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    store.absorb("s", [inter("gone"), inter("kept")]);
    const pending = store.refresh();
    for (const item of store.get().open) {
      transport.emit({ v: 2, session: "s", kind: "interaction.opened", at: 1, data: item });
    }
    gate.resolve();
    await pending;
    expect(store.get().open).toEqual([updated]);
    client.close();
  });

  it("保留新打开的交互和已回答的结果，其余交互以服务端列表为准", async () => {
    const gate = deferred();
    const items = [inter("answered"), inter("sibling", "s", 3), inter("elsewhere", "t", 1)];
    const transport = fake({ "interactions.list": () => gate.promise.then(() => ({ items })) });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    store.absorb("s", [inter("outdated")]);
    const pending = store.refresh();
    transport.emit({ v: 2, session: "s", kind: "interaction.opened", at: 2, data: inter("new", "s", 2) });
    for (let index = 0; index <= 20; index++) {
      const id = index === 0 ? "answered" : "end-" + index;
      transport.emit({ v: 2, session: "s", kind: "interaction.resolved", at: 4, data: { id, session: "s", outcome: "approved" } });
    }
    gate.resolve();
    await pending;
    expect(store.get().resolved).toHaveLength(20);
    expect(store.get().open.map((item) => item.id)).toEqual(["elsewhere", "new", "sibling"]);
    items.splice(0, items.length, inter("authoritative"));
    await store.refresh();
    expect(store.get().open).toEqual(items);
    client.close();
  });

  it.each(["本端", "其他端"])("%s回答的交互不被较早发出的列表复活", async (source) => {
    const gate = deferred();
    const transport = fake({
      "interactions.list": () => gate.promise.then(() => ({ items: [inter("answered"), inter("other", "t")] })),
      "interaction.respond": () => {
        if (source === "其他端") throw new ApiError({ code: "conflict", message: "answered", retry: false, details: { reason: "answered", outcome: "approved" } });
        return { outcome: "approved" };
      },
    });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    store.absorb("s", [inter("answered")]);
    const pending = store.refresh();
    await expect(store.respond("answered", { approve: true })).resolves.toBe("approved");
    transport.emit({ v: 2, session: "s", kind: "interaction.opened", at: 1, data: inter("answered") });
    gate.resolve();
    await pending;
    expect(store.get().open).toEqual([inter("other", "t")]);
    expect(store.get().resolved[0]).toMatchObject({ id: "answered", outcome: "approved" });
    client.close();
  });

  it.each(["仅子树", "父树后子树"])("%s快照按边界覆盖，空快照也生效，不遮蔽其余会话", async (scope) => {
    const gate = deferred();
    const items = [inter("outdated", "s/sub"), inter("nested", "s/sub/child"), inter("sibling", "s/sub2"), inter("other", "t", 4)];
    const transport = fake({ "interactions.list": () => gate.promise.then(() => ({ items })) });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    const pending = store.refresh();
    if (scope === "父树后子树") store.absorb("s", [inter("parent"), inter("child", "s/sub")]);
    store.absorb("s/sub", []);
    gate.resolve();
    await pending;
    expect(store.get().open.map((item) => item.id)).toEqual([scope === "仅子树" ? "sibling" : "parent", "other"]);
    client.close();
  });

  it("旧请求先完成也不能截断新请求的保护范围，重复打开不复制交互", async () => {
    const first = deferred();
    const second = deferred();
    const replies = [first.promise.then(() => ({ items: [inter("old")] })), second.promise.then(() => ({ items: [inter("other", "t", 3)] }))];
    const transport = fake({ "interactions.list": () => replies.shift() });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    const initial = store.refresh();
    const current = store.refresh();
    store.absorb("s", [inter("first")]);
    first.resolve();
    await initial;
    expect(store.get().open).toEqual([inter("first")]);
    const opened = { v: 2, session: "s", kind: "interaction.opened", at: 2, data: inter("second", "s", 2) };
    transport.emit(opened);
    transport.emit(opened);
    second.resolve();
    await current;
    expect(store.get().open.map((item) => item.id)).toEqual(["first", "second", "other"]);
    client.close();
  });

  it("关闭后迟到的回答和快照不更新视图，也不再刷新", async () => {
    const gate = deferred();
    const transport = fake({ "interaction.respond": () => gate.promise.then(() => ({ outcome: "approved" })) });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    const pending = store.respond("answered", { approve: true });
    client.close();
    const before = store.get();
    store.absorb("s", [inter("late")]);
    await store.refresh();
    gate.resolve();
    await expect(pending).resolves.toBe("approved");
    expect(store.get()).toBe(before);
    expect(transport.calls).toEqual(["interaction.respond"]);
  });

  it.each(["旧成功", "旧失败", "新失败", "关闭后成功", "关闭后失败"])("%s：只有最后一次有效刷新可以更新列表和错误", async (scenario) => {
    const gate = deferred();
    let count = 0;
    const transport = fake({
      "interactions.list": async () => {
        if (++count === 1) {
          await gate.promise;
          if (scenario === "旧失败" || scenario === "关闭后失败") throw new Error("old failure");
          return { items: [inter("old")] };
        }
        if (scenario === "新失败") throw new Error("new failure");
        return { items: [inter("new")] };
      },
    });
    const client = createClient({ transport: transport.t });
    const store = client.interactions;
    const pending = store.refresh();
    if (scenario.startsWith("关闭")) client.close();
    else await store.refresh();
    const before = store.get();
    expect(before.error).toBe(scenario === "新失败" ? "new failure" : undefined);
    expect(before.open).toEqual(scenario.startsWith("旧") ? [inter("new")] : []);
    gate.resolve();
    await pending;
    expect(store.get()).toBe(before);
    if (!scenario.startsWith("关闭")) client.close();
  });
});

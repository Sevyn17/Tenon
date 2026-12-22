import { afterEach, describe, expect, it, vi } from "vitest";
import { applyChanged, archivedOf, createSessionsStore, isChildRow, lastEndOf, listed, mergeChanged, type SessionsView } from "./sessions";
import { createStore } from "./store";
import type { Connection } from "./transport";
import type { Envelope, SessionInfo, SessionsChanged } from "./wire.gen";

const row = (id: string, updated_at: number, over: Partial<SessionInfo> = {}): SessionInfo => ({
  id,
  title: id,
  preview: "",
  run_state: "idle",
  updated_at,
  ...over,
});

const view = (items: SessionInfo[], pinned: SessionInfo[] = []): SessionsView => ({ items, pinned, next: 0, loading: false, all: false });

describe("sessions.changed", () => {
  it("置顶：行移到置顶区，updated_at = 0 时保留原值", () => {
    const v = applyChanged(view([row("a", 20), row("b", 10)]), { id: "b", run_state: "idle", title: "新", updated_at: 0, pinned: true });
    expect(v.pinned.map((x) => [x.id, x.title, x.updated_at])).toEqual([["b", "新", 10]]);
    expect(v.items.map((x) => x.id)).toEqual(["a"]);
    expect(listed(v).map((x) => x.id)).toEqual(["b", "a"]);
  });

  it("取消置顶：回到按时间排序的列表", () => {
    const v = applyChanged(view([row("a", 20), row("c", 5)], [row("b", 10, { pinned: true })]), {
      id: "b",
      run_state: "idle",
      title: "b",
      updated_at: 0,
      pinned: false,
    });
    expect(v.pinned).toEqual([]);
    expect(v.items.map((x) => x.id)).toEqual(["a", "b", "c"]);
  });

  it("删除：只移除这一行（子会话由产品连带删除并各发一条 deleted，客户端不按 id 猜关系）", () => {
    const v = applyChanged(view([row("a", 20), row("a/sub", 15), row("ab", 10)]), { id: "a", run_state: "idle", title: "", updated_at: 0, pinned: false, deleted: true });
    expect(v.items.map((x) => x.id)).toEqual(["a/sub", "ab"]);
  });

  it("不在已加载页里且没置顶：忽略；置顶了：补进置顶区", () => {
    const v0 = view([row("a", 20)]);
    expect(applyChanged(v0, { id: "z", run_state: "running", title: "z", updated_at: 30, pinned: false })).toBe(v0);
    const v1 = applyChanged(v0, { id: "z", run_state: "idle", title: "z", updated_at: 0, pinned: true });
    expect(v1.pinned.map((x) => x.id)).toEqual(["z"]);
  });
});

const ch = (id: string, updated_at: number, over: Partial<SessionsChanged> = {}): SessionsChanged => ({
  id,
  run_state: "idle",
  title: id,
  updated_at,
  pinned: false,
  ...over,
});
const FULL = { full: true, childMeta: "relation.parent" };

describe("sessions.changed.full 全量事件", () => {
  it("新会话：带预览与结束原因插入，按更新时间排", () => {
    const r = mergeChanged(view([row("a", 20), row("b", 10)]), ch("z", 15, { preview: "它说了什么", last_end: { turn: 1, kind: "done", at: 15 } }), FULL);
    expect(r.refresh).toBe(false);
    expect(r.view.items.map((x) => x.id)).toEqual(["a", "z", "b"]);
    const z = r.view.items[1];
    expect(z.preview).toBe("它说了什么");
    expect(lastEndOf(z)?.kind).toBe("done");
  });

  it("新行带 agent，后续全量事件可修改或清除它", () => {
    const inserted = applyChanged(view([]), ch("a", 20, { agent: "writer" }), FULL);
    expect(inserted.items[0].agent).toBe("writer");
    const updated = applyChanged(inserted, ch("a", 30, { agent: "reviewer" }), FULL);
    expect(updated.items[0].agent).toBe("reviewer");
    const cleared = applyChanged(updated, ch("a", 40), FULL);
    expect(cleared.items[0]).not.toHaveProperty("agent");
  });

  it("全量事件缺省字段按空值处理，不覆盖仅列表查询提供的字段", () => {
    const extra = { source: "import", ref: "example", workspace_id: "workspace-1" };
    const known = row("a", 20, { ...extra, preview: "旧", workdir: "W", meta: { tag: "old" }, last_end: { turn: 1, kind: "done" } });
    const updated = applyChanged(view([known]), ch("a", 0), FULL).items[0];
    expect(updated).toMatchObject({ ...extra, updated_at: 20, preview: "", workdir: "" });
    expect(updated).not.toHaveProperty("last_end");
    expect(updated).not.toHaveProperty("meta");
    const inserted = applyChanged(view([]), ch("b", 20), FULL).items[0];
    expect(inserted).toMatchObject({ preview: "", workdir: "" });
    expect(inserted).not.toHaveProperty("agent");
  });

  it("子会话：缺省列表不插；开了「含子会话」才插", () => {
    const d = ch("a/sub", 30, { meta: { relation: { parent: "a" } } });
    const v0 = view([row("a", 20)]);
    expect(mergeChanged(v0, d, FULL)).toEqual({ view: v0, refresh: false });
    expect(mergeChanged({ ...v0, all: true }, d, FULL).view.items.map((x) => x.id)).toEqual(["a/sub", "a"]);
  });

  it("分叉的会话（业务键 fork）不是子会话：缺省列表就插；子会话只看 childMeta 指的业务键", () => {
    const d = ch("fork-1", 30, { meta: { fork: { from: "a", upto: 2, kind: "fork" } } });
    const r = mergeChanged(view([row("a", 20)]), d, FULL);
    expect(r.refresh).toBe(false);
    expect(r.view.items.map((x) => x.id)).toEqual(["fork-1", "a"]);
    expect(isChildRow(r.view.items[0], "relation.parent")).toBe(false);
    expect(isChildRow({ meta: { relation: { parent: "a" } } }, "relation.parent")).toBe(true);
    expect(isChildRow({ meta: { relation: { parent: "a" } } })).toBe(false);
    expect(isChildRow({ meta: { relation: { parent: "" } } }, "relation.parent")).toBe(false);
    expect(isChildRow({}, "relation.parent")).toBe(false);
  });

  it("列表不限目录：别的目录、没有目录的会话都插入，行带原样 workdir", () => {
    const r = mergeChanged(view([row("a", 20, { workdir: "W" })]), ch("o", 30, { workdir: "D:\\Other\\Proj" }), FULL);
    expect(r.view.items.map((x) => [x.id, x.workdir])).toEqual([["o", "D:\\Other\\Proj"], ["a", "W"]]);
    const r2 = mergeChanged(r.view, ch("none", 40, { workdir: "" }), FULL);
    expect(r2.view.items.map((x) => x.id)).toEqual(["none", "o", "a"]);
  });

  it("已归档：不进缺省列表；「已归档」打开时进那一组", () => {
    const v0 = view([row("a", 20)]);
    expect(mergeChanged(v0, ch("z", 30, { archived: true }), FULL).view).toBe(v0);
    const v1: SessionsView = { ...v0, archived: { items: [], next: 0, loading: false } };
    const r = mergeChanged(v1, ch("z", 30, { archived: true }), FULL);
    expect(r.view.items.map((x) => x.id)).toEqual(["a"]);
    expect(r.view.archived?.items.map((x) => [x.id, archivedOf(x)])).toEqual([["z", true]]);
  });

  it("比已加载的最后一行还旧且后面还有页：不插（翻页时自然出现）；已到末页就插", () => {
    const v0: SessionsView = { ...view([row("a", 20), row("b", 10)]), next: 2 };
    expect(mergeChanged(v0, ch("old", 5), FULL).view).toBe(v0);
    expect(mergeChanged({ ...v0, next: 0 }, ch("old", 5), FULL).view.items.map((x) => x.id)).toEqual(["a", "b", "old"]);
  });

  it("置顶的不看更新时间；updated_at = 0（改名）的未知会话：重查", () => {
    const v0: SessionsView = { ...view([row("a", 20)]), next: 2 };
    expect(mergeChanged(v0, ch("p", 0, { pinned: true }), FULL).view.pinned.map((x) => x.id)).toEqual(["p"]);
    expect(mergeChanged(v0, ch("r", 0), FULL)).toEqual({ view: v0, refresh: true });
  });

  it("已有的行：全套字段覆盖 preview / last_end（缺省 = 被回退清掉）；updated_at = 0 保留原值", () => {
    const v0 = view([row("a", 20, { preview: "旧", last_end: { turn: 1, kind: "failed", at: 20 } })]);
    const v1 = applyChanged(v0, ch("a", 0, { title: "改名", preview: "新" }), FULL);
    expect(v1.items[0]).toMatchObject({ title: "改名", preview: "新", updated_at: 20 });
    expect(lastEndOf(v1.items[0])).toBeUndefined();
    const v2 = applyChanged(v1, ch("a", 30, { last_end: { turn: 2, kind: "failed", at: 30 } }), FULL);
    expect(lastEndOf(v2.items[0])).toMatchObject({ kind: "failed", at: 30 });
  });

  it("已有的行归档：从缺省列表与置顶区拿掉（打开着「已归档」时挪进去）；恢复：回到缺省列表", () => {
    const v0: SessionsView = { ...view([row("a", 20)], [row("p", 10, { pinned: true })]), archived: { items: [], next: 0, loading: false } };
    const v1 = applyChanged(v0, ch("p", 0, { archived: true }), FULL);
    expect(v1.pinned).toEqual([]);
    expect(v1.archived?.items.map((x) => [x.id, x.updated_at, x.pinned])).toEqual([["p", 10, undefined]]);
    const v2 = applyChanged(v1, ch("p", 0, { archived: false }), FULL);
    expect(v2.archived?.items).toEqual([]);
    expect(v2.items.map((x) => x.id)).toEqual(["a", "p"]);
    // 没打开「已归档」：归档只是拿掉
    const v3 = applyChanged(view([row("a", 20)]), ch("a", 0, { archived: true }), FULL);
    expect(v3.items).toEqual([]);
    expect(v3.archived).toBeUndefined();
  });

  it("删除：也从「已归档」里删（只删这一行）", () => {
    const v0: SessionsView = { ...view([row("a", 20)]), archived: { items: [row("z", 5, { archived: true }), row("z/s", 4)], next: 0, loading: false } };
    const v1 = applyChanged(v0, { id: "z", run_state: "idle", title: "", updated_at: 0, pinned: false, deleted: true }, FULL);
    expect(v1.archived?.items.map((x) => x.id)).toEqual(["z/s"]);
    expect(v1.items.map((x) => x.id)).toEqual(["a"]);
  });
});

describe("旧服务端增量事件（没有 sessions.changed.full）", () => {
  it("未知且没置顶：视图不变、要求重查（不按 id 猜子会话）；置顶的补进置顶区", () => {
    const v0 = view([row("a", 20)]);
    expect(mergeChanged(v0, { id: "z", run_state: "running", title: "z", updated_at: 30, pinned: false })).toEqual({ view: v0, refresh: true });
    expect(mergeChanged(v0, { id: "a/sub", run_state: "running", title: "", updated_at: 30, pinned: false }).refresh).toBe(true);
    expect(mergeChanged(v0, { id: "p", run_state: "idle", title: "p", updated_at: 0, pinned: true }).view.pinned.map((x) => x.id)).toEqual(["p"]);
  });

  it("增量事件只改基础字段，保留原行的可选信息", () => {
    const extra = { preview: "旧", agent: "writer", workdir: "W", meta: { tag: "old" }, last_end: { turn: 1, kind: "done", at: 20 } };
    const current = view([row("a", 20, extra)]);
    const updated = applyChanged(current, ch("a", 25, { run_state: "running" }));
    expect(updated.items[0]).toMatchObject({ ...extra, run_state: "running", updated_at: 25 });
  });

  it("就算事件里带了 archived，没有能力也不当真（不挪行）", () => {
    const v0 = view([row("a", 20)]);
    expect(applyChanged(v0, ch("a", 0, { archived: true })).items.map((x) => x.id)).toEqual(["a"]);
  });
});

describe("store：防抖重查、已归档、搜索、子会话", () => {
  afterEach(() => vi.useRealTimers());

  type Call = { cmd: string; args: Record<string, unknown> };
  function fakeConnection(ans: (cmd: string, a: Record<string, unknown>) => unknown) {
    const calls: Call[] = [];
    let emit: (ev: Envelope) => void = () => {};
    const conn = {
      call: async (cmd: string, args: Record<string, unknown>) => {
        calls.push({ cmd, args });
        return ans(cmd, args);
      },
      onEvent: (fn: (ev: Envelope) => void) => {
        emit = fn;
        return () => {};
      },
      state: createStore("open"),
      close() {},
    } as unknown as Connection;
    const changed = (d: SessionsChanged) => emit({ kind: "sessions.changed", data: d } as unknown as Envelope);
    return { conn, calls, changed, lists: () => calls.filter((c) => c.cmd === "sessions.list") };
  }
  const empty = { items: [], next: 0 };

  it("旧服务端：一串未知会话事件只触发一次重查（1 秒防抖）", async () => {
    vi.useFakeTimers();
    const f = fakeConnection(() => empty);
    const s = createSessionsStore(f.conn, 50, { full: () => false });
    for (const id of ["x", "y", "z"]) f.changed({ id, run_state: "running", title: id, updated_at: 30, pinned: false });
    expect(f.lists()).toHaveLength(0);
    await vi.advanceTimersByTimeAsync(1000);
    expect(f.lists().map((c) => c.args.pinned ?? false)).toEqual([false, true]); // 第一页 + 置顶
    s.close();
  });

  it("新服务端：未知会话直接插入，不重查", async () => {
    vi.useFakeTimers();
    const f = fakeConnection(() => empty);
    const s = createSessionsStore(f.conn, 50, { full: () => true });
    f.changed(ch("n", 30, { preview: "hi" }));
    await vi.advanceTimersByTimeAsync(1500);
    expect(f.lists()).toHaveLength(0);
    expect(s.get().items.map((x) => [x.id, x.preview])).toEqual([["n", "hi"]]);
    s.close();
  });

  it("已归档：openArchived 查 {archived:only}，行带 archived；setArchived(false) 恢复后重查缺省列表", async () => {
    const f = fakeConnection((cmd, a) => {
      if (cmd === "session.update") return { id: a.session, title: "z", run_state: "idle", archived: a.archived };
      if (a.archived === "only") return { items: [row("z", 5)], next: 0 };
      return a.pinned ? empty : { items: [row("a", 20)], next: 0 };
    });
    const s = createSessionsStore(f.conn, 50, { full: () => true, query: () => true });
    await s.openArchived();
    expect(f.lists()[0].args).toEqual({ archived: "only", cursor: 0, limit: 50, all: false });
    expect(s.get().archived?.items.map((x) => [x.id, archivedOf(x)])).toEqual([["z", true]]);
    expect(listed(s.get()).map((x) => x.id)).toEqual([]); // 已归档不在 listed() 里
    await s.setArchived("z", false);
    expect(f.calls.find((c) => c.cmd === "session.update")?.args).toEqual({ session: "z", archived: false });
    expect(s.get().archived?.items).toEqual([]);
    expect(s.get().items.map((x) => x.id)).toEqual(["a"]); // 重查了第一页
    s.closeArchived();
    expect(s.get().archived).toBeUndefined();
  });

  it("setArchived(true)：从缺省列表拿掉，「已归档」打开时挪进去；失败时抛出、列表不动", async () => {
    let fail = false;
    const f = fakeConnection((cmd, a) => {
      if (cmd === "session.update") {
        if (fail) throw new Error("unsupported");
        return { id: a.session, title: "a", run_state: "idle", archived: true };
      }
      return a.archived === "only" ? empty : a.pinned ? empty : { items: [row("a", 20), row("b", 10)], next: 0 };
    });
    const s = createSessionsStore(f.conn, 50, { full: () => true, query: () => true });
    await s.refresh();
    await s.openArchived();
    await s.setArchived("a", true);
    expect(s.get().items.map((x) => x.id)).toEqual(["b"]);
    expect(s.get().archived?.items.map((x) => x.id)).toEqual(["a"]);
    fail = true;
    await expect(s.setArchived("b", true)).rejects.toThrow("unsupported");
    expect(s.get().items.map((x) => x.id)).toEqual(["b"]);
  });

  it("查询途中收起「已归档」：丢弃结果", async () => {
    let release: (v: unknown) => void = () => {};
    const f = fakeConnection(() => new Promise((res) => (release = res)));
    const s = createSessionsStore(f.conn);
    const p = s.openArchived();
    s.closeArchived();
    release({ items: [row("z", 5)], next: 0 });
    await p;
    expect(s.get().archived).toBeUndefined();
  });

  it("「已归档」查询失败：记在 archived.error", async () => {
    const f = fakeConnection(() => {
      throw new Error("boom");
    });
    const s = createSessionsStore(f.conn);
    await s.openArchived();
    expect(s.get().archived).toMatchObject({ loading: false, error: "boom" });
  });

  it("search：query 去首尾空白后传给服务端", async () => {
    const f = fakeConnection(() => ({ items: [row("hit", 1)], next: 0 }));
    const s = createSessionsStore(f.conn);
    expect((await s.search("  正文词 ")).map((x) => x.id)).toEqual(["hit"]);
    expect(f.lists()[0].args).toEqual({ query: "正文词", limit: 50, all: false });
  });

  it("children：按 childMeta 业务键查；没有能力时取 200 条再过滤（只看业务键，不看 id）；没配 childMeta 为空；失败抛出", async () => {
    const f = fakeConnection((_c, a) => (a.meta ? { items: [row("p/1", 2, { meta: { relation: { parent: "p" } } })], next: 0 } : { items: [row("p/1", 2, { meta: { relation: { parent: "p" } } }), row("q", 1), row("p/2", 1), row("x", 1, { meta: { relation: { parent: "p" } } })], next: 0 }));
    let can = true;
    const s = createSessionsStore(f.conn, 50, { query: () => can, childMeta: "relation.parent" });
    expect((await s.children("p")).map((x) => x.id)).toEqual(["p/1"]);
    expect(f.lists()[0].args).toEqual({ meta: { "relation.parent": "p" }, all: true, limit: 200 });
    can = false;
    expect((await s.children("p")).map((x) => x.id)).toEqual(["p/1", "x"]);
    expect(f.lists()[1].args).toEqual({ all: true, limit: 200 });
    expect(await createSessionsStore(f.conn).children("p")).toEqual([]);
    const bad = fakeConnection(() => {
      throw new Error("down");
    });
    await expect(createSessionsStore(bad.conn, 50, { childMeta: "relation.parent" }).children("p")).rejects.toThrow("down");
  });
});

describe("会话列表字段守卫", () => {
  it("lastEndOf / archivedOf：字段缺省或类型不对时安全返回", () => {
    expect(lastEndOf(row("a", 1))).toBeUndefined();
    expect(lastEndOf(row("a", 1, { last_end: { turn: 1, kind: "failed" } }))?.kind).toBe("failed");
    // 线上来的坏数据（JSON 解析结果不受类型约束）
    const bad: SessionInfo = JSON.parse(JSON.stringify({ ...row("a", 1), last_end: "failed" }));
    expect(lastEndOf(bad)).toBeUndefined();
    expect(archivedOf(row("a", 1))).toBe(false);
    expect(archivedOf(row("a", 1, { archived: true }))).toBe(true);

  });
});

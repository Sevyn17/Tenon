// 会话状态的纯 reducer（protocol 2，docs/01 - 设计文档/06 - 应用协议契约.md 10.2、10.5）。不做 I/O：SessionStore 负责取快照、订阅、
// 续订，把收到的快照、日志页与事件交给这里合成界面要的状态。纯函数，便于测试与在别的框架里复用。
//
// 合成规则：
//   - 条目按 idx 排序去重；log.rewound 截到 to；log.compacted 前移 base。
//   - 流式：message.started 建流（带 entry_id、attempt），delta 追加，discarded 丢掉；entry.appended 到达时删掉
//     entry_id 等于条目 id 的流，以条目为准。
//   - 工具：tool.started / args_delta / running / ended 按 call_id 合成；对应的 tool_result 条目落库后删掉。
//   - model.retrying：记到 retry（第几次、共几次、等多久、原因）；message.started / 回合结束时清掉。
//   - turn.ended / turn.rejected：清掉本回合残留的流与工具。

import type {
  CursorRef,
  Entry,
  Envelope,
  EntryAppended,
  SessionUpdated,
  LogCompacted,
  LogRewound,
  MessageDelta,
  MessageStarted,
  Mode,
  ModelRetrying,
  QueueChanged,
  QueuedInput,
  SessionSnapshot,
  SettingsChanged,
  StateChanged,
  StreamRef,
  ToolArgsDelta,
  ToolEnded,
  ToolProgress,
  ToolRunning,
  ToolStarted,
  TurnEnded,
  TurnRejected,
  TurnStarted,
} from "./wire.gen";

export interface StreamState {
  stream_id: string;
  entry_id: string;
  part: string; // text / reasoning
  attempt: number;
  text: string;
  startedAt: number;
}

/**
 * 模型正在退避重试（易失事件 model.retrying，能力 model_retrying）。attempt 是即将开始的那次（从 2 起），
 * at 是收到事件的时刻（配合 wait_ms 算倒计时）。挂在会话上而不是流上：重试前旧流已 discarded，
 * 连接被拒时根本没有流。下一条 message.started、回合结束 / 被拒、变为 idle、新快照时清掉。
 */
export interface RetryState {
  attempt: number;
  max: number;
  wait_ms: number;
  reason: string;
  at: number;
}

export type ToolPhase = "args" | "running" | "ended";

export interface ToolState {
  call_id: string;
  name: string;
  entry_id: string;
  args: string; // 参数文本（流入中的半截 JSON，或完整参数的 JSON）
  phase: ToolPhase;
  status?: string; // ended：ok / error / cancelled
  preview?: string;
  output_ref?: string;
  /** 执行中的输出尾部（tool.progress，最新一段，替换显示）；结束后清掉。 */
  live?: string;
  startedAt: number;
  endedAt?: number;
}

export interface TurnInfo {
  turn: number;
  inputs: string[];
  startedAt: number;
}

export type LoadStatus = "idle" | "loading" | "ready" | "error";

export interface SessionState {
  id: string;
  status: LoadStatus;
  error?: string;
  title: string;
  pinned: boolean;
  /** 业务键（快照 meta；关系由产品写在这里）。 */
  meta?: unknown;
  runState: "idle" | "running";
  mode?: Mode;
  maxSteps: number;
  /** 会话的模型（别名或 provider/model）；空 = 快照里没给。 */
  model: string;
  /** 推理强度（low / medium / high）；空 = 厂商缺省。 */
  reasoning: string;
  base: number; // 压缩点
  len: number; // 日志长度（已知的最大）
  cursor: number; // 最后收到的持久游标
  entries: Entry[];
  streams: StreamState[];
  tools: ToolState[];
  /** 正在退避重试（见 RetryState）；null = 没在重试。 */
  retry: RetryState | null;
  turn: TurnInfo | null; // 进行中的回合
  lastEnd: TurnEnded | null; // 最近一次回合结束（尾巴的异常状态行用）
  rejected: TurnRejected | null;
  closed?: string; // 会话已关闭的原因
  /** 排队中的输入（能力 send.queue）：快照的 queued 与易失事件 queue.changed 的全量；空 = 没有排队。 */
  queued: QueuedInput[];
}

export function initialState(id: string): SessionState {
  return {
    id,
    status: "idle",
    title: "",
    pinned: false,
    runState: "idle",
    maxSteps: 0,
    model: "",
    reasoning: "",
    base: 0,
    len: 0,
    cursor: 0,
    entries: [],
    streams: [],
    tools: [],
    retry: null,
    turn: null,
    lastEnd: null,
    rejected: null,
    queued: [],
  };
}

/** 快照：除 live 外都来自已提交数据；live 给晚连上的客户端看正在输出的内容。 */
export function applySnapshot(s: SessionState, snap: SessionSnapshot, now = Date.now()): SessionState {
  const live = snap.live;
  return {
    ...s,
    title: snap.title,
    pinned: !!snap.pinned,
    meta: snap.meta,
    runState: snap.run_state === "running" ? "running" : "idle",
    mode: snap.mode,
    maxSteps: snap.settings.max_steps,
    model: snap.settings.model ?? "",
    reasoning: snap.settings.reasoning ?? "",
    // 排队以快照为准（重连、会话切换时覆盖易失事件攒下的）
    queued: snap.queued ?? [],
    base: snap.log.base,
    len: Math.max(s.len, snap.log.len),
    cursor: snap.cursor,
    streams: (live?.streams ?? []).map((x) => ({ ...x, attempt: 1, startedAt: now })),
    tools: (live?.tools ?? []).map((t) => ({
      call_id: t.call_id,
      name: t.name,
      entry_id: "",
      args: t.args === undefined ? "" : JSON.stringify(t.args),
      phase: t.args === undefined ? "args" : "running",
      startedAt: now,
    })),
    retry: null, // 易失状态，快照不带
    turn: snap.run_state === "running" ? (s.turn ?? { turn: live?.turn ?? 0, inputs: [], startedAt: now }) : null,
    // last_end（能力 last_end）：服务端只在 idle 时给。运行中清掉；idle 且快照没给时保留已有的
    // （旧服务端没有这个字段；新服务端没给时多半是回退清掉了，靠回合号比对 turnEnd 不再显示）。
    lastEnd: snap.run_state === "running" ? null : (snap.last_end ?? s.lastEnd),
  };
}

/** 合并一页日志（尾部或更早的一页）。 */
export function mergeEntries(s: SessionState, page: Entry[], base?: number, len?: number): SessionState {
  const entries = mergeSorted(s.entries, page);
  return {
    ...s,
    entries,
    base: base ?? s.base,
    len: Math.max(s.len, len ?? 0, entries.length ? entries[entries.length - 1].idx + 1 : 0),
  };
}

function mergeSorted(a: Entry[], b: Entry[]): Entry[] {
  if (b.length === 0) return a;
  const last = a[a.length - 1];
  // 流式追加是热路径：有序单条直接接尾，避免每条事件都重建 Map 并全量排序。
  if (b.length === 1 && (!last || b[0].idx > last.idx)) return [...a, b[0]];
  const m = new Map<number, Entry>();
  for (const e of a) m.set(e.idx, e);
  for (const e of b) m.set(e.idx, e);
  return [...m.values()].sort((x, y) => x.idx - y.idx);
}

/** 是否还有更早的条目没取（第一条之前还有日志）。 */
export function hasOlder(s: SessionState): boolean {
  return (s.entries[0]?.idx ?? s.len) > 0;
}

/** 一条事件 → 新状态。不属于本会话的事件原样返回。 */
export function reduce(s: SessionState, ev: Envelope, now = Date.now()): SessionState {
  if (ev.session !== s.id) return s;
  if (ev.kind === "session.synced") {
    const { cursor } = ev.data as CursorRef;
    return Number.isSafeInteger(cursor) && cursor > s.cursor ? { ...s, cursor } : s;
  }
  if (ev.cursor && (ev.cursor < s.cursor || (ev.cursor === s.cursor && ev.kind !== "log.compacted"))) return s;
  if (ev.cursor && ev.cursor > s.cursor) s = { ...s, cursor: ev.cursor };
  switch (ev.kind) {
    case "entry.appended": {
      const e = (ev.data as EntryAppended).entry;
      const st = mergeEntries(s, [e]);
      return {
        ...st,
        streams: s.streams.filter((x) => x.entry_id !== e.id),
        tools: e.item.kind === "tool_result" ? s.tools.filter((t) => t.call_id !== e.item.call_id) : s.tools,
      };
    }
    case "log.rewound": {
      const to = (ev.data as LogRewound).to;
      const entries = s.entries.filter((e) => e.idx < to);
      // 结束原因所在的回合被截掉了：不再挂着（服务端回退时也清空 last_end）
      const cut = s.entries.find((e) => e.idx >= to);
      const lastEnd = s.lastEnd && cut && cut.turn <= s.lastEnd.turn ? null : s.lastEnd;
      return { ...s, entries, len: to, base: Math.min(s.base, to), lastEnd };
    }
    case "log.compacted":
      return { ...s, base: (ev.data as LogCompacted).upto };
    case "session.state_changed": {
      const d = ev.data as StateChanged;
      const running = d.run_state === "running";
      // 回合结束那次检查点写的 state_changed 带 last_end（持久事件，晚到的订阅回放也能拿到）；
      // 变为 running 清空；idle 但没带（预算挂起后恢复之类）保留原值。
      const lastEnd = running ? null : (d.last_end ?? s.lastEnd);
      return { ...s, runState: running ? "running" : "idle", turn: running ? s.turn : null, lastEnd, retry: running ? s.retry : null };
    }
    case "session.settings_changed": {
      const st = (ev.data as SettingsChanged).settings;
      return { ...s, maxSteps: st.max_steps, model: st.model ?? s.model, reasoning: st.reasoning ?? "" };
    }
    case "queue.changed":
      return { ...s, queued: (ev.data as QueueChanged).queued ?? [] };
    case "session.mode_changed":
      return { ...s, mode: ev.data as Mode };
    case "session.updated": {
      const d = ev.data as SessionUpdated;
      return { ...s, title: d.title, pinned: d.pinned };
    }
    case "session.closed":
      return { ...s, closed: (ev.data as { reason?: string }).reason ?? "closed" };
    case "turn.started": {
      const d = ev.data as TurnStarted;
      return { ...s, runState: "running", turn: { turn: d.turn, inputs: d.inputs ?? [], startedAt: now }, lastEnd: null, rejected: null };
    }
    case "turn.ended":
      return { ...s, runState: "idle", turn: null, streams: [], tools: [], retry: null, lastEnd: ev.data as TurnEnded };
    case "turn.rejected":
      return { ...s, runState: "idle", turn: null, streams: [], tools: [], retry: null, rejected: ev.data as TurnRejected };
    case "model.retrying": {
      const d = ev.data as ModelRetrying;
      return { ...s, retry: { attempt: d.attempt, max: d.max, wait_ms: d.wait_ms, reason: d.reason ?? "", at: now } };
    }
    case "message.started": {
      const d = ev.data as MessageStarted;
      return {
        ...s,
        retry: null,
        streams: [...s.streams.filter((x) => x.stream_id !== d.stream_id), { ...d, text: "", startedAt: now }],
      };
    }
    case "message.delta": {
      const d = ev.data as MessageDelta;
      return { ...s, streams: s.streams.map((x) => (x.stream_id === d.stream_id ? { ...x, text: x.text + d.text } : x)) };
    }
    case "message.discarded": {
      const d = ev.data as StreamRef;
      return { ...s, streams: s.streams.filter((x) => x.stream_id !== d.stream_id) };
    }
    case "tool.started": {
      const d = ev.data as ToolStarted;
      if (s.tools.some((t) => t.call_id === d.call_id)) return s;
      return {
        ...s,
        tools: [...s.tools, { call_id: d.call_id, name: d.name, entry_id: d.entry_id, args: "", phase: "args", startedAt: now }],
      };
    }
    case "tool.args_delta": {
      const d = ev.data as ToolArgsDelta;
      return { ...s, tools: s.tools.map((t) => (t.call_id === d.call_id ? { ...t, args: t.args + d.text } : t)) };
    }
    case "tool.running": {
      const d = ev.data as ToolRunning;
      const args = JSON.stringify(d.args ?? {});
      const exists = s.tools.some((t) => t.call_id === d.call_id);
      const tools = exists
        ? s.tools.map((t) => (t.call_id === d.call_id ? { ...t, args, phase: "running" as const } : t))
        : [...s.tools, { call_id: d.call_id, name: "", entry_id: "", args, phase: "running" as const, startedAt: now }];
      return { ...s, tools };
    }
    case "tool.progress": {
      const d = ev.data as ToolProgress;
      if (d.text === undefined) return s;
      return { ...s, tools: s.tools.map((t) => (t.call_id === d.call_id && t.phase === "running" ? { ...t, live: d.text } : t)) };
    }
    case "tool.ended": {
      const d = ev.data as ToolEnded;
      return {
        ...s,
        tools: s.tools.map((t) =>
          t.call_id === d.call_id
            ? { ...t, phase: "ended", status: d.status, preview: d.preview, output_ref: d.output_ref, endedAt: now, live: undefined }
            : t,
        ),
      };
    }
  }
  return s;
}

/**
 * 某回合的结束原因（回合尾巴的异常状态用）：只有 lastEnd 的回合号等于它时才给，避免把上一回合 /
 * 已回退掉的回合的错误挂到别的回合上。
 */
export function turnEnd(s: Pick<SessionState, "lastEnd">, turn: number): TurnEnded | null {
  return s.lastEnd && s.lastEnd.turn === turn ? s.lastEnd : null;
}

// ---- 派生：按回合分组（界面渲染与回合尾巴用） ----

export interface TurnGroup {
  turn: number;
  entries: Entry[];
  /** 回合是否已结束（后面有新回合，或会话空闲且不是进行中的回合）。 */
  done: boolean;
}

/** 把条目按回合号分组（回合号相同、连续的条目为一组）。 */
export function groupTurns(s: SessionState): TurnGroup[] {
  const out: TurnGroup[] = [];
  for (const e of s.entries) {
    const last = out[out.length - 1];
    if (last && last.turn === e.turn) last.entries.push(e);
    else out.push({ turn: e.turn, entries: [e], done: true });
  }
  const last = out[out.length - 1];
  if (last && s.turn && s.turn.turn === last.turn) last.done = false;
  return out;
}

/** 某个调用 id 的工具结果条目（工具卡显示结果用）。 */
export function resultIndex(s: SessionState): Map<string, Entry> {
  const m = new Map<string, Entry>();
  for (const e of s.entries) if (e.item.kind === "tool_result" && e.item.call_id) m.set(e.item.call_id, e);
  return m;
}

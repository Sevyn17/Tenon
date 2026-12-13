package agent

// 持久化（M1.7–1.9）：每次停顿一个 SQLite 事务（store.Store.Commit）。
//
// 时机（session-host H11 / H17）：
//   - 模型调用前：新条目 + 头部（含 pending_model_request_id）+ 请求记录，同一事务；
//   - 执行工具前：新条目 + 头部（S5）；
//   - 回合结束：新条目 + 头部，run_state = idle。
//
// 恢复（03 §8.3）：WaitingModel 读请求记录重组并校验 final_hash，命中则原样重发；
// WaitingTools 按原调用 id 查幂等记录：done 直接取回，started 回"状态未知"，无记录才执行。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Sevyn17/tenon/runtime/reqlog"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// Open 打开会话：存在则恢复（返回 true），不存在则用 cfg 新建。
// 恢复出的待满足需求留给 Recover 继续驱动。
func (a *Agent) Open(ctx context.Context, cfg *session.Config) (bool, error) {
	return a.OpenAs(ctx, cfg, store.SessionMeta{ID: a.SessionID, Workdir: a.Workdir})
}

// OpenAs 同 Open；新建时用给定的会话行字段（业务键、工作目录、定义名等）。
func (a *Agent) OpenAs(ctx context.Context, cfg *session.Config, meta store.SessionMeta) (bool, error) {
	if a.Store == nil || a.SessionID == "" {
		return false, errors.New("agent: 未配置存储或会话 id")
	}
	l, err := a.Store.Load(ctx, a.SessionID, nil)
	if errors.Is(err, store.ErrNotFound) {
		// 新会话：先按会话行的工作目录重算系统块（AGENTS.md、提示里的工作目录随会话目录走，docs/89 §3.3）。
		if a.Ctx != nil {
			a.Ctx.SetWorkdir(meta.Workdir)
		}
		if a.RefreshSystem != nil && cfg != nil {
			sys, err := a.RefreshSystem()
			if err != nil {
				return false, err
			}
			c := *cfg
			c.System = sys
			cfg = &c
		}
		a.Core = session.New(cfg)
		meta.ID = a.SessionID
		if err := a.fillUseConfig(&meta); err != nil {
			return false, err
		}
		if err := a.Store.CreateSession(ctx, meta, a.Core.Snapshot().Header, nil); err != nil {
			return false, err
		}
		a.buf.committed = 0
		a.buf.remember("idle", a.Core.Snapshot().Header)
		a.bindCtx(meta)
		a.publishSnapshot(a.Core.Snapshot())
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c, err := session.Restore(l.Snapshot)
	if err != nil {
		return false, err
	}
	a.Core = c
	a.bindCtx(l.Meta)
	a.buf.committed = l.Snapshot.Header.LogLen
	run := l.RunState
	if run == "" {
		run = "idle"
	}
	a.buf.remember(run, l.Snapshot.Header)
	a.publishSnapshot(c.Snapshot())
	a.resumed = recovery{need: c.Resumed()}
	if n := a.resumed.need; n != nil && n.Kind == session.NeedModel {
		a.resumed.req, a.resumed.view = a.recoverRequest(ctx, n.Model.RequestID)
	}
	return true, nil
}

// LoadFull 从 0 重读整份日志，把内核换成全长窗口：回退到压缩点之前这类需要更早条目的操作用。
// 只在 Idle、内存与存储一致（没有未提交的改动）时可用；读到的 log_len 与内存不符说明别的写者推进过会话，拒换。
func (a *Agent) LoadFull(ctx context.Context) error {
	if a.Store == nil || a.Core == nil {
		return errors.New("agent: 会话未打开")
	}
	if a.Core.Status() != session.StatusIdle {
		return session.ErrNotIdle
	}
	if s := a.Core.Snapshot(); s.Header.LogLen != a.buf.committed {
		return fmt.Errorf("%w: 有未提交的改动，不能重读整份日志", session.ErrState)
	}
	zero := 0
	l, err := a.Store.Load(ctx, a.SessionID, &zero)
	if err != nil {
		return err
	}
	if l.Snapshot.Header.LogLen != a.buf.committed {
		return fmt.Errorf("%w: 存储里的日志长度 %d 与内存 %d 不一致", store.ErrConflict, l.Snapshot.Header.LogLen, a.buf.committed)
	}
	c, err := session.Restore(l.Snapshot)
	if err != nil {
		return err
	}
	a.Core = c
	return nil
}

// Rewindow 按头部的压缩点重新开窗：全长内核换成只含 [CompactionBase, LogLen) 的内核，释放更早的条目。
// 窗口已经是从压缩点开始（或没有压缩点）时什么都不做。
func (a *Agent) Rewindow() error {
	if a.Core == nil {
		return errors.New("agent: 会话未打开")
	}
	s := a.Core.Snapshot()
	if s.Base >= s.Header.CompactionBase {
		return nil
	}
	c, err := session.Restore(session.Snapshot{Header: s.Header, Base: s.Header.CompactionBase,
		Entries: s.Entries[s.Header.CompactionBase:]})
	if err != nil {
		return err
	}
	a.Core = c
	a.publishSnapshot(c.Snapshot())
	return nil
}

// fillUseConfig 新会话落库前把配置里的组件配置存成 use_config（docs/89 §3.1：配置只来自 Resolver，
// 内核不读多层配置、不算配置链）。调用方已经给了 use_config 就尊重它；没有配置就什么都不做。
func (a *Agent) fillUseConfig(meta *store.SessionMeta) error {
	if len(meta.UseConfig) > 0 || a.Cfg == nil || len(a.Cfg.Use) == 0 {
		return nil
	}
	raw, err := json.Marshal(a.Cfg.Use)
	if err != nil {
		return err
	}
	meta.UseConfig = raw
	return nil
}

// Pending 报告是否有恢复出的未完成回合。
func (a *Agent) Pending() bool { return a.resumed.need != nil }

// Recover 继续上次中断的回合；没有则立即返回 Done。
func (a *Agent) Recover(ctx context.Context) (session.EndReason, error) {
	need := a.resumed.need
	if need == nil {
		return session.DoneReason(), nil
	}
	a.resumed.need = nil
	return a.drive(ctx, need)
}

// recoverRequest 按请求记录重组上次发出的请求与它所用的压缩视图（重发时请求记录保持同一视图）；
// 记录缺失或哈希不符返回 nil（按当前日志重新构造）。
func (a *Agent) recoverRequest(ctx context.Context, requestID string) (*session.Request, *reqlog.CompactionView) {
	sr, err := a.Store.GetRequest(ctx, a.SessionID, requestID)
	if err != nil || sr == nil {
		return nil, nil
	}
	r, err := a.fromStore(ctx, sr)
	if err != nil {
		return nil, nil
	}
	req, err := reqlog.Rebuild(r, a.Core.Context())
	if err != nil {
		return nil, nil
	}
	return &req, r.View
}

// checkpoint 把内核自上次提交以来的变化写入一个事务。
func (a *Agent) checkpoint(ctx context.Context, run string, rec *reqlog.Record) error {
	if a.Store == nil {
		return nil
	}
	// 持久化不随回合取消中止：取消后的收尾（cancel 条目、回合结束头部）也必须落库。
	ctx = context.WithoutCancel(ctx)
	s := a.Core.Snapshot()
	cp := store.Checkpoint{SessionID: a.SessionID, Epoch: a.Epoch, ExpectLogLen: a.buf.committed, Header: s.Header, RunState: run}
	from := a.buf.committed
	if s.Header.LogLen < a.buf.committed { // rewind 后立即 checkpoint，截断点即新 log_len
		t := s.Header.LogLen
		cp.TruncateFrom = &t
		from = t
	}
	if from < s.Base {
		from = s.Base
	}
	cp.AppendFrom = from
	if off := from - s.Base; off < len(s.Entries) {
		cp.Append = s.Entries[off:]
	}
	if rec != nil {
		sr, err := toStore(rec)
		if err != nil {
			return err
		}
		cp.Request = sr
	}
	// 会话行预览（客户端改进 M7 协议T9）：按内存窗口现算，回退后窗口已截断，自然得到新值；算不出（空串）存储保留原值。
	cp.Preview = store.Preview(s.Entries)
	cp.ConsumeInbox = a.buf.consume
	if len(a.buf.outbox) > 0 {
		cp.Outbox = append([]store.OutboxItem(nil), a.buf.outbox...)
	}
	hub, hubN := a.tools.snapshot()
	cp.Spans = append(append([]store.Span(nil), a.buf.spans...), hub...)
	cp.LastEnd = a.buf.lastEnd                   // 回合结束原因与 run_state 同一事务（提交失败时留在缓冲里，下次重试）
	cp.Events = a.buf.stateEvents(run, s.Header) // 运行状态、设置、Ext 变化随检查点写持久事件（06 10.2.2 规则 2）
	cp.Events = append(cp.Events, a.buf.events...)
	if err := a.Store.Commit(ctx, cp); err != nil {
		return err
	}
	a.tools.drop(hubN)
	a.buf.reset(s.Header.LogLen)
	a.buf.remember(run, s.Header)
	a.publishSnapshot(s)
	return nil
}

// publishSnapshot 记下最近一次提交（或打开时恢复）的会话快照，供 actor 之外的读者用（Committed）。
// 条目切片复制一份：Core 截断（Rewind）后再追加会改写原底层数组里的位置。条目本身只读、共享。
func (a *Agent) publishSnapshot(s session.Snapshot) {
	// 不复制条目切片：内核只往末尾追加（读者看不到超出自己长度的部分），Rewind 截掉容量后再追加
	// 会换新底层数组，已发出去的快照不会被改写（2026-11-04 审查 P1-40：原先每次提交复制整个切片，
	// 整条会话累计 O(n²)）。
	a.snap.set(s)
}

// Committed 最近一次提交的会话快照（只读）。actor 之外读会话状态一律用它，不要直接读 Core——
// Core 只由会话自己的 actor 改，从别的 goroutine 读是数据竞争。会话还没打开时返回零值。
func (a *Agent) Committed() session.Snapshot {
	s, _ := a.snap.get()
	return s
}

func toStore(r *reqlog.Record) (*store.RequestRecord, error) {
	body, err := json.Marshal(r.Shell)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	sr := &store.RequestRecord{RequestID: r.RequestID, ShellHash: hex.EncodeToString(sum[:]), ShellBody: body,
		PrefixBase: r.PrefixBase, PrefixEnd: r.PrefixEnd, FinalHash: r.FinalHash}
	if r.View != nil {
		if sr.CompactionView, err = json.Marshal(r.View); err != nil {
			return nil, err
		}
	}
	if sr.Composition, err = json.Marshal(r.Composition); err != nil {
		return nil, err
	}
	return sr, nil
}

func (a *Agent) fromStore(ctx context.Context, sr *store.RequestRecord) (*reqlog.Record, error) {
	body, err := a.Store.ShellBody(ctx, sr.ShellHash)
	if err != nil {
		return nil, err
	}
	r := &reqlog.Record{RequestID: sr.RequestID, PrefixBase: sr.PrefixBase, PrefixEnd: sr.PrefixEnd, FinalHash: sr.FinalHash}
	if err := json.Unmarshal(body, &r.Shell); err != nil {
		return nil, err
	}
	if len(sr.CompactionView) > 0 {
		r.View = &reqlog.CompactionView{}
		if err := json.Unmarshal(sr.CompactionView, r.View); err != nil {
			return nil, err
		}
	}
	return r, nil
}

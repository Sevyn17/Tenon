// actor 的循环与命令处理（从 host.go 拆出，2026-11-12）。
//
// actor 是一个会话的执行体：从命令队列取命令、跑回合、处理挂起与恢复、
// 管理回合间的空闲行为。Host 负责装配与查找，actor 负责单个会话的运转。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/mail"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// enqueue 外部命令入口：Cancel / Confirm 立即生效；其余排队。
func (a *actor) enqueue(c Command) error {
	select {
	case <-a.stop:
		return ErrClosed
	case <-a.exit:
		return ErrClosed
	default:
	}
	switch c.Kind {
	case "barrier":
		select {
		case a.in <- c:
			return nil
		case <-a.stop:
			return ErrClosed
		case <-a.exit:
			return ErrClosed
		}
	case Cancel:
		if c.ItemID != "" {
			if !a.cancelInput(c.ItemID) {
				reply(c, nil)
				return nil
			}
		} else {
			a.mu.Lock()
			if a.cancel != nil {
				a.cancel()
			}
			a.mu.Unlock()
		}
		// 内核只取消本会话并发「会话已取消」事件；连带取消（子会话等）由产品订阅事件处理（docs/89 §会话关系）。
		a.h.publish(a.id, EventCancelled, nil)
		reply(c, nil)
		return nil
	case Confirm:
		a.mu.Lock()
		w, ok := a.waiters[c.CallID]
		a.mu.Unlock()
		if !ok {
			reply(c, fmt.Errorf("host: 调用 %s 不在等待确认", c.CallID))
			return nil
		}
		select {
		case w <- c.Approve:
		default:
		}
		reply(c, nil)
		return nil
	case Deliver:
		// 信封已由 Host.Deliver 落 inbox；这里只叫醒 actor（队列满时留给 actor 自己 drainInbox）。
		a.mailDirty.Store(true)
		reply(c, nil)
		select {
		case a.in <- c:
		default:
		}
		return nil
	case Send, Note:
		if !a.h.enter() {
			return ErrClosed
		}
		defer a.h.workers.Done()
		if c.ItemID == "" {
			c.ItemID = NewItemID()
		}
		kind := store.InboxInput
		if c.Kind == Note {
			kind = store.InboxNote
		} else if c.Queue {
			kind = store.InboxQueued // 排队（M12 协议T20）：回合中不插入，回合结束后单独开回合
		}
		in := c.Content
		if len(in) == 0 {
			in = session.Content{session.NewTextPart(c.Text)}
		}
		body, _ := json.Marshal(in)
		fresh, err := a.h.DB.Admit(context.Background(), a.id, store.InboxItem{ItemID: c.ItemID, Kind: kind,
			Input: string(body), Trust: c.Trust, Trace: c.Trace, Source: c.Source})
		if err != nil {
			return err
		}
		a.mailDirty.Store(true)
		reply(c, nil) // 先落 inbox 再确认（D2）
		if !fresh {
			return nil // 重放：首次准入胜出，不再触发（D6）
		}
		if kind == store.InboxQueued {
			a.h.publishQueue(a.id)
		}
		c.done = nil
		select {
		case a.in <- c: // 唤醒 actor 处理 inbox
		default: // 队列满说明 actor 还有待办命令，处理完会顺带消费 inbox
		}
		return nil
	}
	select {
	case a.in <- c:
		return nil
	default:
		return ErrBusy
	}
}

func reply(c Command, err error) {
	if c.done != nil {
		c.done <- err
	}
}

func (a *actor) run() {
	defer func() {
		if r := recover(); r != nil { // panic：不写头部，下次从最后一次 checkpoint 恢复
			a.exitErr = fmt.Errorf("host: 会话 %s panic: %v", a.id, r)
		}
		a.h.remove(a.id)
		if a.holder != "" { // 释放写租约；不匹配（已被接管）时存储忽略
			_ = a.h.DB.ReleaseLease(context.Background(), a.id, a.holder, a.epoch)
		}
		a.once.Do(func() { close(a.exit) })
	}()
	select {
	case <-a.stop:
		a.exitErr = ErrClosed
		return
	default:
	}
	ctx := context.Background()
	// 打开时有未完成回合：先续跑（WaitingModel 原样重发，WaitingTools 按原 id 续答）。
	if a.ag.Pending() {
		end, err := a.turn(ctx, a.prepareTurn(ctx), true, func(tctx context.Context) (session.EndReason, error) { return a.ag.Recover(tctx) })
		if err == nil {
			err = turnErr(end)
		}
		if err != nil {
			if a.turnFailed(ctx, err) {
				return
			}
		}
	}
	if stop, err := a.drainInbox(ctx); err != nil || stop {
		a.exitErr = err
		return
	}
	for {
		var sleepC <-chan time.Time
		var timer *time.Timer
		if a.h.SleepAfter > 0 {
			timer = time.NewTimer(a.h.SleepAfter)
			sleepC = timer.C
		}
		var c Command
		select {
		case <-a.stop:
			if timer != nil {
				timer.Stop()
			}
			a.exitErr = ErrClosed
			return
		case c = <-a.in:
			if timer != nil {
				timer.Stop()
			}
		case <-sleepC:
			slept, err := a.sleep(ctx)
			if err != nil {
				a.exitErr = err
				return
			}
			if slept {
				return
			}
			continue
		}
		stop, err := a.idle(ctx, c)
		if c.Kind != "barrier" {
			reply(c, err)
		}
		if stop {
			return
		}
		if stop, err := a.drainInbox(ctx); err != nil || stop {
			if c.Kind == "barrier" {
				reply(c, err)
			}
			a.exitErr = err
			return
		}
		if c.Kind == "barrier" { // Wait：inbox 处理完才返回；顶层会话最近一轮失败时带上失败原因
			reply(c, a.failErr)
		}
	}
}

// sleep 空闲超时：把会话置为休眠并让 actor 退出（defer 释放租约与对象，02 2.2）。
// 还有未完成回合、未处理信件、预算挂起或刚到的命令时不休眠。返回 true 表示已休眠。
func (a *actor) sleep(ctx context.Context) (bool, error) {
	if a.ag.Pending() {
		return false, nil
	}
	// 预算挂起的会话保持活跃（对象与租约都不释放），只是不开回合。
	if st, err := a.h.DB.SessionStatus(ctx, a.id); err == nil && st != store.StatusActive {
		return false, nil
	}
	items, err := a.h.DB.Inbox(ctx, a.id)
	if err != nil {
		return false, err
	}
	if wakeable(items) { // 只剩背景信件不妨碍休眠：它们留在信箱，下一封 wake 唤醒时一起处理
		return false, nil
	}
	// 队列里可能有刚到的 Idle 命令：放回去继续处理，不睡。
	select {
	case c := <-a.in:
		select {
		case a.in <- c:
		default:
		}
		return false, nil
	default:
	}
	a.mu.Lock()
	busy := a.inTurn
	a.mu.Unlock()
	if busy {
		return false, nil
	}
	// 条件迁移带自己的纪元：状态被别人推进（如已唤醒）或纪元不符时留在 active 继续等。
	if err := a.h.DB.SetSessionStatus(ctx, a.id, store.StatusActive, store.StatusSleeping, a.epoch); err != nil {
		if errors.Is(err, store.ErrStateMismatch) {
			return false, nil
		}
		return false, err
	}
	a.h.publish(a.id, "session_sleep", map[string]any{"epoch": a.epoch})
	return true, nil
}

// ScanOnce 兜底扫描：唤醒信箱里有信件的休眠会话（02 2.2）。并发扫描由租约决定谁生效。
func (h *Host) ScanOnce(ctx context.Context) (int, error) {
	if sc, ok := h.DB.(store.SleepScanner); ok { // 一次查出有可唤醒信件的休眠会话（审查 P1-37）
		ids, err := sc.SleepingWithMail(ctx, []string{store.InboxInput, store.InboxNotice, store.InboxQueued}, ScanBatch)
		if err != nil {
			return 0, err
		}
		woke := 0
		for _, id := range ids {
			if _, err := h.OpenExisting(ctx, id); err == nil {
				woke++
			}
		}
		return woke, nil
	}
	ids, err := h.DB.SessionsWithStatus(ctx, store.StatusSleeping, ScanBatch)
	if err != nil {
		return 0, err
	}
	woke := 0
	for _, id := range ids {
		items, err := h.DB.Inbox(ctx, id)
		if err != nil || !wakeable(items) {
			continue // 已关闭 / 被删 / 没有要处理的信件（只有背景信件不唤醒）：跳过
		}
		if _, err := h.OpenExisting(ctx, id); err != nil {
			continue // 已被别的节点接管或已关闭：跳过
		}
		woke++
	}
	return woke, nil
}

// ScanBatch 兜底扫描每轮最多唤醒的会话数。
const ScanBatch = 64

// ScanLoop 周期跑 ScanOnce，直到 ctx 取消。
func (h *Host) ScanLoop(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = h.ScanOnce(ctx)
		}
	}
}

// Suspend 预算挂起（02 2.2）：停在检查点、不再开新回合，信箱里的信件保留；
// 补足预算或应用显式 Resume 后从检查点继续（T3 起由守卫在预算用尽时调用）。
//
// 挂起在会话自己的 actor 里执行（会话核心只由 actor 改）：回合进行中调用时等本回合结束后
// 再挂起，返回时已生效。ctx 只约束等待。
func (h *Host) Suspend(ctx context.Context, id, reason string) error {
	hd, ok := h.Get(id)
	if !ok {
		return fmt.Errorf("host: 会话 %s 没打开，不能挂起", id)
	}
	c := Command{Kind: Suspend, Text: reason, done: make(chan error, 1)}
	if err := hd.a.enqueue(c); err != nil {
		return err
	}
	return awaitCommandContext(ctx, c.done, hd.a.exit)
}

// resumeSuspendedOnly 标记 Host.Resume 发出的 Resume 命令：只解除挂起，不续跑中断的回合。
const resumeSuspendedOnly = "suspended_only"

// Resume 解除预算挂起（与 Suspend 对称，02 2.2）：会话回到活跃，信箱里保留的信件由主循环处理。
// 会话没打开时先打开（挂起的会话打开后不开回合）；会话不存在返回 ErrSessionNotFound；
// 没有挂起时什么都不做、返回 nil（不会续跑中断的回合，那是 Command{Kind: Resume} 的另一种用法）。
func (h *Host) Resume(ctx context.Context, id string) error {
	hd, err := h.OpenExisting(ctx, id)
	if err != nil {
		return err
	}
	c := Command{Kind: Resume, Text: resumeSuspendedOnly, done: make(chan error, 1)}
	if err := hd.a.enqueue(c); err != nil {
		return err
	}
	return awaitCommandContext(ctx, c.done, hd.a.exit)
}

func (a *actor) changeSuspension(ctx context.Context, suspend bool, reason string) (bool, error) {
	from, to, run := store.StatusSuspended, store.StatusActive, "idle"
	var value any
	if suspend {
		from, to, run, value = store.StatusActive, store.StatusSuspended, "suspended", reason
	}
	candidate, err := a.ag.Core.IdleCandidate()
	if err != nil {
		return false, err
	}
	if err := candidate.SetExt("rt.suspended", value); err != nil {
		return false, err
	}
	err = a.ag.CommitIdle(ctx, candidate, run, a.withSessionUpdate(func(ctx context.Context, view store.Store) error {
		return view.SetSessionStatus(ctx, a.id, from, to, a.epoch)
	}))
	if err != nil {
		return !errors.Is(err, store.ErrStateMismatch), err
	}
	if suspend {
		a.h.publish(a.id, "session.suspended", map[string]any{"reason": reason})
	} else {
		a.h.publish(a.id, "session.resumed", nil)
	}
	return false, nil
}

// idle 主循环只处理 Idle（H6）。返回 true 表示 actor 退出。
func (a *actor) idle(ctx context.Context, c Command) (bool, error) {
	core := a.ag.Core
	switch c.Kind {
	case Send, Note, Deliver, "barrier":
		return false, nil // 已落 inbox，由 drainInbox 处理
	case Resume:
		// 预算挂起 → 恢复（02 2.2）：不重开回合，回到活跃并交给主循环处理信箱。
		if st, serr := a.h.DB.SessionStatus(ctx, a.id); serr != nil {
			return false, serr
		} else if st == store.StatusSuspended {
			return a.changeSuspension(ctx, false, "")
		}
		if c.Text == resumeSuspendedOnly { // Host.Resume：只解除挂起，没挂起就什么都不做
			return false, nil
		}
		need, err := core.Resume()
		if err != nil {
			return false, err
		}
		end, terr := a.turn(ctx, a.prepareTurn(ctx), false, func(tctx context.Context) (session.EndReason, error) { return a.ag.Drive(tctx, need) })
		if terr == nil {
			terr = turnErr(end)
		}
		if terr != nil {
			if a.turnFailed(ctx, terr) {
				return true, terr
			}
			return false, terr // actor 留着，失败照样交回给 Resume 的调用方
		}
		return false, nil
	case Steer:
		return false, session.ErrNotWaiting
	case Record, SetExt, SetConfig, SetWorkdir, Compact:
		return a.writeIdle(ctx, c)
	case Rewind:
		if err := a.checkCursor(ctx, c.IfCursor); err != nil {
			return false, err
		}
		truncated, err := a.rewind(ctx, &c)
		return truncated && err != nil, err
	case Suspend:
		return a.changeSuspension(ctx, true, c.Text)
	case Drain:
		_ = core.SetExt("rt.drained", true) // 区分正常退出与崩溃（D1）
		return true, a.ag.Commit(ctx)
	case Close:
		reason := c.Text
		if reason == "" {
			reason = "closed"
		}
		a.ag.AddEvent(store.EventClosed, map[string]any{"reason": reason}) // 持久事件，与关闭的检查点同事务（06 10.5 表一）
		return true, a.ag.Commit(ctx)
	}
	return false, fmt.Errorf("host: 未知命令 %q", c.Kind)
}

// drainInbox 处理 inbox：通知进状态更新，wake/context 按权限主体合并成一条用户消息后开回合
// （13 13.3）；只有背景/通知时不开回合，等下一次 wake。旧格式 note 仍拼在输入前（H7 / H10）。
//
// 返回 stop=true 表示回合间处理的暂存命令要求 actor 退出（Close / Drain）。每个回合结束后先处理回合中
// 暂存的 Idle 命令，再取下一批：信箱积压时 Suspend / Close 不必等信箱清空（2026-11-04 审查 P1-15）。
func (a *actor) drainInbox(ctx context.Context) (stop bool, err error) {
	defer func() {
		if !stop && err == nil {
			a.replyBarriers(a.failErr)
		}
	}()
	for {
		select {
		case <-a.stop:
			return true, ErrClosed
		default:
		}
		a.mu.Lock()
		a.claimed = nil // 守卫拒绝 / 只记录的批次 continue 时也要清掉上一批的认领（M12 协议T20）
		a.mu.Unlock()
		// 先处理上一回合（含 Recover / Resume 开的回合）暂存的 Idle 命令，再取下一批。
		if stop, err := a.flushQueued(ctx); stop || err != nil {
			return stop, err
		}
		// 预算挂起：信箱保留、不开新回合（02 2.2：补足预算或显式 Resume 后从检查点继续）。
		// 每轮都查：回合间处理的 Suspend 要在下一批之前生效。
		if status, err := a.h.DB.SessionStatus(ctx, a.id); err != nil {
			return false, err
		} else if status == store.StatusSuspended {
			return false, a.rejectSuspendedInputs(ctx)
		}
		items, err := a.h.DB.Inbox(ctx, a.id)
		if err != nil {
			return false, err
		}
		if len(items) == 0 {
			return false, nil
		}
		// 回合开始时已在信箱里的项（快照）：中途插入不取它们，留给下一回合（13 13.3 分轮）。
		turnStart := inboxSet(itemIDs(items))
		// 通知类信封先应用（12：notice 进下一次状态更新），并确认消费。
		if done, err := a.applyNotices(ctx, items); err != nil {
			return false, err
		} else if done {
			a.turnQueued = nil
			continue
		}
		batch := collectDrainBatch(items, a.processing)
		if batch == nil {
			return false, nil
		}
		content, env, untrusted, batchTrace := renderBatchWithTrace(batch)
		consume := make([]string, len(batch))
		for i, it := range batch {
			consume[i] = it.ItemID
		}
		// 排队项（M12 协议T20）：在锁内核对它还没被 Unqueue 取消，并登记为已认领，之后的取消一律失败。
		if q := queuedIDs(batch); len(q) > 0 {
			ok, err := a.claimQueued(ctx, q)
			if err != nil {
				return false, err
			}
			if !ok {
				continue // 读信箱之后被取消了：重读
			}
			a.h.publishQueue(a.id)
		}
		turnCtx := a.prepareTurn(ctx)
		a.processing = inboxSet(consume) // 本条正在被本回合消费：回合中插入不得重复取它
		a.turnQueued = turnStart         // 回合开始时已在信箱、但不属于本回合的项：中途插入跳过
		for _, id := range consume {     // 本回合消费的项不算「早先排队」——它们就是本条消息
			delete(a.turnQueued, id)
		}
		// 每回合都按本批输入重设 trace：信封用自己的 trace；非信封输入（Send/Note）默认置空，
		// 免得沿用上一回合的 trace。只有「延续某个任务」的调用方（子智能体、工作组成员）会带 trace，
		// 那种情况用批次里的（16 篇 L17：否则子会话链路断开，explain <父 trace> 看不到子会话）。
		trace := env.Trace
		if trace == "" {
			trace = batchTrace
		}
		a.ag.SetTrace(trace)
		// 触发链信息：本回合发出的信封沿用本批里最大的跳数、来源可信度只降不升（08 8.7）。
		a.ag.SetTurnOrigin(agent.TurnOrigin{Hop: batchHop(batch), Untrusted: untrusted, From: env.From.String()})
		a.ag.Ctx.SetUntrusted(untrusted) // 本回合输入是否含不可信来源（钩子、邮件扫描读它）
		// 本轮触发者（T4f，08 8.3）：守卫按它的用户层上限重解权限。非人触发（组件/智能体）置空。
		if env.From.Kind == mail.AddrHuman {
			a.ag.Ctx.SetTrigger(env.From.ID)
		} else {
			a.ag.Ctx.SetTrigger("")
		}
		// 用算好的 trace（可能是信封的，也可能是 Send 带上来的），不要只看 env.Trace：
		// 非信封输入的 env 是零值，只看它会漏记子会话的 trace 事件（16 篇 L17）。
		if trace != "" {
			a.h.recordTrace(trace, a.id, "session", "")
		}
		m := envelopeMeta(env, untrusted)
		applyBatchSource(m, env, batch)
		m[session.MetaClientIDs] = consume // 本回合吃进的输入（protocol 2 entry.client_ids、turn.started.inputs）
		if hk := a.h.Hooks.BeforeTurn; hk != nil {
			nc, d, err := hk(a.id, content, untrusted)
			if err != nil {
				d = Deny // Guard FailClosed
			}
			switch d {
			case Deny:
				a.clearTurn()
				reason := "denied"
				denied := ErrNotAllowed
				if err != nil {
					reason = err.Error()
					denied = fmt.Errorf("%w: %w", ErrNotAllowed, err)
				}
				// inputs / reason 供 protocol 2 的 turn.rejected：被拒的是哪些输入、为什么。
				if err := a.ag.Commit(ctx, consume...); err != nil {
					return false, err
				}
				a.finishPendingInputs(consume, denied)
				a.h.publish(a.id, "turn_denied", map[string]any{"unconsumed": content, "inputs": consume, "reason": reason})
				a.processing = nil
				a.turnQueued = nil
				continue
			case RecordOnly:
				a.clearTurn()
				if err := a.ag.Core.Record(content, m); err != nil {
					return false, err
				}
				if err := a.ag.Commit(ctx, consume...); err != nil {
					return false, err
				}
				a.finishPendingInputs(consume, nil)
				a.processing = nil
				a.turnQueued = nil
				continue
			}
			content = nc
		}
		cancelled := a.cancelledInputs(consume)
		if turnCtx.Err() != nil {
			cancelled = consume
		}
		if len(cancelled) != 0 {
			a.clearTurn()
			if err := a.ag.Commit(ctx, cancelled...); err != nil {
				return false, err
			}
			a.finishPendingInputs(cancelled, context.Canceled)
			a.processing, a.turnQueued = nil, nil
			continue
		}
		a.turnInputs = consume // 守卫放行后才记：被拒的输入不开回合
		end, terr := a.turn(ctx, turnCtx, false, func(tctx context.Context) (session.EndReason, error) {
			return a.ag.SendContent(tctx, content, m, consume)
		})
		if terr == nil {
			terr = turnErr(end)
		}
		if terr != nil {
			// 失败后 actor 不退出、接着取下一批：本批输入必须随失败的提交消费掉，
			// 否则 drive 在回合开始的检查点之前就出错（如 Core.Input 失败）时，同一批会被反复取出、
			// 反复失败（自激循环）。已在 before_model 检查点消费过的重复登记无害。
			a.ag.Consume(consume...)
			if a.turnFailed(ctx, terr) {
				return true, terr
			}
		}
		a.processing = nil
		a.turnQueued = nil
		a.mu.Lock()
		a.claimed = nil // 已随回合检查点消费（或回合失败留在信箱，可以再取消）
		a.mu.Unlock()
	}
}

// flushQueued 处理回合中暂存的 Idle 命令（between 收下、回合内不能执行的），按到达顺序，在 actor 里同步执行。
// barrier（Wait）留到信箱处理完再回复。返回 stop=true 表示其中有命令要求 actor 退出。
func (a *actor) flushQueued(ctx context.Context) (bool, error) {
	a.mu.Lock()
	q := a.queued
	a.queued = nil
	a.mu.Unlock()
	// 回合最后一步之后才到的命令没经过 between，还在队列里：一并按到达顺序取出（不阻塞）。
	for more := true; more; {
		select {
		case c := <-a.in:
			q = append(q, c)
		default:
			more = false
		}
	}
	for i, c := range q {
		if c.Kind == "barrier" {
			a.barriers = append(a.barriers, c)
			continue
		}
		stop, err := a.idle(ctx, c)
		reply(c, err)
		if stop {
			a.mu.Lock() // 退出：剩下的命令放回暂存，exit 关闭时调用方按 ErrClosed 收到
			a.queued = append(q[i+1:len(q):len(q)], a.queued...)
			a.mu.Unlock()
			return true, err
		}
	}
	return false, nil
}

// replyBarriers 回复等待信箱处理完的 Wait。
func (a *actor) replyBarriers(err error) {
	for _, c := range a.barriers {
		reply(c, err)
	}
	a.barriers = nil
}

// mergeSkip 合并两个跳过集合（proc 与 turnQueued）。
func (a *actor) mergeSkip(maps ...map[string]bool) map[string]bool {
	var out map[string]bool
	for _, m := range maps {
		if len(m) == 0 {
			continue
		}
		if out == nil {
			out = make(map[string]bool, len(m))
		}
		for k := range m {
			out[k] = true
		}
	}
	return out
}

// itemIDs 取 inbox 项 id 列表。
func itemIDs(items []store.InboxItem) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ItemID
	}
	return ids
}

// inboxSet 把 inbox 项 id 集合化（回合中插入时跳过本回合正在消费的项）。
func inboxSet(ids []string) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// turn 跑一个回合：可取消的 ctx、turn span、after_turn、回合中排队的 Idle 命令在回合后处理。
// turn 跑一轮（含 Turn 中间件链）。resumed 表示这一轮是否是恢复后续跑。
func (a *actor) turn(ctx, tctx context.Context, resumed bool, f func(context.Context) (session.EndReason, error)) (end session.EndReason, err error) {
	a.steered = nil
	a.midInserted = nil
	a.turnOpen = false // 上一轮（如 restart 重跑失败）留下的标记不带进这一轮
	a.failErr = nil    // 新的一轮：上一轮的失败不再交给 Wait
	a.mu.Lock()
	a.inTurn, a.ending = true, false
	select {
	case <-a.stop:
		a.cancel()
	default:
	}
	a.mu.Unlock()
	a.bindInputs(a.turnInputs)
	defer func() {
		a.finishInputs(end, err)
		a.turnInputs = nil
		a.clearTurn()
	}()
	release, err := a.acquireSlot(tctx)
	if err != nil {
		if tctx.Err() != nil && ctx.Err() == nil {
			// 排队时被取消：这一轮不跑，按取消处理（回合已开、需求已发出的交给 drive 收尾）。
			return f(tctx)
		}
		return session.EndReason{}, err
	}
	defer release()
	// trace 事件落库（08 8.7 explain）：回合结束统一写，不参与恢复；用独立 ctx 避免被取消。
	defer func() {
		for _, ev := range a.ag.TakeTraceEvents() {
			_ = a.h.DB.RecordTrace(context.Background(), ev)
		}
	}()
	sp := a.ag.StartSpan("turn", "", "")
	a.ag.TurnSpanID = sp.ID()
	defer func() { a.ag.TurnSpanID = "" }()
	// turn / inputs 供 protocol 2 的 turn.started：回合号与吃进的输入的 client_id。
	a.h.publish(a.id, "turn_start", map[string]any{"turn": a.ag.Core.TurnNumber(), "inputs": slices.Clone(a.turnInputs)})
	a.turnOpen = true
	end, err = a.turnWithMiddleware(tctx, resumed, f)
	if err != nil {
		sp.Set("error", err.Error()).End("error")
		return end, err
	}
	sp.Set("end", end.String()).End(end.String())
	a.handBack(ctx)
	if end.Kind == session.EndCancelled {
		a.h.publish(a.id, "turn.interrupted", nil)
	}
	if a.h.Hooks.AfterTurn != nil {
		a.h.Hooks.AfterTurn(a.id, end)
	}
	a.publishTurnEnd(end)
	if err := a.ag.Commit(ctx); err != nil { // span 与 after_turn 的修改落库（中间件改写的 last_end 也在这里落库）
		return end, err
	}
	// 回合用量事件（docs/89 §11.2）：内核不记账，提交之后发 usage（读得到本回合条目），产品订阅后记账、超限调 cancel。
	// 同一回合只发一次。
	turn := a.ag.Core.TurnNumber()
	if turn != a.usageTurn {
		a.usageTurn = turn
		if u := a.turnUsage(0); u.Total() > 0 {
			a.h.publish(a.id, EventUsage, u)
		}
	}
	// 外发与检查点同事务（08 9.6）：提交成功后再派发；派发在后台进行、失败不影响回合结果，
	// 未标记的外发行会在下次派发时重试。
	a.h.kickFlush()
	return end, nil
}

// turnDone 回合走到结束、提交 run_state = idle 之前调用（agent.OnTurnDone）：标记回合在收尾。
// 空闲事件随这次提交发出，但 inTurn 要等 turn 返回（Turn 中间件的收尾、handBack、after_turn、提交）才清：
// 原先需空闲的命令只看 inTurn，客户端看到 state_changed idle 后立刻 set_workdir / rewind / compact / delete，
// 偶发被 not_idle 拒绝（docs/89 §12.3 第 4 条，appapi TestSetWorkdir 偶发）。之后本回合不再调 between，
// 这时投进来的命令留在 a.in，turn 返回后由 flushQueued 按到达顺序执行，排在收尾之后。
func (a *actor) turnDone() {
	a.mu.Lock()
	a.ending = true
	a.mu.Unlock()
}

// turnErr 把「回合以失败收尾」（drive 正常返回、EndReason 是 Failed）转成错误，供所属树策略处理。
func turnErr(end session.EndReason) error {
	if end.Kind != session.EndFailed {
		return nil
	}
	// 码与说明分开存（N-5），错误文本里两者都带上，与 modelhub.Failure.Error() 同一格式。
	msg := end.Message
	switch {
	case msg == "":
		msg = end.String()
	case end.Code != "":
		msg = end.Code + ": " + msg
	}
	return fmt.Errorf("回合失败：%s", msg)
}

// publishTurnEnd 发 turn_end（protocol 2 的结构化 turn.ended，G7）：turn / end_kind / code / message。
// 回合只发一次：发过后 turnOpen 清零，turnFailed 不再补发。
func (a *actor) publishTurnEnd(end session.EndReason) {
	a.turnOpen = false
	a.h.publish(a.id, "turn_end", map[string]any{"reason": end.String(), "turn": a.lastTurn(),
		"end_kind": int(end.Kind), "code": end.Code, "message": end.Message})
}

// turnFailed 处理一轮运行的失败（02 2.2 的所属树策略）。返回 true 表示 actor 应退出，
// 会话句柄的 Wait 会得到这个错误；false 表示已按策略重跑/降级，actor 继续服务。
// turnWithMiddleware 跑一轮的中间件链（04 4.3 Turn 点位）：f 是链的最内层 kernel。
//
// **不跨挂起**：一轮等工具、等人、预算挂起或进程重启后，恢复时这条链会重新构造并跑一次，
// 那时 Resumed=true。中间件不能把状态放在闭包或调用栈里等它「回来」，
// 跨段状态要写进会话或组件集合。
//
// resumed 由调用方**显式传入**（2026-11-12 D2）：原先读 a.ag.Pending()，而它依赖
// 「TurnReq 在 f 执行之前构造」这个隐式时序——因为 Recover() 会清掉 resumed.need，
// 一旦将来有人把构造挪到 kernel 里、或 f 提前执行，Resumed 就会失真。
// 显式传参让这个语义不再依赖调用顺序。
func (a *actor) turnWithMiddleware(ctx context.Context, resumed bool, f func(context.Context) (session.EndReason, error)) (session.EndReason, error) {
	if a.h.TurnChain == nil {
		return f(ctx)
	}
	// kernel：真正跑这一轮。结果填进 Resp.End 交给中间件（可改写）。
	// 内核给的结束原因已由 drive 记成 last_end；中间件改写了（或没调内核）就在下面覆盖一次。
	var (
		ran       bool
		kernelEnd session.EndReason
	)
	kernel := func(ctx context.Context, req component.TurnReq) (component.TurnResp, error) {
		ran = true
		end, err := f(ctx)
		if err != nil {
			return component.TurnResp{}, err
		}
		kernelEnd = end
		raw, merr := json.Marshal(end)
		if merr != nil {
			return component.TurnResp{}, merr
		}
		return component.TurnResp{End: raw}, nil
	}
	req := component.TurnReq{SessionID: a.id, Turn: a.ag.Core.TurnNumber(),
		Resumed: resumed, Inputs: slices.Clone(a.turnInputs)}
	resp, err := a.h.TurnChain(kernel)(ctx, req)
	if err != nil {
		return session.EndReason{}, err
	}
	var end session.EndReason
	if len(resp.End) > 0 {
		if uerr := json.Unmarshal(resp.End, &end); uerr != nil {
			return end, fmt.Errorf("host: Turn 中间件返回的 End 不合法：%w", uerr)
		}
	}
	// Kind 为 0 不是合法的结束种类（中间件没给 End），不覆盖内核记下的 last_end。
	if end.Kind != 0 && (!ran || end != kernelEnd) {
		a.ag.SetLastEnd(a.lastTurn(), end)
	}
	return end, nil
}

func (a *actor) turnFailed(ctx context.Context, err error) bool {
	a.h.publish(a.id, "turn.failed", map[string]any{"error": err.Error()})
	// 回合已开、还没发 turn_end：drive 直接返回了 error，回合没有正常收尾。记 last_end（码与说明分开），
	// 提交后补发 turn_end——否则客户端只看到 state_changed: idle，没有任何原因（客户端改进 M2 / C-1）。
	// 已经发过 turn_end 的（turnErr 转来的 Failed、turn_end 之后的提交失败）不重复记、不重复发。
	open := a.turnOpen
	end := agent.ErrorReason(err, agent.CodeTurnFailed)
	// 失败的一轮不留在等待态：先收尾成 Idle（未完成的工具按 Abort 语义处理）。
	if a.ag.Core.Status() != session.StatusIdle {
		_, _ = a.ag.Core.Abort(end)
	}
	if open {
		a.ag.SetLastEnd(a.lastTurn(), end)
	}
	cerr := a.ag.CommitRun(ctx, "idle")
	if open {
		a.publishTurnEnd(end) // 提交之后发：收到 turn.ended 再读快照，last_end 已经在库里
	}
	if cerr != nil {
		a.exitErr = cerr
		return true
	}
	if errors.Is(err, store.ErrConflict) || errors.Is(err, store.ErrLeaseLost) {
		a.exitErr = err // 别的写者已推进或接管：本 actor 不能再写，照旧退出
		return true
	}
	// actor 留着，下一条输入照常开回合（2026-11-21）：失败原因已经由上面的 last_end / turn_end 报出；
	// 错误另记在 failErr，交给之后的 Wait。不会自激：失败的一轮已收尾成 Idle 并提交，本轮输入已消费（drainInbox）。
	a.failErr = err
	return false
}

// between 需求边界（回合内）：取出回合中到达的命令，插话 / 改向 / Idle 类配置在这里交给内核。
func (a *actor) between(need *session.Need) (*session.Need, error) {
	// 运行中到达的信封（13 13.3）：notice 进状态更新、wake 在下一次调模型前插入。
	// 投递方只把信封写进 inbox，投递命令可能因 actor 正忙没进队列，这里在步边界兜底。
	// 只在调模型前插入：NeedTools 时本步调用的结果还没写，插进去会拆开调用与结果（R14）。
	if need.Kind == session.NeedModel {
		// 只在有新信时读信箱，读一次给 notice 与插入共用（审查 P1-36）。
		if a.mailDirty.Swap(false) {
			if items, err := a.h.DB.Inbox(context.Background(), a.id); err == nil && len(items) > 0 {
				if _, err := a.applyNotices(context.Background(), items); err != nil {
					return need, err
				}
				if err := a.insertFrom(context.Background(), items); err != nil {
					return need, err
				}
			}
		}
	}
	for {
		var c Command
		select {
		case c = <-a.in:
		default:
			return need, nil
		}
		switch c.Kind {
		case Steer:
			if c.ItemID != "" && a.steered[c.ItemID] {
				reply(c, nil)
				continue
			}
			n, err := a.ag.Core.Steer(steerContent(c), meta(c), steerMode(c.Mode))
			reply(c, err)
			if err == nil && c.ItemID != "" {
				if a.steered == nil {
					a.steered = map[string]bool{}
				}
				a.steered[c.ItemID] = true
			}
			if err == nil && n != nil {
				need = n // WaitingTools 改向：未执行调用补 Redirected，直接进入下一步
			}
		case Deliver:
			// 信封已落 inbox：在下一次调模型前插入（09 9.6）；已到 Done 边界则留给下一回合。
			if need.Kind != session.NeedDone {
				reply(c, a.insertInput(context.Background()))
			} else {
				reply(c, nil)
			}
		case Send, Note:
			// 运行中到达的用户消息：在下一次调模型前插入当前回合（09 9.4）。
			// 已到 Done 边界时留给下一回合，inbox 不动。排队的 Send（M12 协议T20）不插入，等回合结束。
			if need.Kind != session.NeedDone && !c.Queue {
				reply(c, a.insertInput(context.Background()))
			}
		case SetConfig: // 内核暂存到下一个步边界，随下次 checkpoint 落库
			_, err := a.ag.Core.SetConfig(session.ConfigPatch{MaxSteps: c.MaxSteps, Model: c.Model, Reasoning: c.Reasoning})
			reply(c, err)
		case SetExt: // 只改头部 Ext，随下次 checkpoint 落库；不必等回合结束
			if err := extCAS(a.ag.Core, c); err != nil {
				reply(c, err)
			} else {
				reply(c, a.ag.Core.SetExt(c.Key, c.Value))
			}
		case SetWorkdir: // 回合中不能换目录（Mortise docs/89 §3.3）：直接拒绝，不排到回合后
			reply(c, session.ErrNotIdle)
		default:
			// Idle 类命令：本回合结束后由 drainInbox 的 flushQueued 按到达顺序同步执行（P1-15）
			a.mu.Lock()
			a.queued = append(a.queued, c)
			a.mu.Unlock()
		}
	}
}

// wireConfirm 把 toolhub 的人工确认接到 human: 地址（11 11.2 D3）：
// 内核签发 corr、登记待回复、发布 human.asked；回答可以是 envelope 回信（corr），
// 也可以是既有的 Confirm 命令（call_id），两条路都落到同一个等待通道。
//
// 等待者的生命周期（C4/C5）：ask 的 ctx 结束（回合取消、截止）或 actor 退出时立即返回；
// 返回时（任何路径）按身份删掉自己登记的等待者，并作废这次签发的 corr——之后到达的
// 迟到回信核对不过，不会被当成普通消息开新回合。
func (a *actor) wireConfirm() {
	a.ag.Hub.SetAwait(a.ag.AwaitFunc(func(ctx context.Context, cx *toolhub.Cx, reason string, deadline time.Time) bool {
		//登记成 approval交互（protocol2，interaction.go）：corr-only降级时仍可用信封回信，
		//两种登记都失败时 corr为空，只发 call_id，Confirm命令照常。
		// 等待通道在 openInteraction 里**落库之前**挂上（register 回调），否则回答可能落在
		// 「已落库但还没人等」的窗口里被误判成遗留交互而作废（D6）。
		w := make(chan bool, 1)
		iid, corr, registered := a.openInteraction("approval", cx.Tool.Spec.Name+" 需要确认", map[string]any{
			"tool": cx.Tool.Spec.Name, "call_id": cx.CallID, "args": jsonArgs(cx.Args), "reason": reason, "detail": cx.ConfirmDetail}, deadline, func(corr string) {
			a.h.humanMu.Lock()
			if a.h.humanWait == nil {
				a.h.humanWait = map[string]chan bool{}
			}
			a.h.humanWait[corr] = w
			a.h.humanMu.Unlock()
		})
		a.mu.Lock()
		a.waiters[cx.CallID] = w
		a.mu.Unlock()
		if !registered {
			//两种登记都失败：原始 corr只用于清掉 register挂上的等待者，不能发布。
			// corr-only降级成功则保留等待者，信封回信仍可批准/拒绝。
			a.h.humanMu.Lock()
			delete(a.h.humanWait, corr)
			a.h.humanMu.Unlock()
			corr = ""
		}
		outcome := OutcomeVoided
		defer func() {
			a.mu.Lock()
			if a.waiters[cx.CallID] == w { // 按身份删：恢复后同一调用重问时登记的是新的等待者
				delete(a.waiters, cx.CallID)
			}
			a.mu.Unlock()
			if corr != "" {
				a.h.humanMu.Lock()
				delete(a.h.humanWait, corr)
				a.h.humanMu.Unlock()
			}
			// 结束交互（已被 Respond 结束的不变）；没登记成交互时只作废 corr。
			a.closeInteraction(iid, corr, outcome)
		}()
		a.h.publish(a.id, "human_requested", map[string]any{"call_id": cx.CallID, "tool": cx.Tool.Spec.Name,
			"reason": reason, "args": string(cx.Args), "corr": corr, "deadline": deadline.UnixMilli(), "interaction": iid})
		a.h.recordTrace(a.ag.TraceID(), a.id, "envelope", "session:"+a.id+" -> human（确认 "+cx.Tool.Spec.Name+"）")
		select {
		case ok := <-w:
			outcome = OutcomeDenied
			if ok {
				outcome = OutcomeApproved
			}
			return ok
		case <-ctx.Done():
			if ok, answered := a.h.abandonHuman(corr, w); answered {
				outcome = OutcomeDenied
				if ok {
					outcome = OutcomeApproved
				}
				return ok
			}
			outcome = waitOutcome(deadline)
			return false
		case <-a.exit:
			if ok, answered := a.h.abandonHuman(corr, w); answered {
				outcome = OutcomeDenied
				if ok {
					outcome = OutcomeApproved
				}
				return ok
			}
			return false
		}
	}))
}

func text(s string) session.Content { return session.Content{session.NewTextPart(s)} }

// steerContent 插话内容：带部件时用部件，否则用文本。
func steerContent(c Command) session.Content {
	if len(c.Content) > 0 {
		return c.Content
	}
	return text(c.Text)
}

func meta(c Command) map[string]any {
	src := c.Source
	if src == "" {
		src = "user"
	}
	m := map[string]any{session.MetaSource: src}
	if c.Kind == Steer && c.ItemID != "" {
		m[session.MetaClientIDs] = []string{c.ItemID}
	}
	if c.Trust != "" {
		m[session.MetaTrust] = c.Trust
	}
	return m
}

func steerMode(m session.SteerMode) session.SteerMode {
	if m == "" {
		return session.SteerAppend
	}
	return m
}

// acquireSlot 取一个并发推理许可（Host.Limit 控制）；超出上限时排队等待，不报错（02 2.4）。
func (a *actor) acquireSlot(ctx context.Context) (func(), error) {
	h := a.h
	if h.Limit <= 0 {
		return func() {}, nil
	}
	h.mu.Lock()
	if h.sem == nil { // 首次使用时按 Limit 建，之后不换：换池会让新旧两池的持有者加起来超过上限（审查 P2）
		h.sem = make(chan struct{}, h.Limit)
	}
	sem := h.sem
	h.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-a.exit:
		return nil, ErrClosed
	}
}

// insertInput 把 inbox 里待处理的用户消息插入当前回合：note 拼在 input 前，下一次调模型前生效
// （session 的暂存插话机制）；只有 note 时留到下一个输入（与 drainInbox 一致）。
// 守卫拒绝或内核不需要插话时保持 inbox 不动，交给回合结束后的正常路径处理。
func (a *actor) insertInput(ctx context.Context) error {
	items, err := a.h.DB.Inbox(ctx, a.id)
	if err != nil {
		return err
	}
	return a.insertFrom(ctx, items)
}

// insertFrom 同 insertInput，用调用方已读到的信箱项（步边界读一次，不再重读）。
// 已被 applyNotices 消费的 notice 不是 input，collectInboxBatch 不会取它们。
func (a *actor) insertFrom(ctx context.Context, items []store.InboxItem) error {
	batch := collectInboxBatch(items, a.mergeSkip(a.processing, a.turnQueued, a.midInserted))
	if batch == nil {
		return nil
	}
	content, env, untrusted := renderBatch(batch)
	var ids []string
	for _, it := range batch {
		ids = append(ids, it.ItemID)
	}
	// 守卫仍要过：拒绝时不插入，留给回合后的正常处理（那里会发布 turn_denied 并消费）。
	if hk := a.h.Hooks.BeforeTurn; hk != nil {
		nc, d, err := hk(a.id, content, untrusted)
		if err != nil || d != Allow {
			return nil
		}
		content = nc
	}
	if len(a.cancelledInputs(ids)) != 0 {
		return nil
	}
	m := envelopeMeta(env, untrusted)
	applyBatchSource(m, env, batch)
	m[session.MetaClientIDs] = ids
	// 不可信输入只升不降。
	if untrusted {
		a.ag.Ctx.SetUntrusted(true)
		o := a.ag.CurrentTurnOrigin()
		o.Untrusted = true
		a.ag.SetTurnOrigin(o)
	}
	// 插入的信封来自人时，触发者也跟着更新（08 8.3：一轮只合并同一主体，这里是防御性对齐）。
	if env.From.Kind == mail.AddrHuman && env.From.ID != "" {
		a.ag.Ctx.SetTrigger(env.From.ID)
	}
	if err := a.ag.Core.MidInput(content, m); err != nil {
		if errors.Is(err, session.ErrNotWaiting) {
			return nil // 回合刚好结束：inbox 留给下一回合
		}
		if errors.Is(err, session.ErrToolsOpen) {
			return nil // 本步工具结果未到齐：留在 inbox，下一个调模型前的边界再插
		}
		return err
	}
	a.ag.Consume(ids...)
	a.bindInputs(ids)
	if a.midInserted == nil {
		a.midInserted = make(map[string]bool, len(ids))
	}
	for _, id := range ids {
		a.midInserted[id] = true
	}
	return nil
}

// handBack 把回合结束时没进模型的插话写回信箱（审查 P1-19：原先取消、中断、失败时直接丢掉）。
// 写成补报（note）：拼在下一条输入前、不单独开回合——模型持续失败时不会因回投而反复重跑；
// 同时发 turn.unconsumed 事件，界面可以把文本放回输入框。
func (a *actor) handBack(ctx context.Context) {
	for _, pi := range a.ag.TakeUnconsumed() {
		body, _ := json.Marshal(pi.Content)
		trust := "trusted"
		if v, _ := pi.Meta[session.MetaTrust].(string); v == "untrusted" {
			trust = v
		}
		if _, err := a.h.DB.Admit(context.WithoutCancel(ctx), a.id, store.InboxItem{ItemID: NewItemID(),
			Kind: store.InboxNote, Input: string(body), Trust: trust}); err != nil {
			continue
		}
		a.mailDirty.Store(true)
		a.h.publish(a.id, "turn.unconsumed", map[string]any{"content": pi.Content})
	}
}

// checkCursor 核对会话当前事件游标（protocol 2 if_cursor）：want 为空不核对。在 actor 里读，
// 本会话只有持租约的这个 actor 在写，读到的就是执行这条命令时的游标。
func (a *actor) checkCursor(ctx context.Context, want *int64) error {
	if want == nil {
		return nil
	}
	l, err := LoadHead(ctx, a.h.DB, a.id)
	if err != nil {
		return err
	}
	if l.Cursor != *want {
		return fmt.Errorf("%w: 期望 %d，当前 %d", ErrStale, *want, l.Cursor)
	}
	return nil
}

// rewind 按命令回退日志（To，或 ToTurn 在 actor 里解析成的下标），返回是否真的截了。
// 会话按压缩边界开窗：回退点在窗口之前，或回退会截掉压缩条目而更早的压缩点不在窗口里时，内核以
// ErrBadRewind 拒绝；这时从 0 重读整份日志再回退，提交后按新的压缩点重新开窗。
// 按下标回退到窗口内的非回合起点也会白读一次全长才报错（产品只暴露 to_turn，不经过这里）。
func (a *actor) rewind(ctx context.Context, c *Command) (bool, error) {
	previous := a.ag.Core
	truncated, err := a.rewindHere(ctx, c)
	if !truncated && previous.Context().Base > 0 && errors.Is(err, session.ErrBadRewind) {
		if lerr := a.ag.LoadFull(ctx); lerr != nil {
			return false, lerr
		}
		truncated, err = a.rewindHere(ctx, c)
	}
	if !truncated || err != nil {
		a.ag.Core = previous
	}
	return truncated, err
}

// rewindHere 在当前窗口里解析回退点、回退并提交（窗口没变时就是整份日志）；返回是否真的截了。
func (a *actor) rewindHere(ctx context.Context, c *Command) (bool, error) {
	core := a.ag.Core
	if c.ToTurn > 0 { // protocol 2 rewind {to_turn}：在 actor 里按已提交日志解析，和执行是同一个状态
		to, err := turnStart(core, c.ToTurn)
		if err != nil {
			return false, err
		}
		c.To = to
	}
	if c.RewoundTo != nil {
		*c.RewoundTo = c.To
	}
	if c.To == core.Snapshot().Header.LogLen { // 目标回合已不存在：什么都不截（重发同一 to_turn 无害）
		return false, nil
	}
	candidate, err := core.IdleCandidate()
	if err != nil {
		return false, err
	}
	if err := candidate.Rewind(c.To); err != nil {
		return false, err
	}
	var voided int
	err = a.ag.CommitIdle(ctx, candidate, "", func(commitCtx context.Context, checkpoint store.Checkpoint) error {
		count, commitErr := a.commitRewind(commitCtx, checkpoint, core.Snapshot(), c.IfCursor)
		voided = count
		return commitErr
	})
	if err == nil {
		a.h.publish(a.id, EventRewound, map[string]any{"to": c.To, "corr_voided": voided})
	}
	return true, err
}

// turnStart 回合 turn 的起点下标（该回合首条 User 条目）：rewind {to_turn} 截到这里。
// 日志里没有 turn 及之后的回合时返回日志长度（不截）；turn 早于压缩点（起点不在已加载窗口里）返回 ErrBadRewind。
func turnStart(core *session.Core, turn uint32) (int, error) {
	s := core.Snapshot()
	for i, e := range s.Entries {
		if e.Turn < turn {
			continue
		}
		if i == 0 && s.Base > 0 {
			return 0, fmt.Errorf("%w: 回合 %d 早于压缩点 %d", session.ErrBadRewind, turn, s.Base)
		}
		if e.Item.Kind == session.KindUser && (i == 0 || s.Entries[i-1].Turn != e.Turn) {
			return s.Base + i, nil
		}
	}
	return s.Header.LogLen, nil
}

func extCAS(core *session.Core, c Command) error {
	if c.Key == ExtForkRequest {
		return fmt.Errorf("%w: %s", ErrNotAllowed, c.Key)
	}
	if !c.CAS {
		return nil
	}
	cur := core.Context().Ext[c.Key]
	a, err1 := canonJSON(cur)
	b, err2 := canonJSON(c.Expect)
	if err1 != nil || err2 != nil || a != b {
		return ErrExtMismatch
	}
	return nil
}

// canonJSON 规范化 JSON：经一次往返消掉 Go 类型差异（int / float64、struct / map），map 键排序。nil → "null"。
func canonJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var x any
	if err := json.Unmarshal(b, &x); err != nil {
		return "", err
	}
	b, err = json.Marshal(x)
	return string(b), err
}

func (a *actor) writeIdle(ctx context.Context, command Command) (bool, error) {
	candidate, err := a.ag.Core.IdleCandidate()
	if err != nil {
		return false, err
	}
	var commit func(context.Context, store.Checkpoint) error
	switch command.Kind {
	case Record:
		err = candidate.Record(text(command.Text), meta(command))
	case SetExt:
		if err = extCAS(candidate, command); err == nil {
			err = candidate.SetExt(command.Key, command.Value)
		}
	case SetConfig:
		_, err = candidate.SetConfig(session.ConfigPatch{MaxSteps: command.MaxSteps, Model: command.Model, Reasoning: command.Reasoning})
	case Compact:
		if err = a.checkCursor(ctx, command.IfCursor); err == nil {
			metadata := make(map[string]any, len(command.CompactMeta)+1)
			maps.Copy(metadata, command.CompactMeta)
			metadata[session.MetaSource] = "user"
			err = candidate.Compact(text(command.Text), command.Upto, metadata)
		}
	case SetWorkdir:
		err = a.prepareWorkdir(candidate, command.Text)
		commit = a.withSessionUpdate(func(ctx context.Context, view store.Store) error {
			metadata, ok := view.(store.SessionMetaStore)
			if !ok {
				return errors.New("host: 存储事务不支持修改工作目录")
			}
			return metadata.SetWorkdir(ctx, a.id, command.Text)
		})
	}
	if err != nil {
		return false, err
	}
	if err := a.ag.CommitIdle(ctx, candidate, "", commit); err != nil {
		return true, err
	}
	if command.Kind == SetWorkdir {
		a.ag.Ctx.SetWorkdir(command.Text)
	}
	if command.Committed != nil && (command.Kind == SetExt || command.Kind == SetConfig) {
		*command.Committed = true
	}
	return false, nil
}

func (a *actor) withSessionUpdate(update func(context.Context, store.Store) error) func(context.Context, store.Checkpoint) error {
	return func(ctx context.Context, checkpoint store.Checkpoint) error {
		database, ok := a.ag.Store.(transactionStore)
		if !ok {
			return errors.New("host: 存储不支持原子会话更新")
		}
		return database.Tx(ctx, func(view store.Store) error {
			if err := update(ctx, view); err != nil {
				return err
			}
			return view.Commit(ctx, checkpoint)
		})
	}
}

func (a *actor) prepareWorkdir(candidate *session.Core, dir string) error {
	if a.ag.SystemForWorkdir != nil {
		sys, err := a.ag.SystemForWorkdir(dir)
		if err != nil {
			return err
		}
		if _, err := candidate.SetConfig(session.ConfigPatch{System: &sys}); err != nil {
			return err
		}
	} else if a.ag.RefreshSystem != nil {
		return errors.New("host: 自定义系统提示需要 SystemForWorkdir 才能安全切换目录")
	}
	msg := "工作目录已改为 " + dir
	if dir == "" {
		msg = "工作目录已清除"
	}
	return candidate.Record(text(msg), map[string]any{session.MetaSource: "system"})
}

// lastTurn 最后一条条目所属的回合号（回合结束时就是刚结束的回合）。
func (a *actor) lastTurn() uint32 { return a.ag.LastTurn() }

// Package agent：驱动 session 状态机的最小主循环。
//
// 循环只做三件事：按 Need 调模型、执行工具、把事实交回内核；每次停顿一个 checkpoint 事务（persist.go）。
// 完整的会话宿主（actor、命令队列、钩子）在 M4 取代本包。
package agent

import (
	"context"
	"errors"
	"fmt"

	"time"

	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/inject"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/reqlog"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// Model 模型调用接口（modelhub.Session 实现；测试用假实现）。
type Model interface {
	Stream(ctx context.Context, req session.Request, onText func(string)) (session.AssistantItem, session.StopReason, error)
}

// RequestModel 可选：带 need id 的调用（modelhub.Session 实现），优先于 Stream。
type RequestModel interface {
	StreamRequest(ctx context.Context, requestID string, req session.Request,
		onText func(string), onReset func()) (session.AssistantItem, session.StopReason, error)
}

// Compactor 压缩决策（compact.Compactor 实现）：需要压缩时返回视图与条目 meta，否则 nil。
type Compactor interface {
	Plan(ctx context.Context, sessionID string, core *session.Core, force bool) (*reqlog.CompactionView, map[string]any, error)
}

var ErrHistoryTooLarge = errors.New("未压缩的历史超出上下文预算")

// Hooks 展示与审批回调（均可为 nil）。
type Hooks struct {
	OnReset      func() // 重试 / 降级前：已显示的增量作废
	OnText       func(delta string)
	OnToolCall   func(call session.ToolCall)
	OnToolResult func(call session.ToolCall, output string, isErr bool)
	OnConfirm    func(callID, tool, reason string) // 挂起式确认开始（HumanRequested）
	// OnStream 分段流式事件（protocol 2，见 stream.go）：带 entry_id、调用 id 与重试序号。与 OnText / OnReset 并存。
	OnStream func(StreamEvent)
}

// PersistStore agent 用到的存储能力：会话日志 + 工具确认决定。
type PersistStore interface {
	store.SessionStore
	store.ToolResultStore
}

// Agent 一个会话的运行体（非并发安全，单一调用方）。
type Agent struct {
	Core      *session.Core
	Model     Model
	Hooks     Hooks
	Store     PersistStore // nil = 不持久化
	SessionID string
	// InitHeader 在新建或按新定义分叉时初始化扩展，先于 CreateSession。恢复和普通分支不重新套用默认值。
	InitHeader func(*session.Core) error
	// Workdir Open 新建会话时记的工作目录（原样保存；空 = 没有工作目录）。
	Workdir string

	// Epoch 会话写租约纪元（02 2.2 fencing）：非零时每次 checkpoint 都带它，过期纪元的写入被存储拒绝。
	Epoch int64

	// Compactor 可空：每次模型调用前决定是否压缩（compact-basic 插件，最外层）。
	Compactor Compactor

	// ContextMW 可空：上下文组装中间件（04 4.3 Context 点位）。
	// 由装配层把 component 的链适配成这个接口注入；agent 包不 import component。
	ContextMW ContextMiddleware

	// ModelMW 可空：模型请求中间件（04 4.3 ModelCall 点位）。同上由装配层适配注入。
	ModelMW ModelCallMiddleware

	// Now 时钟（测试注入）；nil = time.Now。
	Now func() time.Time

	// Hub 工具管理器（必需：调用栈、并行、幂等、确认、存工件）；Toolset 为会话工具视图（可空）。
	Hub     *toolhub.Hub
	Toolset *toolhub.Toolset

	// Ctx 本次调用的上下文（框架设计 04 §4.4）：租户、会话身份、使用配置、trace。
	// 会话构造时建好，Open 时由会话行填全；工具与层从 toolhub.Cx.Ctx 读到它。
	Ctx *callctx.Ctx

	// Cfg 会话配置（经 sessioncfg.Resolver 取得，可空 = 无配置会话）；CfgRef 是 Resolver 给的配置引用，
	// 新会话原样存成会话行 config_ref。新会话没给 use_config 时，Cfg.Use 原样存进去（内核不算配置链）。
	Cfg    *sessioncfg.Config
	CfgRef string

	// RefreshSystem 可空：按 Ctx 当前的工作目录重算系统块（新建会话与 set_workdir 时调用，docs/89 §3.3）。
	RefreshSystem    func() ([]session.SystemBlock, error)
	SystemForWorkdir func(string) ([]session.SystemBlock, error)

	// Statuses 状态提交登记（框架设计 12.5）：每次调模型前收集，按 key 只发变化的片段。
	Statuses []inject.Reg

	// TurnSpanID 宿主设置的当前 turn span（step span 的父）。
	TurnSpanID string

	// Between 可空：每个需求执行前调用（会话宿主在这里应用回合中途的命令），返回替换后的需求。
	Between func(need *session.Need) (*session.Need, error)

	// OnTurnDone 可空：回合走到 Done、提交回合结束检查点（run_state = idle）**之前**调用。
	// 之后本回合不会再调 Between；会话宿主据此在空闲事件发出之前就按空闲受理命令（docs/89 §12.3 第 4 条）。
	OnTurnDone func()

	// unconsumed 回合结束时内核交还的暂存插话（DoneNeed.Unconsumed），宿主用 TakeUnconsumed 取走后回投。
	unconsumed []session.PendingInput

	// 内部状态按归属分组（审查 P1-59，见 state.go）：各自带锁的给 host / 工具 goroutine 共用，其余 actor 独占。
	trace   traceState
	snap    snapState
	tools   toolSpans
	buf     commitBuf
	resumed recovery
	step    *span // 当前 step span（attempt / compact 的父）
	// compactSpan 刚落成的 compact span id，压缩后第一次 attempt 用它关联（之后清空）。
	compactSpan string

	// crashAt 故障注入（测试）：在指定 checkpoint 点提交后返回 errCrash，模拟进程被杀。
	crashAt string
}

var errCrash = errors.New("agent: 注入的崩溃")

// Send 开启一个回合并跑到结束。
func (a *Agent) Send(ctx context.Context, text string) (session.EndReason, error) {
	need, err := a.Core.Input(session.Content{session.NewTextPart(text)}, map[string]any{session.MetaSource: "user"})
	if err != nil {
		return session.EndReason{}, err
	}
	return a.drive(ctx, need)
}

func (a *Agent) drive(ctx context.Context, need *session.Need) (session.EndReason, error) {
	for {
		var err error
		// 需求边界：应用回合进行中投递的命令（插话 / 改向 / 配置 / 压缩），可能替换当前需求。
		if a.Between != nil && need.Kind != session.NeedDone {
			if need, err = a.Between(need); err != nil {
				return session.EndReason{}, err
			}
		}
		switch need.Kind {
		case session.NeedDone:
			a.unconsumed = append(a.unconsumed, need.Done.Unconsumed...)
			a.endStep("ok")
			// 结束原因与 run_state=idle 落进同一事务（客户端改进 M2）：晚到的订阅、刷新都能补回。
			a.SetLastEnd(a.LastTurn(), need.Done.Reason)
			if a.OnTurnDone != nil { // 提交即发 run_state = idle 事件：先让宿主按空闲受理命令
				a.OnTurnDone()
			}
			if err := a.point(ctx, "turn_end", "idle", nil); err != nil {
				return session.EndReason{}, err
			}
			return need.Done.Reason, nil

		case session.NeedModel:
			if ctx.Err() != nil { // 已取消（如排队等并发槽位时）：不再调模型，按取消结束回合
				need, err = a.Core.Cancel()
				break
			}
			a.endStep("ok")
			a.beginStep(need.Model.Step)
			need, err = a.callModel(ctx, need)

		case session.NeedTools:
			if err := a.point(ctx, "before_tool", "running", nil); err != nil { // S5
				return session.EndReason{}, err
			}
			if ctx.Err() != nil {
				need, err = a.Core.Cancel()
				break
			}
			if a.Hub == nil {
				return session.EndReason{}, errors.New("agent: 未配置工具管理器（Hub）")
			}
			need, err = a.runToolsHub(ctx, need.Tools)

		default:
			return session.EndReason{}, fmt.Errorf("未知需求种类 %d", need.Kind)
		}
		if err != nil {
			a.endStep("error")
			return session.EndReason{}, err
		}
	}
}

// beginStep / endStep：一个 step = 一次模型调用 + 它产生的工具调用（M4.7）。
func (a *Agent) beginStep(n uint32) {
	a.step = a.startSpan("step", "", a.TurnSpanID).Set("step", n)
	a.tools.setStep(a.step.s.ID, a.step.s.Turn)
}

func (a *Agent) endStep(status string) {
	if a.step == nil {
		return
	}
	a.step.End(status)
	a.step = nil
}

func (a *Agent) curStep() string { return a.tools.step() }

// point 在一个 checkpoint 点提交；命中故障注入点时提交后返回 errCrash。
func (a *Agent) point(ctx context.Context, name, run string, rec *reqlog.Record) error {
	if err := a.checkpoint(ctx, run, rec); err != nil {
		return err
	}
	if a.crashAt == name {
		return errCrash
	}
	return nil
}

func (a *Agent) callModel(ctx context.Context, need *session.Need) (*session.Need, error) {
	retried := a.resumed.record != nil && a.resumed.record.Recompressed
	ctx = a.requestContext(ctx, need.Model, retried)
	prepared, err := a.prepareRequest(ctx, false)
	if err != nil {
		if ctx.Err() != nil {
			return a.Core.ModelInterrupted(need.Model.RequestID, need.ID, session.AssistantItem{}, session.CancelledReason())
		}
		return a.Core.ModelFailed(need.Model.RequestID, need.ID, ErrorReason(err, ""))
	}
	return a.sendModel(ctx, need, prepared, retried, a.newStepStream(need, retried))
}

func (a *Agent) planCompaction(ctx context.Context, force bool) (*reqlog.CompactionView, error) {
	if a.Compactor != nil {
		sp := a.startSpan("compact", "", a.curStep()).Set("force", force)
		view, meta, err := a.Compactor.Plan(ctx, a.SessionID, a.Core, force)
		switch {
		case err != nil:
			sp.Set("error", err.Error()).End("error")
			if errors.Is(err, ErrHistoryTooLarge) {
				return nil, err
			}
		case view == nil:
			sp.End("skip")
		default:
			if err := a.Core.Compact(view.Summary, view.Upto, meta); err != nil {
				sp.Set("error", err.Error()).End("error")
				break
			}
			for k, v := range meta {
				sp.Set(k, v)
			}
			sp.Set("upto", view.Upto).End("ok")
			a.compactSpan = sp.s.ID // 压缩后第一次 attempt 记 after_compact 指回它（docs/76 C3c 压缩成本）
			return view, nil
		}
	}
	return nil, nil
}

func (a *Agent) sendModel(ctx context.Context, need *session.Need, prepared *preparedRequest, retried bool, stream *stepStream) (*session.Need, error) {
	sp := a.startSpan("attempt", prepared.base.Model, a.curStep()).Set("request_id", need.Model.RequestID).
		Set("turn", need.Model.Turn).Set("step", need.Model.Step).Set("recompressed", retried)
	if prepared.view != nil && a.compactSpan != "" {
		// 压缩成本（docs/76 C3c）：本次是压缩后的第一次调用，它的 input / cache_read / cache_write 就是压缩的缓存代价；
		// 厂商与模型看本 span 的 name（req.Model），compact span 记 tokens_before / tokens_after。
		sp.Set("after_compact", a.compactSpan)
		a.compactSpan = ""
	}
	first := time.Time{}
	onText := func(d string) {
		if first.IsZero() {
			first = a.clock()
		}
		if a.Hooks.OnText != nil {
			a.Hooks.OnText(d)
		}
		stream.text(d)
	}
	onReset := func() {
		if a.Hooks.OnReset != nil {
			a.Hooks.OnReset()
		}
		stream.reset()
	}
	var (
		reply                       session.AssistantItem
		stop                        session.StopReason
		err, checkpointErr, invalid error
		attemptHash                 string
	)
	// 内核的模型调用（三种 Model 实现的分支）。ModelCall 中间件链的最内层。
	kernel := func(ctx context.Context, r *session.Request) (session.AssistantItem, session.StopReason, error) {
		if checkpointErr != nil || invalid != nil {
			return session.AssistantItem{}, session.StopReason{}, errors.Join(checkpointErr, invalid)
		}
		if r == nil {
			invalid = fmt.Errorf("%w: 缺少请求", reqlog.ErrShape)
			return session.AssistantItem{}, session.StopReason{}, invalid
		}
		record, validationErr := reqlog.BuildRendered(need.Model.RequestID, a.Core.Context(), prepared.view, prepared.original, prepared.base, *r)
		if validationErr != nil {
			invalid = validationErr
			return session.AssistantItem{}, session.StopReason{}, invalid
		}
		if prepared.expectedHash != "" && record.FinalHash != prepared.expectedHash {
			invalid = fmt.Errorf("%w: 恢复时中间件产生不同的请求", reqlog.ErrMismatch)
			return session.AssistantItem{}, session.StopReason{}, invalid
		}
		attemptHash = record.FinalHash
		if attemptHash == prepared.rejectedHash {
			invalid = &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "压缩后请求与已超限的请求相同"}
			return session.AssistantItem{}, session.StopReason{}, invalid
		}
		if budget, ok := a.Compactor.(requestBudget); ok {
			if invalid = budget.CheckRequestBudget(*r, record.Composition); invalid != nil {
				return session.AssistantItem{}, session.StopReason{}, invalid
			}
		}
		record.Recompressed = retried
		if checkpointErr = a.point(ctx, "before_model", "running", record); checkpointErr != nil {
			return session.AssistantItem{}, session.StopReason{}, checkpointErr
		}
		sp.s.Name = r.Model
		sp.Set("shell_hash", record.FinalHash)
		if sm, ok := a.Model.(SinkModel); ok { // modelhub：推理增量与工具调用片段也送出
			return sm.StreamSink(ctx, need.Model.RequestID, *r, modelhub.Sink{Text: onText,
				Reasoning: func(d string) {
					if first.IsZero() {
						first = a.clock()
					}
					stream.reasoning(d)
				},
				Tool: stream.tool, Reset: onReset, Retry: stream.retrying})
		}
		if rm, ok := a.Model.(RequestModel); ok { // 带 need id（R3）与 Reset
			return rm.StreamRequest(ctx, need.Model.RequestID, *r, onText, onReset)
		}
		return a.Model.Stream(ctx, *r, onText)
	}
	if a.ModelMW != nil {
		var working session.Request
		working, err = cloneRequest(prepared.base)
		if err == nil {
			reply, stop, err = a.ModelMW.Call(ctx, &working, kernel)
		}
	} else {
		reply, stop, err = kernel(ctx, &prepared.final)
	}
	if checkpointErr != nil {
		return nil, checkpointErr
	}
	if invalid != nil {
		err = invalid
	}
	stream.assign(&reply) // 预分配的调用 id 写回回复：tool 事件的 call_id 与条目、工具结果一致
	if !first.IsZero() {
		sp.Set("ttft_ms", first.Sub(sp.s.Start).Milliseconds())
	}
	sp.Set("input", reply.Usage.Input).Set("output", reply.Usage.Output).
		Set("cache_read", reply.Usage.CacheRead).Set("cache_write", reply.Usage.CacheWrite).Set("usage_source", reply.Usage.Source).Set("stop", stop.V)
	status := "ok"
	if err != nil {
		status = "error"
		sp.Set("error", err.Error())
	}
	sp.End(status)
	// 上下文超限：强制压缩一次后重发（DSH maxOverflowRetries=1）。
	if err != nil && ctx.Err() == nil && !retried && prepared.view == nil && a.Compactor != nil && modelhub.IsCode(err, modelhub.CodeContextOverflow) {
		ctx = a.requestContext(ctx, need.Model, true)
		if retry, buildErr := a.prepareRequest(ctx, true); buildErr != nil {
			err = buildErr
		} else if retry != nil {
			retry.rejectedHash = attemptHash
			onReset()
			return a.sendModel(ctx, need, retry, true, stream)
		}
	}
	stream.end()
	id, nid := need.Model.RequestID, need.ID
	switch {
	case err == nil:
		n, e := a.Core.ModelDone(id, nid, reply, stop)
		return n, e
	case ctx.Err() != nil:
		n, e := a.Core.ModelInterrupted(id, nid, reply, session.CancelledReason())
		return n, e
	default:
		// N-5：码与人话分开（原先 FailedReason(err.Error()) 把「CODE: 说明」整串塞进 Code）。
		n, e := a.Core.ModelFailed(id, nid, ErrorReason(err, ""))
		return n, e
	}
}

// History 返回会话可见消息（用于恢复后回显）。
func History(c *session.Core) []session.Message {
	req, err := session.BuildRequest(c.Context())
	if err != nil {
		return nil
	}
	return req.Messages
}

// CommittedHistory 最近一次提交时的对话消息（actor 之外读历史用，见 Committed）。
func (a *Agent) CommittedHistory() []session.Message {
	s := a.Committed()
	if s.Header.Config == nil {
		return nil
	}
	req, err := session.BuildRequest(session.Context{Config: s.Header.Config, Items: s.Entries, Base: s.Base, Ext: s.Header.Ext})
	if err != nil {
		return nil
	}
	return req.Messages
}

// ContextMiddleware 上下文组装中间件（框架设计 04 4.3 Context 点位）。
//
// 装配层把 component.Context 点位的中间件链适配成它注入 Agent.ContextMW；
// agent 包不 import component（底层包不依赖装配层）。
//
// 限制由 component 侧保证（System 只读、链后还原），这里只负责「把请求交给链」。
type ContextMiddleware interface {
	// Build 让链处理一次上下文组装。kernel 是最内层：真正组装请求。
	Build(ctx context.Context, req *session.Request, kernel func(context.Context, *session.Request) (*session.Request, error)) (*session.Request, error)
}

// ModelCallMiddleware 模型请求中间件（框架设计 04 4.3 ModelCall 点位）。
//
// 装配层把 component.ModelCall 点位的链适配成它注入 Agent.ModelMW。
// kernel 是最内层：真正发请求给模型。
type ModelCallMiddleware interface {
	Call(ctx context.Context, req *session.Request, kernel func(context.Context, *session.Request) (session.AssistantItem, session.StopReason, error)) (session.AssistantItem, session.StopReason, error)
}

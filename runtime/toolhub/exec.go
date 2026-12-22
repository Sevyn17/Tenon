package toolhub

// 调用栈与并行执行（tool-hub §4.1、D6）。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/session"
)

// UnknownOutcome 崩溃时已开始执行、结果未知的调用回给模型的文案（DSH TOOL_OUTCOME_UNKNOWN 分级写法）。
const UnknownOutcome = "工具调用在进程中断时已开始执行，结果未知。只读或幂等的操作可以重试；可能有副作用的操作请先核对当前状态，或询问用户。"

// Result 一次调用的结果（按调用顺序产出）。
type Result struct {
	Call   session.ToolCall
	Output Output
	Err    error // 基础设施错误（存储失败等）；工具自身失败在 Output.Status
}

// Run 一批调用的执行句柄。
type Run struct {
	results []chan Result
	cancel  context.CancelFunc
	i       int
}

// Next 按调用顺序取下一个结果；全部取完返回 false。
func (r *Run) Next() (Result, bool) {
	if r.i >= len(r.results) {
		return Result{}, false
	}
	res := <-r.results[r.i]
	r.i++
	return res, true
}

// Stop 取消仍在执行的调用（Read 立即中止；Write / Dangerous 等 finish_grace）。
func (r *Run) Stop() { r.cancel() }

// Execute 执行一批调用。hints 为内核校验失败的提示（按调用 id），这些调用直接回填错误、不执行。
func (h *Hub) Execute(ctx context.Context, k *callctx.Ctx, calls []session.ToolCall, hints map[string]string) *Run {
	return h.ExecuteIn(ctx, nil, k, calls, hints)
}

// ExecuteIn 同 Execute，限定在会话工具视图 ts 内（ts 非空时可用集外的调用直接回错误）。
// k 是本次调用的上下文（框架设计 04 §4.4），一路传到工具与层里。
func (h *Hub) ExecuteIn(ctx context.Context, ts *Toolset, k *callctx.Ctx, calls []session.ToolCall, hints map[string]string) *Run {
	ctx, cancel := context.WithCancel(ctx)
	run := &Run{cancel: cancel}
	for range calls {
		run.results = append(run.results, make(chan Result, 1))
	}
	var rw sync.RWMutex
	sem := make(chan struct{}, h.maxParallel)
	// 单一分发者按调用顺序取锁：独占调用等前面全部完成，其后的调用等它完成。
	go func() {
		for i, call := range calls {
			ch := run.results[i]
			if hint, ok := hints[call.ID]; ok {
				ch <- Result{Call: call, Output: Failf("%s", hint)}
				continue
			}
			t, ok := h.tools[call.Name]
			if ok && ts != nil && !ts.isAvailable(call.Name) {
				t, ok = nil, false // 可用集外：按不存在处理（D1 安全语义）
			}
			par := ok && t.parallel()
			if par {
				rw.RLock()
			} else {
				rw.Lock()
			}
			sem <- struct{}{}
			go func(call session.ToolCall, t *Tool, ch chan Result, par bool) {
				defer func() {
					<-sem
					if par {
						rw.RUnlock()
					} else {
						rw.Unlock()
					}
				}()
				ch <- h.one(ctx, ts, k, call, t)
			}(call, t, ch, par)
		}
	}()
	return run
}

// one 一次调用的完整栈。
func (h *Hub) one(ctx context.Context, ts *Toolset, k *callctx.Ctx, call session.ToolCall, t *Tool) Result {
	sessionID := k.SessionID()
	// 记录读写不随回合取消：取消时结果往往已经产生（Write 宽限期内完成、Read 返回取消结果），
	// 用已取消的 ctx 落库会变成基础设施错误让会话退出，重启后还会被报成「结果未知」。
	sctx := context.WithoutCancel(ctx)
	start := time.Now()
	ev := SpanEvent{CallID: call.ID, Tool: call.Name, Start: start}
	res := Result{Call: call}
	defer func() {
		ev.End = time.Now()
		if ev.Status == "" {
			ev.Status = statusName(res.Output.Status)
		}
		if h.onSpan != nil {
			ev.ResultBytes = contentLen(res.Output.Content)
			h.onSpan(ev)
		}
	}()
	if t == nil || (ts != nil && !ts.isAvailable(call.Name)) {
		// F2：冻结清单里有（模型在会话里见过）但当前登记或当前定义已没有 → 已移除；否则不存在。
		if _, was := ts.frozenSchema(call.Name); was {
			res.Output = Failf("工具 %s 已移除（会话创建时可用，当前配置已不提供），不能再调用；可用工具：%s", call.Name, strings.Join(ts.Available(), ", "))
			ev.Status = "removed"
			return res
		}
		res.Output = Failf("工具 %s 不存在", call.Name)
		return res
	}
	ev.Risk = t.Risk.String()
	cx := &Cx{Ctx: k, Hub: h, SessionID: sessionID, CallID: call.ID, Tool: t, Toolset: ts, Args: call.Args, Items: h.ItemsOf(t)}
	if f := h.onProgress; f != nil {
		cx.Progress = func(text string) { f(call.ID, text) }
	}
	defer func() { ev.ChildSessionID = cx.ChildSessionID }()

	// —— 入口：幂等 ——
	if h.store != nil {
		rec, found, err := h.store.Lookup(sctx, sessionID, call.ID)
		if err != nil {
			res.Err = err
			return res
		}
		if found {
			ev.Recovered = true
			cx.Resumed = true
			switch rec.Status {
			case "done":
				var o storedOutput
				if err := json.Unmarshal([]byte(rec.Output), &o); err != nil {
					res.Err = err
					return res
				}
				res.Output = o.output()
				return res
			case "started":
				// 结果未知：不重跑；把记录从 started 结清成这条错误结果——否则记录永远停在 started，
				// 再次恢复也读不到已交给模型的结果（2026-11-03 演示：杀进程续跑后记录仍是 started）。
				out := Output{Kind: Done, Content: session.Content{session.NewTextPart(UnknownOutcome)}, Status: session.ToolError}
				res.Output, res.Err = h.finish(sctx, sessionID, call.ID, "started", out)
				ev.Status = "unknown"
				return res
			case "delivered":
				if rec.Decision != "approve" || rec.ArgsHash != ArgsHash(call.Args) {
					out := denied(rec.Decision)
					if rec.Decision == "approve" { // 批准过，但参数哈希对不上（如旧版本写的记录）：不是用户拒绝
						out = Failf("这次调用的批准记录与当前参数不一致（可能由旧版本写入），未执行；如仍需要，请重新发起同一调用，会再次请求确认")
					}
					res.Output, res.Err = h.finish(sctx, sessionID, call.ID, "delivered", out)
					ev.Guard = "denied"
					return res
				}
				cx.Approved = true // 恢复：已批准且参数一致
			}
		}
	}
	// —— 入口：Schema 校验（最小：必须是 JSON 对象，required 字段存在）——
	if msg := checkArgs(t.Spec.Schema, call.Args); msg != "" {
		// F2：冻结 schema 与当前不一致（漂移）→ 回当前 schema 摘要，让模型按新格式改参数重试。
		if fs, was := ts.frozenSchema(call.Name); was && !sameSchema(fs, t.Spec.Schema) {
			res.Output = Failf("工具 %s 参数格式已更新（%s）。当前参数：%s。请按当前格式改参数重试", call.Name, msg, schemaSummary(t.Spec.Schema))
			ev.Status = "drift"
			return res
		}
		res.Output = Failf("工具 %s 参数不合法：%s", call.Name, msg)
		return res
	}

	out, err := h.chain(call)(ctx, cx, call.Args)
	if err != nil {
		res.Err = err
		return res
	}
	if out.Kind == Confirm {
		ev.Guard = "confirm"
		out, err = h.confirm(ctx, sctx, cx, call, out.Reason)
		if err != nil {
			res.Err = err
			return res
		}
	}
	if out.Kind == Done && !cx.finished {
		out, ev.Artifact = h.spill(sctx, sessionID, t, out)
		if h.store != nil {
			b, _ := json.Marshal(newStored(out))
			// 只有执行器真的写过 started 才按 started 推进；批准过（delivered）但没写 started
			// 的（只读风险工具、批准后层短路）从 delivered 推进；其余层短路直接插入 done。
			from := ""
			switch {
			case cx.started:
				from = "started"
			case cx.Approved:
				from = "delivered"
			}
			if err := h.store.FinishTool(sctx, sessionID, call.ID, from, string(b)); err != nil {
				res.Err = err
				return res
			}
		}
	}
	res.Output = out
	return res
}

// confirm Guard 返回 Confirm：写挂起记录 → 等人工决定（持有本调用的锁，保留顺序位，D6）。
// 批准则重走调用栈（Guard 按记录放行，参数哈希锁定）；拒绝 / 超时以错误结果结清。
// sctx 是不随回合取消的存储 ctx（见 one）。
func (h *Hub) confirm(ctx, sctx context.Context, cx *Cx, call session.ToolCall, reason string) (Output, error) {
	if h.await == nil || h.store == nil {
		return Failf("需要人工确认，但当前没有可应答者：%s", reason), nil
	}
	deadline := time.Now().Add(h.deadline)
	if err := h.store.PutPending(sctx, cx.SessionID, cx.CallID, ArgsHash(call.Args), reason, deadline); err != nil {
		return Output{}, err
	}
	actx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ok, err := h.await(actx, cx, reason, deadline)
	switch {
	case err != nil && ctx.Err() != nil: // 回合取消：记录保持 pending，结果按取消回内核
		cx.finished = true
		return Output{Kind: Done, Content: session.Content{session.NewTextPart("回合已取消，确认未完成")}, Status: session.ToolTurnCancelled}, nil
	case err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(actx.Err(), context.DeadlineExceeded)): // 截止
		cx.finished = true
		return h.finish(sctx, cx.SessionID, cx.CallID, "pending", Failf("用户未在截止时间前回应确认：%s", reason))
	case err != nil: // 应答者失败（含进程被杀）：记录保持 pending，恢复后重问
		return Output{}, err
	case !ok:
		cx.finished = true
		return h.finish(sctx, cx.SessionID, cx.CallID, "delivered", denied("deny"))
	}
	cx.Approved = true
	out, err := h.chain(call)(ctx, cx, call.Args)
	if err != nil {
		return Output{}, err
	}
	if out.Kind == Confirm { // 批准后 Guard 仍要求确认：按拒绝结清，不循环
		cx.finished = true
		return h.finish(sctx, cx.SessionID, cx.CallID, "delivered", Failf("批准后仍未通过权限检查：%s", out.Reason))
	}
	return out, nil
}

// finish 以给定输出结清记录（from 为当前状态）。
func (h *Hub) finish(ctx context.Context, sid, cid, from string, out Output) (Output, error) {
	b, _ := json.Marshal(newStored(out))
	if err := h.store.FinishTool(ctx, sid, cid, from, string(b)); err != nil {
		return Output{}, err
	}
	return out, nil
}

func denied(decision string) Output {
	return Failf("用户拒绝了这次调用（%s）", decision)
}

// chain 构造第 i 层起的调用链；最内层是执行器。
// chain 构造一次调用的执行链（04 4.3.2）：
//
//	改写层（外→内，可超时放行）
//	  → 准入判定（并行，任一 Deny 即拒；可返回 Confirm）
//	    → Authorizer（有状态决策者，可挂起问人）
//	      → 执行器
//
// 准入在改写之内：改写完的最终参数才交给判定，「改写绕过守卫」不成立。
func (h *Hub) chain(call session.ToolCall) Next {
	return h.transformChain(0, call)
}

// transformChain 包第 i 个改写层。
func (h *Hub) transformChain(i int, call session.ToolCall) Next {
	if i >= len(h.transforms) {
		return h.admitChain(call)
	}
	t := h.transforms[i]
	inner := h.transformChain(i+1, call)
	return func(ctx context.Context, cx *Cx, args json.RawMessage) (Output, error) {
		// 内层只许执行一次：本层调过 next 之后才超时 / panic 时，FailOpen 不能再调一次 inner——
		// 有副作用的工具会被重放（无存储时真的执行两次，有存储时被 started 记录挡住、真实结果丢失）
		// （2026-11-04 审查 P0-8）。
		var (
			innerMu      sync.Mutex
			innerDone    bool
			innerOut     Output
			innerErr     error
			innerConfirm bool // 内层（准入/决策者）要求确认：穿过改写层上传是合法的
		)
		watched := func(ctx context.Context, cx *Cx, args json.RawMessage) (Output, error) {
			o, e := inner(ctx, cx, args)
			innerMu.Lock()
			innerDone, innerOut, innerErr = true, o, e
			if e == nil && o.Kind == Confirm {
				innerConfirm = true
			}
			innerMu.Unlock()
			return o, e
		}
		out, err := runTransform(ctx, t, cx, args, watched)
		if err != nil {
			// 改写层失败：FailOpen 时用内层结果（跳过本层改动），否则拒绝。
			if !t.FailOpen {
				return Failf("调用被 %s 拒绝：%v", t.Name, err), nil
			}
			innerMu.Lock()
			done, o, e := innerDone, innerOut, innerErr
			innerMu.Unlock()
			if done { // 内层已跑过 → 用它的结果，丢弃本层改动
				return o, e
			}
			return inner(ctx, cx, args) // 跳过本层
		}
		// 改写层**自己造**的 Confirm 不允许（04 4.3.2）：那是准入层（Gate）与决策者（Authorizer）
		// 的语义。内层传上来的 Confirm 是合法的（穿过改写层原样上传），不拦。
		//
		// 类型上 Transform 不该返回 Confirm，但 Output 是共用类型、仍能造出来——所以这里兜住，
		// 否则改写层就偷偷获得了「问人权」。
		if out.Kind == Confirm && !innerConfirm {
			return Failf("改写层 %s 不允许返回 Confirm（只有准入判定与授权决策者能要求确认）", t.Name), nil
		}
		return out, nil
	}
}

// admitChain 准入判定 + Authorizer + 执行器。
//
// Gate 是纯谓词（无 next、无副作用），所以**并行**跑，任一 Deny 即拒（reduce）；
// 全部 Allow/Abstain 时交给 Authorizer（有状态、可挂起），最后执行。
func (h *Hub) admitChain(call session.ToolCall) Next {
	return func(ctx context.Context, cx *Cx, args json.RawMessage) (Output, error) {
		if len(h.transforms) > 0 {
			if msg := checkArgs(cx.Tool.Spec.Schema, args); msg != "" {
				return Failf("工具 %s 改写后的参数不合法：%s", call.Name, msg), nil
			}
		}
		// 1. 并行跑全部 Gate，取最严结论。
		if v, why := h.evalGates(ctx, cx, args); v == VerdictDeny {
			return Failf("工具 %s 被守卫拒绝：%s", toolName(cx), why), nil
		} else if v == VerdictConfirm && !cx.Approved {
			return Output{Kind: Confirm, Reason: why}, nil
		}
		// 2. Authorizer（可挂起问人的决策者）。
		if h.authorizer != nil {
			d, err := h.authorizer.Authorize(ctx, cx, args)
			if err != nil {
				return Failf("授权判定失败：%v", err), nil // 失败即收紧
			}
			switch d.Action {
			case DecisionAllow:
				// 继续到执行器
			case DecisionDeny:
				return Failf("权限拒绝：%s", d.Reason), nil
			default: // DecisionConfirm
				if !cx.Approved {
					cx.ConfirmDetail = d.Detail
					return Output{Kind: Confirm, Reason: d.Reason}, nil
				}
			}
		}
		// 3. 执行。
		return h.executor(ctx, cx, args)
	}
}

// evalGates 并行跑全部准入判定并合并：任一 Deny 即拒；否则任一 Confirm 即需确认；
// 全 Allow/Abstain 返回 Allow/Abstain。
//
// 并行是安全的：Gate.Check 是纯谓词（不改参数、无副作用、不依赖顺序）。
// 拒绝原因取**登记顺序最靠前**的那条，保证确定性（并行不改变可观测结果）。
func (h *Hub) evalGates(ctx context.Context, cx *Cx, args json.RawMessage) (Verdict, string) {
	n := len(h.gates)
	if n == 0 {
		return VerdictAbstain, ""
	}
	type res struct {
		idx     int
		verdict Verdict
		reason  string
	}
	results := make([]res, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// 准入判定 panic 必须 fail-closed（安全优先）：按 Deny 处理，不让进程崩。
			defer func() {
				if r := recover(); r != nil {
					results[i] = res{idx: i, verdict: VerdictDeny,
						reason: fmt.Sprintf("准入判定 %s panic: %v", h.gates[i].Name, r)}
				}
			}()
			v, why := h.gates[i].Check(ctx, cx, args)
			results[i] = res{idx: i, verdict: v, reason: why}
		}(i)
	}
	wg.Wait()
	// 合并：Deny > Confirm > Allow > Abstain，取最严。
	verdict, reason := VerdictAbstain, ""
	hasAllow := false
	for _, r := range results {
		switch {
		case r.verdict == VerdictDeny:
			if verdict != VerdictDeny { // 取第一个 Deny（登记顺序最靠前）
				verdict = VerdictDeny
				reason = r.reason
				if reason == "" {
					reason = h.gates[r.idx].Name
				}
			}
		case r.verdict == VerdictConfirm && verdict != VerdictDeny:
			if verdict != VerdictConfirm {
				verdict = VerdictConfirm
				reason = r.reason
				if reason == "" {
					reason = h.gates[r.idx].Name
				}
			}
		case r.verdict == VerdictAllow:
			hasAllow = true
		}
	}
	if verdict == VerdictAbstain && hasAllow {
		verdict = VerdictAllow
	}
	return verdict, reason
}

// toolName 取本次调用的工具名（cx.Tool 可能为空）。
func toolName(cx *Cx) string {
	if cx == nil || cx.Tool == nil {
		return ""
	}
	return cx.Tool.Spec.Name
}

var errLayerTimeout = errors.New("层超时")

// runLayer 执行一层；超时只计本层自身耗时（扣除 next 的耗时）。
func runTransform(ctx context.Context, t Transform, cx *Cx, args json.RawMessage, next Next) (out Output, err error) {
	var innerDur time.Duration
	var mu sync.Mutex
	wrapped := func(ctx context.Context, cx *Cx, args json.RawMessage) (Output, error) {
		s := time.Now()
		o, e := next(ctx, cx, args)
		mu.Lock()
		innerDur += time.Since(s)
		mu.Unlock()
		return o, e
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	start := time.Now()
	out, err = t.Call(ctx, cx, args, wrapped)
	mu.Lock()
	own := time.Since(start) - innerDur
	mu.Unlock()
	if err == nil && t.Timeout > 0 && own > t.Timeout {
		return Output{}, errLayerTimeout
	}
	return out, err
}

// executor 最内层：有副作用的写 started，按超时执行。
func (h *Hub) executor(ctx context.Context, cx *Cx, args json.RawMessage) (Output, error) {
	t := cx.Tool
	if h.store != nil && t.Risk != Read {
		if ctx.Err() != nil { // 回合已取消：不再开始有副作用的执行
			return Output{Kind: Done, Content: session.Content{session.NewTextPart("回合已取消，未执行")}, Status: session.ToolTurnCancelled}, nil
		}
		if err := h.store.PutToolStarted(context.WithoutCancel(ctx), cx.SessionID, cx.CallID, ArgsHash(args)); err != nil {
			return Output{}, err
		}
		cx.started = true
	}
	// Read 随回合取消立即中止；Write / Dangerous 不随取消中止，最多再等 finish_grace。
	runCtx := ctx
	var cancel context.CancelFunc
	if t.Risk == Read {
		runCtx, cancel = context.WithTimeout(ctx, t.timeout(h.timeout))
	} else {
		runCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), t.timeout(h.timeout))
		stop := context.AfterFunc(ctx, func() {
			time.AfterFunc(DefaultFinishGrace, cancel)
			if t.Cancel != nil {
				t.Cancel(context.Background(), cx)
			}
		})
		defer stop()
	}
	defer cancel()
	out, err := safeCall(runCtx, t, cx, args)
	if err != nil {
		return Failf("%v", err), nil
	}
	if ctx.Err() != nil && t.Risk == Read && out.Kind == Done && runCtx.Err() != nil {
		out.Status = session.ToolTurnCancelled
	}
	return out, nil
}

func safeCall(ctx context.Context, t *Tool, cx *Cx, args json.RawMessage) (out Output, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("工具 panic: %v", r)
		}
	}()
	return t.Call(ctx, cx, args)
}

// ArgsHash 参数哈希（确认时锁定参数，tool-hub D4）。
func ArgsHash(args json.RawMessage) string {
	// 规范化：日志序列化会压缩 RawMessage，内存中的原始参数与恢复后的参数字节不同，哈希必须按压缩形式算。
	// json.Marshal(RawMessage) 与日志序列化同形：压缩并把 < > & 转义为 \u003c 等；只做 Compact 不转义，
	// 含 2>&1 的命令恢复后哈希会变，批准记录推进失败（“工具记录状态不符”）。
	if b, err := json.Marshal(json.RawMessage(args)); err == nil {
		args = b
	}
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:])
}

func checkArgs(schema, args json.RawMessage) string {
	props := schemaProps(schema)
	obj, msg := argumentObject(args, props)
	if msg != "" {
		return msg
	}
	var s struct {
		Required []string `json:"required"`
	}
	if len(schema) > 0 && json.Unmarshal(schema, &s) == nil {
		var miss []string
		for _, r := range s.Required {
			if _, ok := obj[r]; !ok {
				miss = append(miss, r)
			}
		}
		if len(miss) > 0 {
			return "缺少必填字段 " + strings.Join(miss, ", ")
		}
		// 顶层 properties 的 type（F2：漂移判定靠当前校验，只查一层、不递归）。
		for _, p := range props {
			v, ok := obj[p.name]
			if !ok || len(p.types) == 0 {
				continue
			}
			if !matchesAny(v, p.types) {
				return "字段 " + p.name + " 类型应为 " + strings.Join(p.types, "|")
			}
		}
	}
	return ""
}

func argumentObject(args json.RawMessage, props []propInfo) (map[string]json.RawMessage, string) {
	const invalid = "必须是 JSON 对象"
	obj := make(map[string]json.RawMessage)
	if len(args) == 0 {
		return obj, ""
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	for dec.More() {
		token, err = dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, invalid
		}
		if _, exists := obj[key]; exists {
			return nil, fmt.Sprintf("字段 %s 重复", key)
		}
		for _, prop := range props {
			if key != prop.name && strings.EqualFold(key, prop.name) {
				return nil, fmt.Sprintf("字段 %s 必须使用声明的拼写 %s", key, prop.name)
			}
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, invalid
		}
		obj[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return nil, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, invalid
	}
	return obj, ""
}

type propInfo struct {
	name  string
	types []string
}

// schemaProps 顶层 properties，按名字排序（摘要稳定）。
func schemaProps(schema json.RawMessage) []propInfo {
	var s struct {
		Properties map[string]struct {
			Type json.RawMessage `json:"type"`
		} `json:"properties"`
	}
	if json.Unmarshal(schema, &s) != nil {
		return nil
	}
	out := make([]propInfo, 0, len(s.Properties))
	for n, p := range s.Properties {
		var types []string
		var one string
		if json.Unmarshal(p.Type, &one) == nil {
			types = []string{one}
		} else {
			_ = json.Unmarshal(p.Type, &types)
		}
		out = append(out, propInfo{name: n, types: types})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func matchesAny(v json.RawMessage, types []string) bool {
	for _, t := range types {
		if matchesType(v, t) {
			return true
		}
	}
	return false
}

func matchesType(v json.RawMessage, t string) bool {
	s := strings.TrimSpace(string(v))
	if s == "" {
		return false
	}
	switch t {
	case "string":
		return s[0] == '"'
	case "boolean":
		return s == "true" || s == "false"
	case "null":
		return s == "null"
	case "object":
		return s[0] == '{'
	case "array":
		return s[0] == '['
	case "number":
		var f float64
		return json.Unmarshal(v, &f) == nil
	case "integer":
		var f float64
		if json.Unmarshal(v, &f) != nil {
			return false
		}
		return f == float64(int64(f)) && !strings.ContainsAny(s, ".eE")
	}
	return true // 未知类型不拦
}

// sameSchema 规范化后比较两份 schema。
func sameSchema(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return string(a) == string(b)
	}
	ma, _ := json.Marshal(x)
	mb, _ := json.Marshal(y)
	return string(ma) == string(mb)
}

// schemaSummary 当前 schema 的一行摘要："file: string（必填）, n: integer"。
func schemaSummary(schema json.RawMessage) string {
	var s struct {
		Required []string `json:"required"`
	}
	_ = json.Unmarshal(schema, &s)
	req := map[string]bool{}
	for _, r := range s.Required {
		req[r] = true
	}
	var parts []string
	for _, p := range schemaProps(schema) {
		t := strings.Join(p.types, "|")
		if t == "" {
			t = "any"
		}
		x := p.name + ": " + t
		if req[p.name] {
			x += "（必填）"
		}
		parts = append(parts, x)
	}
	if len(parts) == 0 {
		return "无参数"
	}
	return strings.Join(parts, ", ")
}

type storedOutput struct {
	Text   string `json:"text"`
	Error  bool   `json:"error,omitempty"`
	Status string `json:"status,omitempty"`
}

func newStored(o Output) storedOutput {
	return storedOutput{Text: contentText(o.Content), Error: o.Status == session.ToolError, Status: statusName(o.Status)}
}

// output 还原结果；状态按存的 Status 还原（取消的结果恢复后仍是取消），旧记录没有 Status 时按 Error 判断。
func (s storedOutput) output() Output {
	st := session.ToolOK
	if s.Error {
		st = session.ToolError
	}
	if s.Status != "" && s.Status != "ok" {
		state, reason, _ := strings.Cut(s.Status, ":")
		st = session.ToolStatus{State: state, CancelReason: reason}
	}
	return Output{Kind: Done, Content: session.Content{session.NewTextPart(s.Text)}, Status: st}
}

func statusName(s session.ToolStatus) string {
	if s.State == "" {
		return "ok"
	}
	if s.CancelReason != "" {
		return s.State + ":" + s.CancelReason
	}
	return s.State
}

func contentText(c session.Content) string {
	var b strings.Builder
	for _, p := range c {
		if p.Kind == "text" {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

func contentLen(content session.Content) int {
	bytes := 0
	for _, part := range content {
		if part.Kind == "text" {
			bytes += len(part.Text)
		}
	}
	return bytes
}

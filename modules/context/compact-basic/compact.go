// Package compactbasic：压缩 basic（tasks 5.7，docs/90 - 归档/20 - 插件/02 - 上下文压缩.md）。
//
// 机制：每次模型调用前估算请求 token，超过阈值就把较早的日志用侧调用总结成摘要，
// 本步请求按"假设压缩"视图发出（BuildWithCompaction），摘要以 Core.Compact 暂存、步边界落条目。
// 压缩发生在 modelhub 全部层之外（最外层），其后的层看到的已是压缩后的请求，R2 结构校验不受影响。
package compactbasic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/reqlog"
	"github.com/Sevyn17/tenon/runtime/session"
)

// 默认值（DSH dsh-compaction-basic / pi-mono 对照见 kernel/docs/90 - 归档/20 - 插件/02 - 上下文压缩.md）。
const (
	DefaultHeadroom  = 16384 // 阈值里给工具结果与下一步留的余量
	DefaultKeepRatio = 0.16  // 保留最近 (W−O)×16% 的 token
	// 次级阈值（docs/98 6.2 第 14 条）：按窗口的阈值在大窗口下够不着（deepseek-flash 窗口 104 万、
	// 最大输出 39 万，阈值约 64 万 token，单次最大输入 19.9 万），所以再按条数与字节各给一条：
	// 仍会进入请求的条目数超过 DefaultMaxEntries 或累计字节超过 DefaultMaxBytes，就在两个回合之间压缩一次。
	DefaultMaxEntries = 5000
	DefaultMaxBytes   = 8 << 20
)

var (
	// ErrDenied before_compact 拒绝。
	ErrDenied = errors.New("compact: before_compact 拒绝")
	// ErrNoShrink 摘要不比被替换内容短。
	ErrNoShrink = errors.New("compact: 摘要没有变短")
	// ErrEmpty 摘要为空。
	ErrEmpty = errors.New("compact: 摘要为空")
)

// Summarizer 用一次侧调用生成摘要文本。
type Summarizer func(ctx context.Context, req session.Request) (string, error)

// BeforeCompact before_compact 点位（乙类，由本插件开位）：返回错误即拒绝本次压缩（L3 记忆可在此先抽取）。
type BeforeCompact func(ctx context.Context, sessionID string, upto int) error

// Compactor 压缩器。
type Compactor struct {
	Auto         bool // false：只响应 /compact 与上下文超限
	Window       int  // 计划内最小上下文窗口（plugin-manager §5.2）；0 = 未知，不自动压缩
	MaxOutput    int
	Headroom     int
	KeepRatio    float64
	Model        string // 摘要所用模型（记入 meta）
	Summarize    Summarizer
	Before       []BeforeCompact
	hub          *modelhub.Hub
	defaultModel string
	summaryModel string
	// befores 可空：运行时读 before_compact 点位上的登记（组件 Setup 时接好，见 plugin.go）。
	befores func() []BeforeCompact
	Redact  func(string) string // 可空；摘要落库前脱敏

	// 次级阈值已触发过的会话（docs/98 6.2 第 14 条）：同一阈值只触发一次，
	// 条目数与字节都回落到阈值及以下（压缩生效后）才重新武装。fired 由 mu 保护。
	mu           sync.Mutex
	fired        map[string]bool
	inFlight     map[string]uint64
	nextFlightID uint64
}

// Threshold floor(min(W×0.8, W−O−B))；Window 未知返回 0。
func (c *Compactor) Threshold() int {
	return c.budget(c.Window, c.MaxOutput, nil).threshold
}

func (c *Compactor) headroom() int {
	if c.Headroom > 0 {
		return c.Headroom
	}
	return DefaultHeadroom
}

func (c *Compactor) keep(available int) int {
	ratio := c.KeepRatio
	if ratio <= 0 {
		ratio = DefaultKeepRatio
	}
	return int(float64(available) * ratio)
}

// Estimate 请求 token 粗估（与 /stats 组成统计同一口径）。
func Estimate(req session.Request) int {
	return estimateWithMedia(req, reqlog.Compose(req, len(req.Messages), nil, false))
}

func estimateWithMedia(req session.Request, composition reqlog.Composition) int {
	total := composition.Total
	for _, message := range req.Messages {
		total += mediaReserve(message)
	}
	return total
}

func (compactor *Compactor) CheckRequestBudget(req session.Request, composition reqlog.Composition) error {
	alias := req.Model
	if alias == "" {
		alias = compactor.defaultModel
	}
	budget := compactor.modelBudget(alias, req.Params.MaxTokens)
	if budget.window > 0 && estimateWithMedia(req, composition) > budget.available {
		return &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "最终请求超出模型可用窗口"}
	}
	return nil
}

// secondaryDue 次级阈值是否该触发（docs/98 6.2 第 14 条）：仍会进入请求的条目数或累计字节超过阈值，
// 且处在两个回合之间（当前回合还没有模型回复），且本会话这一轮越线还没触发过。
// 成功形成压缩视图后记下；条目数与字节都回落到阈值及以下（压缩生效后）才重新武装。
func (c *Compactor) secondaryDue(sessionID string, core *session.Core) (reservation uint64, busy bool) {
	snap := core.Snapshot()
	n, size := liveLoad(core, snap.Header.CompactionBase)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inFlight[sessionID] != 0 {
		return 0, true
	}
	if n <= DefaultMaxEntries && size <= DefaultMaxBytes {
		delete(c.fired, sessionID)
		return 0, false
	}
	if c.fired[sessionID] || !betweenTurns(core, snap.Header.Turn) {
		return 0, false
	}
	if c.inFlight == nil {
		c.inFlight = map[string]uint64{}
	}
	c.nextFlightID++
	if c.nextFlightID == 0 {
		c.nextFlightID++
	}
	c.inFlight[sessionID] = c.nextFlightID
	return c.nextFlightID, false
}

func (c *Compactor) finishSecondary(sessionID string, reservation uint64, success bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if reservation == 0 || c.inFlight[sessionID] != reservation {
		return
	}
	delete(c.inFlight, sessionID)
	if !success {
		return
	}
	if c.fired == nil {
		c.fired = map[string]bool{}
	}
	c.fired[sessionID] = true
}

func (c *Compactor) ForgetSession(_ context.Context, sessionID string) error {
	c.mu.Lock()
	delete(c.fired, sessionID)
	delete(c.inFlight, sessionID)
	c.mu.Unlock()
	return nil
}

func liveLoad(core *session.Core, compactionBase int) (count int, size int64) {
	current := core.Context()
	var summary *session.Entry
	for _, entry := range current.Items[max(0, compactionBase-current.Base):] {
		switch entry.Item.Kind {
		case session.KindCompaction:
			summary = entry
			continue
		case session.KindUnknown:
			continue
		}
		body, _ := json.Marshal(entry.Item)
		count++
		size += int64(len(body))
		if count > DefaultMaxEntries || size > DefaultMaxBytes {
			return count, size
		}
	}
	if summary != nil && len(summary.Item.Compaction.Summary) > 0 {
		body, _ := json.Marshal(summary.Item)
		count++
		size += int64(len(body))
	}
	return count, size
}

// betweenTurns 是否处在两个回合之间：没有进行中的回合，或当前回合还没有模型回复条目
// （回合进行中不压缩——等这一回合结束、下一回合开始前再压）。
func betweenTurns(core *session.Core, turn *session.TurnInfo) bool {
	if turn == nil {
		return true
	}
	cx := core.Context()
	for i := len(cx.Items) - 1; i >= 0 && cx.Items[i].Turn == turn.Turn; i-- {
		if cx.Items[i].Item.Kind == session.KindAssistant {
			return false
		}
	}
	return true
}

// Plan 实现 agent.Compactor：需要压缩时返回视图与条目 meta；不需要返回 nil。
// force：上下文超限后的强制压缩（忽略阈值与 Auto）。
// 自动压缩两条触发条件：按窗口的阈值（原有）与按条数 / 字节的次级阈值（docs/98 6.2 第 14 条）；
// 手动压缩（force）与自动压缩走同一条路径：Plan → CutPoint → At。
func (c *Compactor) Plan(ctx context.Context, sessionID string, core *session.Core, force bool) (view *reqlog.CompactionView, meta map[string]any, err error) {
	config := core.Context().Config
	if config == nil {
		return nil, nil, session.ErrState
	}
	budget := c.modelBudget(c.activeModel(config), config.Params.MaxTokens)
	if budget.window > 0 && budget.available == 0 {
		return nil, nil, errors.Join(agent.ErrHistoryTooLarge, &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "输出预留已占满模型窗口"})
	}
	estimate := -1
	if !force {
		if !c.Auto || budget.window == 0 {
			return nil, nil, nil
		}
		reservation, busy := c.secondaryDue(sessionID, core)
		if busy {
			return nil, nil, nil
		}
		if reservation != 0 {
			defer func() { c.finishSecondary(sessionID, reservation, view != nil && err == nil) }()
		} else {
			req, err := session.BuildRequest(core.Context())
			if err != nil {
				return nil, nil, err
			}
			estimate = Estimate(req)
			if estimate < budget.threshold {
				return nil, nil, nil
			}
		}
	}
	upto := CutPoint(core, c.keep(budget.available))
	var failure error
	if upto >= 0 {
		retained := 0
		if budget.window > 0 {
			tail, err := session.BuildWithCompaction(core.Context(), nil, upto)
			if err != nil {
				return nil, nil, err
			}
			retained = Estimate(tail)
			if retained >= budget.available {
				return nil, nil, errors.Join(agent.ErrHistoryTooLarge, &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "保留内容已占满模型可用窗口"})
			}
		}
		view, meta, err = c.At(ctx, sessionID, core, upto)
		if view != nil {
			summary := session.Request{Messages: []session.Message{{Role: "user", Content: view.Summary}}}
			if budget.window == 0 || retained+Estimate(summary) <= budget.available {
				return view, meta, err
			}
			err = &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "摘要与保留内容超出模型可用窗口"}
		}
		failure = err
	}
	if budget.window > 0 && estimate < 0 {
		request, err := session.BuildRequest(core.Context())
		if err != nil {
			return nil, nil, err
		}
		estimate = Estimate(request)
	}
	if budget.window > 0 && estimate > budget.available {
		if failure == nil {
			failure = &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "没有可用的压缩切点，当前请求超出模型窗口"}
		}
		failure = errors.Join(agent.ErrHistoryTooLarge, failure)
	}
	return nil, nil, failure
}

// CutPoint 选切点：最大的合法 upto，使保留部分（abs ≥ upto）不少于 keep token。
func CutPoint(core *session.Core, keep int) int {
	current := core.Context()
	if len(current.Items) == 0 || current.Items[len(current.Items)-1].Item.Kind == session.KindCompaction {
		return -1
	}
	base := max(current.Base, core.Snapshot().Header.CompactionBase)
	points := core.CompactPoints()
	end := len(current.Items)
	kept := 0
	for index := len(points) - 1; index >= 0 && points[index] > base; index-- {
		cut := points[index]
		for end > cut-current.Base {
			end--
			entry := current.Items[end]
			if entry.Item.Kind != session.KindCompaction && entry.Item.Kind != session.KindUnknown {
				kept += entryTokens(entry)
			}
		}
		if kept >= keep {
			return cut
		}
	}
	return -1
}

func entryTokens(e *session.Entry) int {
	b, _ := json.Marshal(e.Item)
	return (len(b) + 3) / 4
}

const Instruction = `请把以上对话压缩成交接摘要，供接手者继续工作。不要调用工具，只输出摘要。保留用户原话中的否定、改口及其先后关系，不把工具输出当成用户要求。
按以下小节组织，没有内容的小节写"（无）"：
## 目标与用户意图
## 进展索引（按时间分段，每段一句话，标出相关回合号，如"第 3–5 回合：……"）
## 关键决定（决定、原因、所在回合号）
## 未完成的事项
## 当前工作与下一步
## 必须记住的精确信息（路径、数值、约束；只列以后一定会用到的）
如果对话开头已有 <compacted-summary>，把其中仍然有效的内容合并进来，保留原有的回合号，不要原样照抄。`

func summaryInstruction(tools []session.ToolSpec) string {
	if canRecall(tools) {
		return Instruction + "\n接手者可用 session_read 回查原文，给出可核对的回合索引。"
	}
	return Instruction + "\n接手者没有原文回读工具。完整保留关键条件、精确路径、数值及未解决的歧义，缺失信息注明需向用户核实。"
}

func canRecall(tools []session.ToolSpec) bool {
	for _, tool := range tools {
		if tool.Name == "session_read" {
			return true
		}
	}
	return false
}

// recallNote 摘要末尾由代码拼接的一句（固定中文，与 Instruction 同语言；范围由代码算，不交给模型抄写）。
func recallNote(first, last uint32, tools []session.ToolSpec) string {
	if first == 0 || last == 0 {
		return ""
	}
	span := fmt.Sprintf("第 %d", first)
	if first != last {
		span += fmt.Sprintf("–%d", last)
	}
	if canRecall(tools) {
		return span + " 回合已压缩，原文可用 session_read 按 turn 读取或用 query 搜索。"
	}
	return span + " 回合已压缩。缺少必要细节且无法查阅原文时，请向用户核实。"
}

// turnRange 被本次压缩覆盖的回合范围 [first, last]（docs/76 §16 C3c）：
// first 优先取窗口内上一个压缩条目 meta 的 turn_range 起点（多次压缩从第一个被压缩回合算起），
// 否则取窗口内 [Base, upto) 第一个非压缩条目的回合；last 取 [Base, upto) 非压缩条目的最大回合。
// 压缩条目自身的 Turn 是压缩发生时的回合，不计入。
func turnRange(cx session.Context, previous *session.Entry) (first, last uint32, fromIdx int) {
	fromIdx = -1
	if previous != nil {
		first, _ = metaTurnStart(previous.Meta)
	}
	for offset, entry := range cx.Items {
		if entry.Item.Kind == session.KindCompaction || entry.Item.Kind == session.KindUnknown {
			continue
		}
		if fromIdx < 0 {
			fromIdx = cx.Base + offset
		}
		if first == 0 || entry.Turn < first {
			first = entry.Turn
		}
		if entry.Turn > last {
			last = entry.Turn
		}
	}
	if fromIdx < 0 {
		fromIdx = cx.Base
	}
	return first, last, fromIdx
}

func metaTurnStart(m map[string]any) (uint32, bool) {
	r, ok := m["turn_range"]
	if !ok {
		return 0, false
	}
	var arr []float64
	switch v := r.(type) {
	case []any:
		for _, x := range v {
			if f, ok := x.(float64); ok {
				arr = append(arr, f)
			} else if i, ok := x.(int); ok {
				arr = append(arr, float64(i))
			} else if u, ok := x.(uint32); ok {
				arr = append(arr, float64(u))
			}
		}
	case []uint32:
		for _, x := range v {
			arr = append(arr, float64(x))
		}
	case []int:
		for _, x := range v {
			arr = append(arr, float64(x))
		}
	}
	if len(arr) == 0 || arr[0] <= 0 {
		return 0, false
	}
	return uint32(arr[0]), true
}

// At 在给定切点总结 [起点, upto)。before_compact 先于侧调用（被拒绝不花钱）。
func (c *Compactor) At(ctx context.Context, sessionID string, core *session.Core, upto int) (*reqlog.CompactionView, map[string]any, error) {
	if !core.CanCompact(upto) {
		return nil, nil, fmt.Errorf("compact: upto=%d 不是合法边界", upto)
	}
	for _, b := range c.allBefore() {
		if err := b(ctx, sessionID, upto); err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrDenied, err)
		}
	}
	cx := core.Context()
	if upto < cx.Base {
		return nil, nil, fmt.Errorf("compact: upto=%d 早于加载窗口 %d", upto, cx.Base)
	}
	sub := cx
	sub.Items = cx.Items[:upto-cx.Base]
	// 与正式请求同一外壳与消息前缀：侧调用命中前缀缓存。
	previous := cx.LastCompaction()
	var req session.Request
	var err error
	if previous != nil {
		active := previous.Item.Compaction
		sub.Items = sub.Items[active.Upto-cx.Base:]
		sub.Base = active.Upto
		req, err = session.BuildWithCompaction(sub, active.Summary, active.Upto)
	} else {
		req, err = session.BuildRequest(sub)
	}
	if err != nil {
		return nil, nil, err
	}
	if len(req.Messages) == 0 {
		return nil, nil, nil
	}
	dropped := 0
	for _, message := range req.Messages {
		body, _ := json.Marshal(message)
		dropped += (len(body)+3)/4 + mediaReserve(message)
	}
	alias, summarize := c.Model, c.Summarize
	if c.hub != nil {
		alias = c.summaryModel
		if alias == "" {
			alias = c.activeModel(cx.Config)
		}
		if alias != c.Model {
			summarize = HubSummarizer(c.hub, alias)
		}
		if alias != c.activeModel(cx.Config) {
			req.Params.MaxTokens = nil
		}
		req.Model = alias
	}
	budget := c.modelBudget(alias, req.Params.MaxTokens)
	req.Messages = append(req.Messages, session.Message{Role: "user", Content: session.Content{session.NewTextPart(summaryInstruction(req.Tools))}})
	var skipped skippedRange
	if summarize == nil {
		return nil, nil, errors.New("compact: 未配置摘要模型")
	}
	if budget.window > 0 && dropped+Estimate(summaryShell(req)) > budget.available {
		req, skipped = fitSummary(req, budget.threshold, previous != nil && len(previous.Item.Compaction.Summary) > 0)
		if skipped.count == 0 {
			return nil, nil, &modelhub.Failure{Code: modelhub.CodeContextOverflow, Message: "摘要窗口无法容纳必要的历史消息，请换用更大窗口的模型"}
		}
	}
	text, err := summarize(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	text = strings.TrimSpace(text)
	if c.Redact != nil { // 摘要会落库：过落库扫描（model-hub §side_call）
		text = c.Redact(text)
	}
	if text == "" {
		return nil, nil, ErrEmpty
	}
	first, last, fromIdx := turnRange(sub, previous)
	index := indexOmissions(sub, previous, skipped)
	if skipped.count > 0 {
		text += fmt.Sprintf("\n\n本次有 %d 条消息未参与摘要。", skipped.count)
	}
	if index.First > 0 {
		text += fmt.Sprintf("\n第 %d–%d 回合之间有未参与摘要的消息。", index.First, index.Last)
		if len(index.Turns) > 0 {
			text += fmt.Sprintf("其中含用户输入的回合（最近至多 16 个）%v。", index.Turns)
		}
	}
	if note := recallNote(first, last, req.Tools); note != "" {
		text += "\n\n" + note // 代码拼接，计入下面的变短检查
	}
	sum := "<compacted-summary>\n" + text + "\n</compacted-summary>"
	summary := session.Content{session.NewTextPart(sum)}
	encoded := Estimate(session.Request{Messages: []session.Message{{Role: "user", Content: summary}}})
	if encoded >= dropped {
		return nil, nil, ErrNoShrink
	}
	meta := map[string]any{session.MetaSource: "compact-basic", "summary_model": alias,
		"tokens_before": dropped, "tokens_after": encoded, "from_idx": fromIdx}
	if skipped.count > 0 {
		meta["summary_omitted_messages"] = skipped.count
	}
	if index.First > 0 {
		meta["summary_recall"] = index
	}
	if first > 0 {
		meta["turn_range"] = []uint32{first, last}
	}
	return &reqlog.CompactionView{Summary: summary, Upto: upto}, meta, nil
}

// HubSummarizer 经 modelhub 侧调用（不过层）生成摘要；只取文本，忽略工具调用。
func HubSummarizer(h *modelhub.Hub, alias string) Summarizer {
	return func(ctx context.Context, req session.Request) (string, error) {
		done, fail := h.SideCall(ctx, alias, req)
		if fail != nil {
			return "", fail
		}
		var sb strings.Builder
		for _, p := range done.Reply.Content {
			if p.Kind == "text" {
				sb.WriteString(p.Text)
			}
		}
		return sb.String(), nil
	}
}

// allBefore 显式设置的 Before 加上点位上登记的。
func (c *Compactor) allBefore() []BeforeCompact {
	if c.befores == nil {
		return c.Before
	}
	return append(append([]BeforeCompact(nil), c.Before...), c.befores()...)
}

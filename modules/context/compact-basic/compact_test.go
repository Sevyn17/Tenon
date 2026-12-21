package compactbasic

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Sevyn17/tenon/runtime/session"
)

func TestForgetSessionDoesNotClearNewReservation(t *testing.T) {
	core := turnsText(t, 2501, strings.Repeat("内容", 100))
	ask(t, core)
	oldStarted := make(chan struct{})
	newStarted := make(chan struct{})
	releaseOld := make(chan struct{})
	releaseNew := make(chan struct{})
	var calls atomic.Int32
	compactor := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, Summarize: func(context.Context, session.Request) (string, error) {
		switch calls.Add(1) {
		case 1:
			close(oldStarted)
			<-releaseOld
		case 2:
			close(newStarted)
			<-releaseNew
		default:
			return "", errors.New("unexpected summary call")
		}
		return "摘要", nil
	}}
	oldDone := make(chan error, 1)
	go func() {
		_, _, err := compactor.Plan(context.Background(), "session", core, false)
		oldDone <- err
	}()
	<-oldStarted
	if err := compactor.ForgetSession(context.Background(), "session"); err != nil {
		t.Fatal(err)
	}
	newDone := make(chan error, 1)
	go func() {
		_, _, err := compactor.Plan(context.Background(), "session", core, false)
		newDone <- err
	}()
	<-newStarted
	compactor.mu.Lock()
	newReservation := compactor.inFlight["session"]
	compactor.mu.Unlock()
	if newReservation == 0 {
		t.Fatal("new session should hold a reservation")
	}
	close(releaseOld)
	if err := <-oldDone; err != nil {
		t.Fatal(err)
	}
	compactor.mu.Lock()
	if compactor.inFlight["session"] != newReservation || compactor.fired["session"] {
		compactor.mu.Unlock()
		t.Fatal("stale completion must preserve the new reservation without marking it fired")
	}
	compactor.mu.Unlock()
	close(releaseNew)
	if err := <-newDone; err != nil {
		t.Fatal(err)
	}
	compactor.mu.Lock()
	defer compactor.mu.Unlock()
	if compactor.inFlight["session"] != 0 || !compactor.fired["session"] {
		t.Fatal("current completion should finish and mark the session fired")
	}
}

func txt(s string) session.Content { return session.Content{session.NewTextPart(s)} }

func newCore(tools ...session.ToolSpec) *session.Core {
	return session.New(&session.Config{Model: "m", System: []session.SystemBlock{{Text: "sys"}}, Tools: tools, Policy: session.DefaultPolicy()})
}

// addTurn 追加一个完整回合（用户与助手各一条 text）。
func addTurn(t *testing.T, c *session.Core, text string) {
	t.Helper()
	need, err := c.Input(txt("问"+text), map[string]any{session.MetaSource: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{Content: txt("答" + text)}, session.StopReason{V: "EndTurn"}); err != nil {
		t.Fatal(err)
	}
}

// turnsText 造 n 个回合，每回合用户与助手各一条 text（条目数 = 2n）。
func turnsText(t *testing.T, n int, text string) *session.Core {
	t.Helper()
	c := newCore()
	for i := 0; i < n; i++ {
		addTurn(t, c, text)
	}
	return c
}

// turns 造 n 个回合，每回合用户与助手各一条长文本。
func turns(t *testing.T, n int) *session.Core {
	t.Helper()
	return turnsText(t, n, strings.Repeat("内容", 200))
}

// ask 开一个新回合，停在等模型的状态（处在两个回合之间）。
func ask(t *testing.T, c *session.Core) *session.Need {
	t.Helper()
	need, err := c.Input(txt("新问题"), map[string]any{session.MetaSource: "user"})
	if err != nil {
		t.Fatal(err)
	}
	return need
}

// answer 让当前回合的模型回复到达并结束回合。
func answer(t *testing.T, c *session.Core, need *session.Need) {
	t.Helper()
	if _, err := c.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{Content: txt("新回答")}, session.StopReason{V: "EndTurn"}); err != nil {
		t.Fatal(err)
	}
}

func fake(out string, calls *int) Summarizer {
	return func(ctx context.Context, req session.Request) (string, error) {
		*calls++
		last := req.Messages[len(req.Messages)-1]
		if last.Content[0].Text != summaryInstruction(req.Tools) {
			return "", errors.New("最后一条应是摘要指令")
		}
		return out, nil
	}
}

func TestThreshold(t *testing.T) {
	c := &Compactor{Window: 128000, MaxOutput: 8192}
	// min(W×0.8=102400, W−O−B=103424)
	if got := c.Threshold(); got != 102400 {
		t.Fatalf("threshold=%d", got)
	}
	if (&Compactor{}).Threshold() != 0 {
		t.Fatal("窗口未知应为 0")
	}
}

func TestCutPointKeepsTail(t *testing.T) {
	core := turns(t, 6)
	per := entryTokens(core.Context().Items[0])
	u := CutPoint(core, per*3)
	if u <= 0 || !core.CanCompact(u) {
		t.Fatalf("upto=%d", u)
	}
	if end := len(core.Context().Items); end-u < 3 {
		t.Fatalf("保留不足: upto=%d end=%d", u, end)
	}
	if CutPoint(core, 1<<30) != -1 {
		t.Fatal("保留量超过全部应无切点")
	}
}

func TestPlanThresholdAndCompact(t *testing.T) {
	core := turns(t, 6)
	n := 0
	c := &Compactor{Auto: true, Window: 100000, MaxOutput: 1000, Summarize: fake("摘要", &n)}
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 0 {
		t.Fatalf("低于阈值不应压缩: %v %v %d", v, err, n)
	}
	c.Window, c.Headroom, c.KeepRatio = 4000, 1, 0.3
	v, meta, err := c.Plan(context.Background(), "s", core, false)
	if err != nil || v == nil || n != 1 {
		t.Fatalf("应压缩: %v %v %d", v, err, n)
	}
	if !strings.HasPrefix(v.Summary[0].Text, "<compacted-summary>") || meta[session.MetaSource] != "compact-basic" {
		t.Fatalf("摘要或 meta 不符: %+v %v", v, meta)
	}
	if err := core.Compact(v.Summary, v.Upto, meta); err != nil {
		t.Fatal(err)
	}
	req, err := session.BuildRequest(core.Context())
	if err != nil || req.Messages[0].Content[0].Text != v.Summary[0].Text {
		t.Fatalf("压缩后首条应为摘要: %v", err)
	}
	// 再次压缩：下界在上次压缩条目之后，旧摘要被并入新摘要的输入。
	if CutPoint(core, 1) != -1 {
		t.Fatal("压缩条目之后无新内容时应无切点")
	}
	need, _ := core.Input(txt("新问题"), map[string]any{session.MetaSource: "user"})
	core.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{Content: txt("新回答")}, session.StopReason{V: "EndTurn"})
	if u := CutPoint(core, 1); u <= v.Upto {
		t.Fatalf("二次切点应在压缩条目之后: %d <= %d", u, v.Upto)
	}
}

func TestBeforeCompactDenyAndNoShrink(t *testing.T) {
	core := turns(t, 4)
	n := 0
	c := &Compactor{Summarize: fake("x", &n), Before: []BeforeCompact{func(context.Context, string, int) error { return errors.New("不行") }}}
	if _, _, err := c.Plan(context.Background(), "s", core, true); !errors.Is(err, ErrDenied) || n != 0 {
		t.Fatalf("应被拒绝且不花钱: %v %d", err, n)
	}
	c.Before = nil
	c.Summarize = fake(strings.Repeat("长", 100000), &n)
	if _, _, err := c.Plan(context.Background(), "s", core, true); !errors.Is(err, ErrNoShrink) {
		t.Fatalf("应拒绝不变短的摘要: %v", err)
	}
	c.Summarize = fake("  ", &n)
	if _, _, err := c.Plan(context.Background(), "s", core, true); !errors.Is(err, ErrEmpty) {
		t.Fatalf("应拒绝空摘要: %v", err)
	}
}

// docs/76 §16 C3c：meta 带 from_idx 与 turn_range，摘要末尾由代码拼回合范围一句；二次压缩从第一个被压缩回合算起。
func TestTurnRangeAndRecallNote(t *testing.T) {
	core := turns(t, 6)
	n := 0
	c := &Compactor{Summarize: fake("索引", &n), KeepRatio: 0.3, Window: 4000, MaxOutput: 1, Headroom: 1}
	v, meta, err := c.Plan(context.Background(), "s", core, true)
	if err != nil || v == nil {
		t.Fatalf("应压缩: %v", err)
	}
	tr, ok := meta["turn_range"].([]uint32)
	if !ok || tr[0] != 1 || tr[1] < 1 || meta["from_idx"] != 0 {
		t.Fatalf("meta 不符: %v", meta)
	}
	note := recallNote(tr[0], tr[1], []session.ToolSpec{{Name: "session_read"}})
	if !strings.Contains(note, "回合已压缩，原文可用 session_read") || strings.Contains(note, "session_turns") || !strings.Contains(v.Summary[0].Text, "回合已压缩") {
		t.Fatalf("摘要应带回查说明: %q %q", note, v.Summary[0].Text)
	}
	if err := core.Compact(v.Summary, v.Upto, meta); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		need, _ := core.Input(txt("再问"+strings.Repeat("内容", 200)), map[string]any{session.MetaSource: "user"})
		core.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{Content: txt("再答" + strings.Repeat("内容", 200))}, session.StopReason{V: "EndTurn"})
	}
	v2, meta2, err := c.Plan(context.Background(), "s", core, true)
	if err != nil || v2 == nil {
		t.Fatalf("二次应压缩: %v", err)
	}
	tr2 := meta2["turn_range"].([]uint32)
	if tr2[0] != 1 || tr2[1] <= tr[1] {
		t.Fatalf("二次范围应从第 1 回合起且向后延伸: %v vs %v", tr2, tr)
	}
	// JSON 往返后的 meta（落库再读）仍能取到起点。
	if f, ok := metaTurnStart(map[string]any{"turn_range": []any{float64(3), float64(9)}}); !ok || f != 3 {
		t.Fatal("JSON 往返 meta 应能取起点")
	}
}

// docs/98 6.2 第 14 条：按窗口的阈值在大窗口下够不着（deepseek-flash 阈值约 64 万 token，
// 单次最大输入 19.9 万），所以再按条数与字节各给一条次级阈值。
// 下面三个测试的窗口都取 400 万（按窗口的阈值约 320 万 token，够不着），只有次级阈值能触发。

// 条目数超过 5000 时触发一次；不超过不触发；触发后再次调用不重复压缩。
func TestSecondaryThresholdByEntries(t *testing.T) {
	core := turnsText(t, 2500, strings.Repeat("内容", 100)) // 5000 条
	n := 0
	c := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, Summarize: fake("摘要", &n)}
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 0 {
		t.Fatalf("5000 条不超过次级阈值，不应压缩: %v %v %d", v, err, n)
	}
	need := ask(t, core) // 5001 条：超过
	v, meta, err := c.Plan(context.Background(), "s", core, false)
	if err != nil || v == nil || n != 1 {
		t.Fatalf("条目数超过次级阈值应压缩一次: %v %v %d", v, err, n)
	}
	// 触发后再次调用（压缩条目还没落）：不重复压缩。
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 1 {
		t.Fatalf("同一阈值只触发一次: %v %v %d", v, err, n)
	}
	if err := core.Compact(v.Summary, v.Upto, meta); err != nil {
		t.Fatal(err)
	}
	answer(t, core, need)
	ask(t, core)
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 1 {
		t.Fatalf("压缩生效后条目数回落到阈值以下，不应再压缩: %v %v %d", v, err, n)
	}
}

func TestSecondaryThresholdAfterPartialCompaction(test *testing.T) {
	core := turnsText(test, 2000, strings.Repeat("a", 60))
	if err := core.Compact(txt("prior summary"), 2, nil); err != nil {
		test.Fatal(err)
	}
	window, err := core.CompactWindow()
	if err != nil {
		test.Fatal(err)
	}
	for index := 0; index < 501; index++ {
		addTurn(test, window, strings.Repeat("x", 1000))
	}
	ask(test, window)
	request, err := session.BuildRequest(window.Context())
	if err != nil {
		test.Fatal(err)
	}
	calls := 0
	compactor := &Compactor{Auto: true, Window: 1_000_000, MaxOutput: 100_000, Summarize: fake("short", &calls)}
	count, size := liveLoad(window, window.Snapshot().Header.CompactionBase)
	if len(request.Messages) != 5002 || count != DefaultMaxEntries+1 || size > DefaultMaxBytes || Estimate(request) >= compactor.Threshold() {
		test.Fatalf("visible=%d checked=%d bytes=%d estimate=%d", len(request.Messages), count, size, Estimate(request))
	}
	view, _, err := compactor.Plan(test.Context(), "window", window, false)
	if err != nil || view == nil || calls != 1 {
		test.Fatalf("view=%v err=%v calls=%d", view, err, calls)
	}
}

func TestLiveLoadCountsOnlyActiveSummary(test *testing.T) {
	core := turns(test, 4)
	for _, summary := range []session.Content{txt("original"), txt("updated"), nil} {
		if err := core.Compact(summary, 2, nil); err != nil {
			test.Fatal(err)
		}
		request, err := session.BuildRequest(core.Context())
		if err != nil {
			test.Fatal(err)
		}
		entries := core.Context().Items
		counted := append([]*session.Entry(nil), entries[2:8]...)
		if len(summary) > 0 {
			counted = append(counted, entries[len(entries)-1])
		}
		var expected int64
		for _, entry := range counted {
			body, err := json.Marshal(entry.Item)
			if err != nil {
				test.Fatal(err)
			}
			expected += int64(len(body))
		}
		if count, size := liveLoad(core, 2); count != len(request.Messages) || size != expected {
			test.Fatalf("count=%d bytes=%d; expected %d/%d", count, size, len(request.Messages), expected)
		}
	}
}

func TestAutoCutWithinRetainedHistory(test *testing.T) {
	core := turns(test, 12)
	if err := core.Compact(txt("old summary"), 2, nil); err != nil {
		test.Fatal(err)
	}
	ask(test, core)
	compactor := &Compactor{Auto: true, Window: 6000, MaxOutput: 1000, Headroom: 100}
	compactor.Summarize = func(_ context.Context, request session.Request) (string, error) {
		if request.Messages[0].Content[0].Text != "old summary" {
			test.Fatal("lost active summary before its physical location")
		}
		return "updated summary", nil
	}
	view, _, err := compactor.Plan(test.Context(), "cut", core, false)
	if err != nil || view == nil || view.Upto <= 2 || view.Upto >= 24 {
		test.Fatalf("view=%v err=%v", view, err)
	}
}

func TestLiveLoadStopsAfterEntryThreshold(t *testing.T) {
	for _, turns := range []struct {
		count int
		want  int
	}{{2500, DefaultMaxEntries}, {2501, DefaultMaxEntries + 1}} {
		core := turnsText(t, turns.count, "x")
		if got, _ := liveLoad(core, 0); got != turns.want {
			t.Fatalf("%d turns: checked %d entries, want %d", turns.count, got, turns.want)
		}
	}
}

func TestLiveLoadStopsAfterByteThreshold(t *testing.T) {
	core := newCore()
	addTurn(t, core, strings.Repeat("x", 4_300_000))
	addTurn(t, core, "short")
	addTurn(t, core, "short")

	got, size := liveLoad(core, 0)
	if got != 2 || size <= DefaultMaxBytes || got >= len(core.Context().Items) {
		t.Fatalf("checked %d of %d entries and %d bytes; should stop at first over-budget byte total", got, len(core.Context().Items), size)
	}
}

func TestSecondaryThresholdRetriesAfterSummaryFailure(t *testing.T) {
	core := turnsText(t, 2501, strings.Repeat("内容", 100))
	need := ask(t, core)
	calls := 0
	c := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, Summarize: func(context.Context, session.Request) (string, error) {
		calls++
		if calls == 1 {
			return "", errors.New("摘要服务暂时不可用")
		}
		return "摘要", nil
	}}
	if _, _, err := c.Plan(context.Background(), "retry", core, false); err == nil {
		t.Fatal("摘要首次失败应透传错误")
	}
	view, meta, err := c.Plan(context.Background(), "retry", core, false)
	if err != nil || view == nil || calls != 2 {
		t.Fatalf("摘要失败后应重试并成功: view=%v err=%v calls=%d", view, err, calls)
	}
	if err := core.Compact(view.Summary, view.Upto, meta); err != nil {
		t.Fatal(err)
	}
	answer(t, core, need)
	if view, _, err := c.Plan(context.Background(), "retry", core, false); err != nil || view != nil || calls != 2 {
		t.Fatalf("压缩生效并回落后不应重复: view=%v err=%v calls=%d", view, err, calls)
	}
}

func TestSecondaryThresholdRetriesAfterRecoveredSummaryPanic(t *testing.T) {
	core := turnsText(t, 2501, strings.Repeat("内容", 100))
	_ = ask(t, core)
	calls := 0
	c := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, Summarize: func(context.Context, session.Request) (string, error) {
		calls++
		if calls == 1 {
			panic("模拟摘要层 panic")
		}
		return "摘要", nil
	}}
	func() {
		defer func() {
			if recovered := recover(); recovered != "模拟摘要层 panic" {
				t.Fatalf("摘要应抛出预期 panic: %v", recovered)
			}
		}()
		_, _, _ = c.Plan(context.Background(), "retry-panic", core, false)
	}()
	view, _, err := c.Plan(context.Background(), "retry-panic", core, false)
	if err != nil || view == nil || calls != 2 {
		t.Fatalf("恢复摘要 panic 后应清除占位并重试: view=%v err=%v calls=%d", view, err, calls)
	}
}

func TestSecondaryThresholdRetriesUntilUsefulView(t *testing.T) {
	core := turnsText(t, 2501, strings.Repeat("内容", 100))
	ask(t, core)
	calls := 0
	compactor := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, KeepRatio: 0.9, Summarize: fake("摘要", &calls)}
	if view, _, err := compactor.Plan(t.Context(), "retry", core, false); err != nil || view != nil || calls != 0 {
		t.Fatalf("没有切点不应请求摘要: view=%v err=%v calls=%d", view, err, calls)
	}
	compactor.KeepRatio = DefaultKeepRatio
	compactor.Before = []BeforeCompact{func(context.Context, string, int) error { return errors.New("暂缓") }}
	if _, _, err := compactor.Plan(t.Context(), "retry", core, false); !errors.Is(err, ErrDenied) || calls != 0 {
		t.Fatalf("恢复切点后应先检查前置许可: err=%v calls=%d", err, calls)
	}
	compactor.Before = nil
	compactor.Summarize = fake(strings.Repeat("长", 2_000_000), &calls)
	if _, _, err := compactor.Plan(t.Context(), "retry", core, false); !errors.Is(err, ErrNoShrink) || calls != 1 {
		t.Fatalf("应拒绝未缩短的摘要: err=%v calls=%d", err, calls)
	}
	compactor.Summarize = fake("摘要", &calls)
	if view, _, err := compactor.Plan(t.Context(), "retry", core, false); err != nil || view == nil || calls != 2 {
		t.Fatalf("未形成有效视图时应允许重试: view=%v err=%v calls=%d", view, err, calls)
	}
}

func TestSecondaryThresholdSharesInFlightReservation(t *testing.T) {
	core := turnsText(t, 2501, strings.Repeat("内容", 100))
	ask(t, core)
	synctest.Test(t, func(t *testing.T) {
		resume := make(chan struct{})
		calls := 0
		compactor := &Compactor{Auto: true, Window: 100_000, Summarize: func(context.Context, session.Request) (string, error) {
			calls++
			if calls == 1 {
				<-resume
			}
			return "摘要", nil
		}}
		go func() {
			if view, _, err := compactor.Plan(t.Context(), "shared", core, false); err != nil || view == nil {
				t.Errorf("首个压缩应完成: view=%v err=%v", view, err)
			}
		}()
		synctest.Wait()
		defer close(resume)
		if view, _, err := compactor.Plan(t.Context(), "shared", core, false); err != nil || view != nil || calls != 1 {
			t.Fatalf("次级阈值处理中不能从窗口阈值重复发起: view=%v err=%v calls=%d", view, err, calls)
		}
	})
}

// 条目累计字节超过 8 MB 时触发一次；不超过不触发；触发后再次调用不重复压缩。
func TestSecondaryThresholdByBytes(t *testing.T) {
	n := 0
	c := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, Summarize: fake("摘要", &n)}
	if v, _, err := c.Plan(context.Background(), "small", turnsText(t, 6, "短"), false); err != nil || v != nil || n != 0 {
		t.Fatalf("远低于次级阈值不应压缩: %v %v %d", v, err, n)
	}
	core := turnsText(t, 5, strings.Repeat("x", 900_000)) // 10 条 × 约 0.9 MB ≈ 9 MB
	need := ask(t, core)
	v, meta, err := c.Plan(context.Background(), "s", core, false)
	if err != nil || v == nil || n != 1 {
		t.Fatalf("累计字节超过次级阈值应压缩一次: %v %v %d", v, err, n)
	}
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 1 {
		t.Fatalf("同一阈值只触发一次: %v %v %d", v, err, n)
	}
	if err := core.Compact(v.Summary, v.Upto, meta); err != nil {
		t.Fatal(err)
	}
	answer(t, core, need)
	ask(t, core)
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 1 {
		t.Fatalf("压缩生效后累计字节回落到阈值以下，不应再压缩: %v %v %d", v, err, n)
	}
}

// 只在两个回合之间触发：回合进行中（已有模型回复、等着下一步）不压缩，回到回合之间才压缩。
func TestSecondaryThresholdOnlyBetweenTurns(t *testing.T) {
	core := newCore(session.ToolSpec{Name: "t"})
	for i := 0; i < 5; i++ {
		addTurn(t, core, strings.Repeat("x", 900_000)) // 约 9 MB，超过字节阈值
	}
	n := 0
	c := &Compactor{Auto: true, Window: 4_000_000, MaxOutput: 390_000, Summarize: fake("摘要", &n)}
	need := ask(t, core)
	n2, err := core.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{Content: txt("调工具"),
		ToolCalls: []session.ToolCall{{Name: "t", Args: json.RawMessage(`{}`)}}}, session.StopReason{V: "ToolUse"})
	if err != nil || n2.Kind != session.NeedTools {
		t.Fatalf("应进入等工具结果: %v %v", n2, err)
	}
	n3, err := core.SubmitResult(n2.Tools.Calls[0].ID, txt("结果"), session.ToolOK) // 步边界 → 第 2 步
	if err != nil || n3.Kind != session.NeedModel {
		t.Fatalf("应进入下一步: %v %v", n3, err)
	}
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v != nil || n != 0 {
		t.Fatalf("回合进行中不应压缩: %v %v %d", v, err, n)
	}
	answer(t, core, n3)
	ask(t, core)
	if v, _, err := c.Plan(context.Background(), "s", core, false); err != nil || v == nil || n != 1 {
		t.Fatalf("回到两个回合之间应压缩一次: %v %v %d", v, err, n)
	}
}

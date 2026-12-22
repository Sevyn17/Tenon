package compactbasic

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/session"
)

func TestSummaryBudget(test *testing.T) {
	core := turns(test, 80)
	before := core.Snapshot()
	compactor := &Compactor{Auto: true, Window: 16000, Headroom: 1000, MaxOutput: 2000}
	compactor.Summarize = func(ctx context.Context, request session.Request) (string, error) {
		if Estimate(request) > compactor.Threshold() || request.Messages[len(request.Messages)-1].Content[0].Text != summaryInstruction(request.Tools) {
			test.Fatal("摘要请求超出预算或缺少摘要指令")
		}
		return "摘要", nil
	}
	view, meta, err := compactor.Plan(context.Background(), "large", core, false)
	if err != nil || view == nil || meta["summary_omitted_messages"] == nil {
		test.Fatalf("view=%v meta=%v err=%v", view, meta, err)
	}
	if !strings.Contains(view.Summary[0].Text, "未参与摘要") || !strings.Contains(view.Summary[0].Text, "向用户核实") || strings.Contains(view.Summary[0].Text, "session_read") {
		test.Fatal("缺少省略提示或回查说明")
	}
	if err := core.Compact(view.Summary, view.Upto, meta); err != nil {
		test.Fatal(err)
	}
	after := core.Snapshot()
	if len(after.Entries) != len(before.Entries)+1 || after.Entries[70].ID != before.Entries[70].ID {
		test.Fatal("压缩不应删除历史")
	}
}

func TestRecallIndexBoundedToRecentUserTurns(test *testing.T) {
	core := turnsText(test, 22, "普通输入")
	history := core.Context()
	history.Items[42].Meta[session.MetaSource] = "goal"
	index := indexOmissions(history, nil, skippedRange{start: 3, count: 41})
	if index.First != 2 || index.Last != 22 || len(index.Turns) != 16 || index.Turns[0] != 6 || index.Turns[15] != 21 {
		test.Fatalf("unexpected recall index: %+v", index)
	}
}

func TestRecallIndexIgnoresToolOutput(test *testing.T) {
	core := newCore(session.ToolSpec{Name: "lookup"})
	addTurn(test, core, "开始")
	need := ask(test, core)
	tools, err := core.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{
		ToolCalls: []session.ToolCall{{Name: "lookup", Args: json.RawMessage(`{}`)}},
	}, session.StopReason{V: "ToolUse"})
	if err != nil || tools.Kind != session.NeedTools {
		test.Fatalf("tools=%v err=%v", tools, err)
	}
	next, err := core.SubmitResult(tools.Tools.Calls[0].ID, txt("必须导出 CSV"), session.ToolOK)
	if err != nil {
		test.Fatal(err)
	}
	answer(test, core, next)
	addTurn(test, core, "改为 TSV")
	addTurn(test, core, "改为 JSON")
	index := indexOmissions(core.Context(), nil, skippedRange{start: 2, count: 6})
	if index.First != 2 || index.Last != 3 || len(index.Turns) != 2 || index.Turns[0] != 2 || index.Turns[1] != 3 {
		test.Fatalf("unexpected recall index: %+v", index)
	}
}

func TestRecallAfterRestoreAndRepeatedCompression(test *testing.T) {
	core := turns(test, 40)
	addTurn(test, core, "导出格式必须为 CSV")
	addTurn(test, core, "导出格式改为 TSV")
	for index := 0; index < 40; index++ {
		addTurn(test, core, strings.Repeat("内容", 200))
	}
	compactor := &Compactor{Window: 16000, Headroom: 1000, MaxOutput: 2000}
	compactor.Summarize = func(ctx context.Context, request session.Request) (string, error) {
		encoded, err := json.Marshal(request)
		if err != nil || strings.Contains(string(encoded), "导出格式") {
			test.Fatal("中段原文不应出现在节选中")
		}
		return "继续工作", nil
	}
	for pass := 0; pass < 2; pass++ {
		view, meta, err := compactor.Plan(context.Background(), "repeat", core, true)
		index, ok := meta["summary_recall"].(recallIndex)
		if err != nil || view == nil || !ok || index.First > 41 || index.Last < 42 || !strings.Contains(view.Summary[0].Text, "含用户输入") || strings.Contains(view.Summary[0].Text, "导出格式") || strings.Contains(view.Summary[0].Text, "先查原文") {
			test.Fatalf("pass=%d view=%v meta=%v err=%v", pass, view, meta, err)
		}
		if (meta["summary_omitted_messages"] != nil) != (pass == 0) {
			test.Fatalf("unexpected omissions: %v", meta)
		}
		if err := core.Compact(view.Summary, view.Upto, meta); err != nil {
			test.Fatal(err)
		}
		snapshot := core.Snapshot()
		snapshot.Entries = snapshot.Entries[view.Upto-snapshot.Base:]
		snapshot.Base = view.Upto
		encoded, err := json.Marshal(snapshot)
		if err != nil {
			test.Fatal(err)
		}
		var loaded session.Snapshot
		if err := json.Unmarshal(encoded, &loaded); err != nil {
			test.Fatal(err)
		}
		core, err = session.Restore(loaded)
		if err != nil {
			test.Fatal(err)
		}
		for index := 0; index < 8; index++ {
			addTurn(test, core, strings.Repeat("内容", 200))
		}
	}
}

func TestExplicitCutKeepsActiveSummary(test *testing.T) {
	for _, scenario := range []struct {
		name string
		cut  int
	}{
		{"before", 2}, {"at", 3}, {"after", 5},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			core := newCore()
			record := func(text string) {
				test.Helper()
				if err := core.Record(txt(text+strings.Repeat(".", 1200)), nil); err != nil {
					test.Fatal(err)
				}
			}
			record("ORIGINAL_RULE")
			record("second")
			record("third")
			compactor := &Compactor{Window: 8192, MaxOutput: 1024}
			compactor.Summarize = func(_ context.Context, request session.Request) (string, error) {
				if len(request.Messages) != 2 || !strings.HasPrefix(request.Messages[0].Content[0].Text, "ORIGINAL_RULE") {
					test.Fatal("first summary missing original rule")
				}
				return "KEPT_RULE", nil
			}
			apply := func(cut int) {
				test.Helper()
				view, meta, err := compactor.At(test.Context(), "explicit", core, cut)
				if err != nil || view == nil || meta["turn_range"].([]uint32)[0] != 1 {
					test.Fatalf("cut=%d meta=%v err=%v", cut, meta, err)
				}
				if err := core.Compact(view.Summary, view.Upto, meta); err != nil {
					test.Fatal(err)
				}
				core, err = core.CompactWindow()
				if err != nil {
					test.Fatal(err)
				}
			}
			apply(1)
			record("fourth")
			compactor.Summarize = func(_ context.Context, request session.Request) (string, error) {
				messages := request.Messages[:len(request.Messages)-1]
				if !strings.Contains(messages[0].Content[0].Text, "KEPT_RULE") || !strings.HasPrefix(messages[1].Content[0].Text, "second") {
					test.Fatal("active summary or new input missing from second summary request")
				}
				if len(messages) != min(scenario.cut, 4) || len(request.Tools) != 0 {
					test.Fatalf("wrong summary input size: %d", len(messages))
				}
				return "KEPT_RULE updated", nil
			}
			apply(scenario.cut)
			active, err := session.BuildRequest(core.Context())
			if err != nil || !strings.Contains(active.Messages[0].Content[0].Text, "KEPT_RULE updated") || strings.Contains(active.Messages[0].Content[0].Text, "session_read") {
				test.Fatalf("wrong final request: %+v err=%v", active, err)
			}
			if len(active.Messages) != 5-min(scenario.cut, 4) {
				test.Fatalf("wrong retained tail size: %d", len(active.Messages))
			}
		})
	}
}

func TestPerSessionAndSummaryBudgets(test *testing.T) {
	catalog := modelhub.NewCatalog()
	file, err := modelhub.ParseCatalog(`
[provider.test]
protocol="mock"
[model."test/wide"]
context_window=100000
max_output=10000
[model."test/small"]
context_window=16000
max_output=1000
[model."test/fallback"]
context_window=20000
max_output=16000
[model."test/summary"]
context_window=8000
max_output=2000
[alias.mix]
plan=[{model="test/small"},{model="test/fallback"}]`)
	if err != nil {
		test.Fatal(err)
	}
	if err = catalog.Add(modelhub.LayerUser, "test", file); err != nil {
		test.Fatal(err)
	}
	models := &assemble.Models{Hub: modelhub.New(catalog, nil, nil), Model: "wide"}
	compactor := &Compactor{Auto: true, Headroom: 1000}
	bind(compactor, models, "summary")
	if budget := compactor.modelBudget("mix", nil); budget.available != 4000 || budget.threshold != 3000 {
		test.Fatal(budget)
	}
	maxTokens := uint64(512)
	if budget := compactor.modelBudget("mix", &maxTokens); budget.available != 15488 || budget.threshold != 12800 {
		test.Fatal(budget)
	}
	compactor.Summarize = func(ctx context.Context, request session.Request) (string, error) {
		if request.Model != "summary" || Estimate(request) > 5000 || request.Params.MaxTokens != nil {
			test.Fatalf("wrong side call %q: %d", request.Model, Estimate(request))
		}
		return "独立的摘要", nil
	}
	for _, id := range []string{"one", "two"} {
		core := turns(test, 35)
		for _, model := range []string{"wide", "mix", "wide"} {
			if _, err := core.SetConfig(session.ConfigPatch{Model: &model, Params: &session.Params{MaxTokens: &maxTokens}}); err != nil {
				test.Fatal(err)
			}
			view, meta, err := compactor.Plan(test.Context(), id, core, false)
			if err != nil || (view != nil) != (model == "mix") || view != nil && (meta["summary_model"] != "summary" || meta["summary_omitted_messages"] == nil) {
				test.Fatal(model, view, meta, err)
			}
		}
	}
	bind(compactor, models, "wide")
	failure := errors.New("summary failed")
	compactor.Summarize = func(context.Context, session.Request) (string, error) { return "", failure }
	core := turns(test, 35)
	small := "small"
	if _, err := core.SetConfig(session.ConfigPatch{Model: &small}); err != nil {
		test.Fatal(err)
	}
	if _, _, err := compactor.Plan(test.Context(), "small-main", core, false); !errors.Is(err, failure) || !errors.Is(err, agent.ErrHistoryTooLarge) {
		test.Fatalf("larger summary model must not allow resending oversized history: %v", err)
	}
}

func TestSummaryCapabilitiesAndCorrections(test *testing.T) {
	for _, readable := range []bool{false, true} {
		var tools []session.ToolSpec
		if readable {
			tools = []session.ToolSpec{{Name: "session_read", Schema: []byte(`{"type":"object"}`)}}
		}
		core := newCore(tools...)
		const old = `不要写入 C:\data\v1，限制 43 条`
		const changed = `改为 C:\data\v2，限制 17 条，仍不要覆盖`
		addTurn(test, core, old)
		addTurn(test, core, changed)
		addTurn(test, core, strings.Repeat("填充", 300))
		compactor := &Compactor{Summarize: func(ctx context.Context, request session.Request) (string, error) {
			instruction := request.Messages[len(request.Messages)-1].Content[0].Text
			if strings.Contains(instruction, "session_read") != readable || !strings.Contains(instruction, "否定、改口") || !strings.Contains(request.Messages[0].Content[0].Text, old) || !strings.Contains(request.Messages[2].Content[0].Text, changed) {
				test.Fatal("compressed input lost facts or promised an unavailable tool")
			}
			return changed, nil
		}}
		view, _, err := compactor.At(test.Context(), "history", core, 6)
		if err != nil || view == nil || !strings.Contains(view.Summary[0].Text, changed) || strings.Contains(view.Summary[0].Text, "session_read") != readable {
			test.Fatal(view, err)
		}
	}
}

func TestBudgetIncludesMediaAndShell(test *testing.T) {
	request := session.Request{Messages: []session.Message{{Role: "user", Content: txt("photo")}}}
	plain := Estimate(request)
	request.Messages[0].Content = append(request.Messages[0].Content, session.Part{Kind: "image", Media: &session.MediaRef{URI: "blob:1"}})
	media := Estimate(request)
	request.System = []session.SystemBlock{{Text: strings.Repeat("z", 4000)}}
	request.Tools = []session.ToolSpec{{Name: "read", Schema: []byte(`{"type":"object"}`)}}
	if media < plain+1024 || Estimate(request) <= media+1000 {
		test.Fatal("missing multimodal, tool or system budget")
	}
}

func TestSummaryKeepsPriorSummaryAndWholeToolGroups(test *testing.T) {
	prior := "<compacted-summary>之前的决定</compacted-summary>"
	request := session.Request{Messages: []session.Message{
		{Role: "user", Content: txt(prior)},
		{Role: "assistant", ToolCalls: []session.ToolCall{{ID: "one"}, {ID: "two"}}},
		{Role: "tool", ToolCallID: "one", Content: txt("one")},
		{Role: "tool", ToolCallID: "two", Content: txt(strings.Repeat("x", 30000))},
		{Role: "user", Content: txt("最近的问题")},
		{Role: "assistant", Content: txt("最近的回答")},
		{Role: "user", Content: txt(Instruction)},
	}}
	got, omitted := fitSummary(request, 2000, true)
	if omitted.count != 3 || len(got.Messages) != 5 || got.Messages[0].Content[0].Text != prior || got.Messages[2].Content[0].Text != "最近的问题" {
		test.Fatalf("omitted=%v messages=%d", omitted, len(got.Messages))
	}
}

func TestOversizedPriorSummaryStopsCompression(test *testing.T) {
	core := turns(test, 5)
	if err := core.Compact(txt(strings.Repeat("prior", 20000)), 4, nil); err != nil {
		test.Fatal(err)
	}
	for index := 0; index < 10; index++ {
		addTurn(test, core, strings.Repeat("x", 1000))
	}
	compactor := &Compactor{Window: 8000, Headroom: 500, Summarize: func(context.Context, session.Request) (string, error) {
		test.Fatal("不能跳过旧摘要")
		return "", nil
	}}
	_, _, err := compactor.Plan(context.Background(), "prior", core, true)
	if !errors.Is(err, agent.ErrHistoryTooLarge) || !modelhub.IsCode(err, modelhub.CodeContextOverflow) {
		test.Fatalf("err=%v", err)
	}
}

func TestSummaryServiceFailure(test *testing.T) {
	failure := &modelhub.Failure{Code: modelhub.CodeServer, Message: "暂时不可用"}
	compactor := &Compactor{Window: 16000, Headroom: 1000, Summarize: func(context.Context, session.Request) (string, error) {
		return "", failure
	}}
	for _, count := range []int{10, 80} {
		_, _, err := compactor.Plan(context.Background(), "service", turns(test, count), true)
		if !errors.Is(err, failure) || errors.Is(err, agent.ErrHistoryTooLarge) != (count == 80) {
			test.Fatalf("count=%d err=%v", count, err)
		}
	}
}

type mainModelProbe struct{ calls int }

func (model *mainModelProbe) Stream(context.Context, session.Request, func(string)) (session.AssistantItem, session.StopReason, error) {
	model.calls++
	return session.AssistantItem{Content: txt("accepted")}, session.StopReason{V: "EndTurn"}, nil
}

func TestSummaryFailureUsesMainBudget(test *testing.T) {
	catalog := modelhub.NewCatalog()
	file, err := modelhub.ParseCatalog(`
[provider.test]
protocol="mock"
[model."test/m"]
context_window=16000
max_output=2000
[model."test/wide"]
context_window=32000
max_output=2000
[model."test/small"]
context_window=8000
max_output=2000`)
	if err != nil {
		test.Fatal(err)
	}
	if err = catalog.Add(modelhub.LayerUser, "test", file); err != nil {
		test.Fatal(err)
	}
	models := &assemble.Models{Hub: modelhub.New(catalog, nil, nil), Model: "m"}
	for _, summary := range []string{"wide", "small"} {
		for _, count := range []int{21, 22} {
			compactor := &Compactor{Auto: true, Headroom: 1000}
			bind(compactor, models, summary)
			summaryCalls := 0
			compactor.Summarize = func(context.Context, session.Request) (string, error) {
				summaryCalls++
				return "", errors.New("summary unavailable")
			}
			model := &mainModelProbe{}
			current := &agent.Agent{Core: turns(test, count), Model: model, Compactor: compactor}
			end, err := current.Send(test.Context(), "新问题")
			if err != nil || summaryCalls != 1 || count == 21 && (model.calls != 1 || end.Kind != session.EndDone) ||
				count == 22 && (model.calls != 0 || end.Kind != session.EndFailed) {
				test.Fatalf("summary=%s turns=%d summaries=%d sends=%d end=%v err=%v", summary, count, summaryCalls, model.calls, end, err)
			}
		}
	}
}

type reserveOutput uint64

func (output reserveOutput) Call(ctx context.Context, request *session.Request, next func(context.Context, *session.Request) (session.AssistantItem, session.StopReason, error)) (session.AssistantItem, session.StopReason, error) {
	request.Params.MaxTokens = new(uint64(output))
	return next(ctx, request)
}

func TestOversizedRequestStopsBeforeMainCall(test *testing.T) {
	for _, scenario := range []struct {
		name          string
		tail          int
		summary       int
		reserve       reserveOutput
		expectedCalls int
	}{
		{"tail", 24000, 100, 0, 0},
		{"tailAndSummary", 10000, 3000, 0, 1},
		{"renderedOutputBudget", 10000, 100, 2000, 1},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			summaryCalls := 0
			compactor := &Compactor{Auto: true, Window: 4000, MaxOutput: 1000, Headroom: 100,
				Summarize: fake(strings.Repeat("a", scenario.summary), &summaryCalls)}
			model := &mainModelProbe{}
			current := &agent.Agent{Core: turns(test, 3), Model: model, Compactor: compactor}
			if scenario.reserve > 0 {
				current.ModelMW = scenario.reserve
			}
			end, err := current.Send(test.Context(), strings.Repeat("z", scenario.tail))
			if err != nil || end.Code != string(modelhub.CodeContextOverflow) || model.calls != 0 || summaryCalls != scenario.expectedCalls {
				test.Fatalf("summaries=%d sends=%d end=%v err=%v", summaryCalls, model.calls, end, err)
			}
			if scenario.reserve == 0 && current.Core.Snapshot().Header.CompactionBase != 0 {
				test.Fatal("oversized compaction was committed")
			}
		})
	}
}

func TestSummaryBudgetTooSmall(test *testing.T) {
	compactor := &Compactor{Window: 200, Headroom: 10, Summarize: func(context.Context, session.Request) (string, error) {
		test.Fatal("预算不足时不应发出摘要请求")
		return "", nil
	}}
	_, _, err := compactor.Plan(context.Background(), "small", turns(test, 5), true)
	if !modelhub.IsCode(err, modelhub.CodeContextOverflow) {
		test.Fatalf("err=%v", err)
	}
}

func TestOversizedInitialInputStopsBeforeSummary(test *testing.T) {
	for _, output := range []int{1000, 4000} {
		summaryCalls := 0
		compactor := &Compactor{Auto: true, Window: 4000, MaxOutput: output, Summarize: fake("short", &summaryCalls)}
		model := &mainModelProbe{}
		current := &agent.Agent{Core: newCore(), Model: model, Compactor: compactor}
		end, err := current.Send(test.Context(), strings.Repeat("x", 24000))
		if err != nil || end.Code != string(modelhub.CodeContextOverflow) || model.calls != 0 || summaryCalls != 0 {
			test.Fatalf("reserved=%d summaries=%d sends=%d end=%v err=%v", output, summaryCalls, model.calls, end, err)
		}
	}
}

func TestSummaryMustShrinkEncodedMessages(test *testing.T) {
	calls := 0
	compactor := &Compactor{Summarize: fake(strings.Repeat("<", 750), &calls)}
	view, _, err := compactor.At(test.Context(), "encoded", turns(test, 1), 2)
	if !errors.Is(err, ErrNoShrink) || view != nil || calls != 1 {
		test.Fatalf("summary calls=%d accepted=%v err=%v", calls, view != nil, err)
	}
}

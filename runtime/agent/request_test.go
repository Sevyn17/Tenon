package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/inject"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/reqlog"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

type renderFunc func(*session.Request)

func (render renderFunc) Build(ctx context.Context, request *session.Request, kernel func(context.Context, *session.Request) (*session.Request, error)) (*session.Request, error) {
	base, err := kernel(ctx, request)
	if err == nil {
		render(base)
	}
	return base, err
}

type modelTransform func(*session.Request)

func (transform modelTransform) Call(ctx context.Context, request *session.Request, kernel func(context.Context, *session.Request) (session.AssistantItem, session.StopReason, error)) (session.AssistantItem, session.StopReason, error) {
	transform(request)
	return kernel(ctx, request)
}

type twiceMiddleware struct{}

func (twiceMiddleware) Call(ctx context.Context, request *session.Request, kernel func(context.Context, *session.Request) (session.AssistantItem, session.StopReason, error)) (session.AssistantItem, session.StopReason, error) {
	reply, stop, err := kernel(ctx, request)
	second := *request
	second.Tools = []session.ToolSpec{{Name: "forbidden"}}
	_, _, _ = kernel(ctx, &second)
	return reply, stop, err
}

type retryCompactor struct{}

func (retryCompactor) Plan(_ context.Context, _ string, _ *session.Core, force bool) (*reqlog.CompactionView, map[string]any, error) {
	if !force {
		return nil, nil, nil
	}
	return &reqlog.CompactionView{Summary: session.Content{session.NewTextPart("summary")}, Upto: 1}, nil, nil
}

type overflowOnce struct{ recordModel }

func (model *overflowOnce) Stream(ctx context.Context, request session.Request, text func(string)) (session.AssistantItem, session.StopReason, error) {
	if len(model.reqs) == 0 {
		model.reqs = append(model.reqs, request)
		return session.AssistantItem{}, session.StopReason{}, &modelhub.Failure{Code: modelhub.CodeContextOverflow}
	}
	return model.recordModel.Stream(ctx, request, text)
}

func TestRenderAfterStatusAndCompaction(test *testing.T) {
	for _, scenario := range []string{"plain", "status", "compact", "retry"} {
		test.Run(scenario, func(test *testing.T) {
			model := &recordModel{}
			current := newAgent(test, tempStore(test), agentOpts{model: model})
			attempts := 1
			if scenario == "retry" {
				overflow := &overflowOnce{}
				model = &overflow.recordModel
				current.Model = overflow
				current.Compactor = retryCompactor{}
				attempts = 2
			} else if scenario == "compact" {
				current.Compactor = &fakeCompactor{}
			}
			if err := current.Core.Record(session.Content{session.NewTextPart("history")}, nil); err != nil {
				test.Fatal(err)
			}
			if scenario != "plain" {
				current.Statuses = []inject.Reg{{Key: "state", Owner: "test", Fn: func(*callctx.Ctx) []inject.Item {
					return []inject.Item{{Body: "status-marker"}}
				}}}
			}
			renders := 0
			current.ContextMW = renderFunc(func(request *session.Request) {
				renders++
				for index := range request.Messages {
					request.Messages[index].Content[0].Text = "rendered-" + request.Messages[index].Content[0].Text
				}
				request.Tools[0].Name = "not-allowed"
				request.System = []session.SystemBlock{{Text: "not-allowed"}}
			})
			end, err := current.Send(test.Context(), "question")
			if err != nil || end.Kind != session.EndDone || len(model.reqs) != attempts || renders != attempts {
				test.Fatalf("end=%v err=%v attempts=%d renders=%d", end, err, len(model.reqs), renders)
			}
			for _, request := range model.reqs {
				text := requestText(request)
				if !strings.Contains(text, "rendered-question") || strings.Count(text, "rendered-") != len(request.Messages) ||
					(scenario != "plain" && strings.Count(text, "status-marker") != 1) || request.Tools[0].Name != "echo" || len(request.System) != 0 {
					test.Fatalf("request=%+v", request)
				}
			}
			if strings.Contains(requestText(session.Request{Messages: History(current.Core)}), "rendered-") {
				test.Fatal("渲染改写了原始历史")
			}
			if scenario == "retry" && !strings.Contains(requestText(model.last()), "rendered-summary") {
				test.Fatal("重试未渲染新摘要")
			}
		})
	}
}

func TestModelValidationBeforeSend(test *testing.T) {
	for name, transform := range map[string]modelTransform{
		"tool":    func(request *session.Request) { request.Tools = append(request.Tools, session.ToolSpec{Name: "other"}) },
		"schema":  func(request *session.Request) { request.Tools[0].Schema[9] = 'a' },
		"system":  func(request *session.Request) { request.System = []session.SystemBlock{{Text: "other"}} },
		"history": func(request *session.Request) { request.Messages[0].Content[0].Text = "other" },
		"deleted": func(request *session.Request) { request.Messages = nil },
	} {
		test.Run(name, func(test *testing.T) {
			model := &recordModel{}
			current := newAgent(test, tempStore(test), agentOpts{model: model})
			current.ModelMW = transform
			end, err := current.Send(test.Context(), "original")
			if err != nil || end.Kind != session.EndFailed || len(model.reqs) != 0 || current.Core.Status() != session.StatusIdle {
				test.Fatalf("end=%v err=%v sent=%d", end, err, len(model.reqs))
			}
			data := current.Core.Context()
			if data.Items[0].Item.User.Content[0].Text != "original" || string(data.Config.Tools[0].Schema) != `{"type":"object"}` {
				test.Fatal("中间件污染了原始历史或工具声明")
			}
		})
	}
}

func TestValidateEveryModelSend(test *testing.T) {
	model := &recordModel{}
	current := newAgent(test, tempStore(test), agentOpts{model: model})
	current.ModelMW = twiceMiddleware{}
	end, err := current.Send(test.Context(), "original")
	if err != nil || end.Kind != session.EndFailed || len(model.reqs) != 1 || model.last().Tools[0].Name != "echo" {
		test.Fatalf("end=%v err=%v requests=%+v", end, err, model.reqs)
	}
}

func TestRenderedRequestRecovery(test *testing.T) {
	for _, scenario := range []string{"render", "render-and-compact", "render-and-model", "model-only", "compact-only"} {
		test.Run(scenario, func(test *testing.T) {
			database := tempStore(test)
			original := newAgent(test, database, agentOpts{model: &recordModel{}, crash: "before_model"})
			if strings.Contains(scenario, "compact") {
				original.Compactor = &fakeCompactor{}
				if err := original.Core.Record(session.Content{session.NewTextPart("old")}, nil); err != nil {
					test.Fatal(err)
				}
			}
			if strings.Contains(scenario, "render") {
				original.ContextMW = renderFunc(func(request *session.Request) {
					request.Messages[len(request.Messages)-1].Content[0].Text = "[masked]"
				})
			}
			if strings.Contains(scenario, "model") {
				original.ModelMW = modelTransform(func(request *session.Request) {
					request.Tools = nil
					request.Model = "alternate"
					request.Messages = append(request.Messages, session.Message{Role: "user", Content: session.Content{session.NewTextPart("suffix")}})
				})
			}
			if _, err := original.Send(test.Context(), "original"); !errors.Is(err, errCrash) {
				test.Fatal(err)
			}
			model := &recordModel{}
			restored := newAgent(test, database, agentOpts{model: model})
			if restored.resumed.req == nil || (restored.resumed.record.View != nil) != strings.Contains(scenario, "compact") ||
				(restored.resumed.record.Render == nil) != (scenario == "compact-only") {
				test.Fatal("请求没有重建或压缩标记不正确")
			}
			hash := restored.resumed.record.FinalHash
			restored.ContextMW = renderFunc(func(*session.Request) { test.Fatal("恢复时重复渲染") })
			restored.ModelMW = original.ModelMW
			end, err := restored.Recover(test.Context())
			if err != nil || end.Kind != session.EndDone || len(model.reqs) != 1 {
				test.Fatalf("end=%v err=%v requests=%d", end, err, len(model.reqs))
			}
			actual, err := session.RequestHash(model.last())
			if err != nil || actual != hash || (strings.Contains(scenario, "render") && strings.Contains(requestText(model.last()), "original")) {
				test.Fatalf("重发内容与发送前检查点不符：%s %s %v", actual, hash, err)
			}
		})
	}
}

func TestCancelledRecoveryDiscardsPendingRequest(test *testing.T) {
	for _, scenario := range []string{"plain", "rendered"} {
		test.Run(scenario, func(test *testing.T) {
			database := tempStore(test)
			original := newAgent(test, database, agentOpts{crash: "before_model"})
			if scenario == "rendered" {
				original.ContextMW = renderFunc(func(request *session.Request) {
					request.Messages[0].Content[0].Text = "previous rendering"
				})
			}
			if _, err := original.Send(test.Context(), "interrupted"); !errors.Is(err, errCrash) {
				test.Fatal(err)
			}
			model := &recordModel{}
			restored := newAgent(test, database, agentOpts{model: model})
			if !restored.Pending() || restored.resumed.req == nil {
				test.Fatal("expected a recoverable request")
			}
			cancelled, cancel := context.WithCancel(test.Context())
			cancel()
			end, err := restored.Recover(cancelled)
			if err != nil || end.Kind != session.EndCancelled || restored.Pending() || len(model.reqs) != 0 {
				test.Fatalf("cancel: end=%v err=%v requests=%d", end, err, len(model.reqs))
			}
			end, err = restored.Send(test.Context(), "next input")
			if err != nil || end.Kind != session.EndDone || len(model.reqs) != 1 || !strings.Contains(requestText(model.last()), "next input") {
				test.Fatalf("next turn: end=%v err=%v requests=%+v", end, err, model.reqs)
			}
		})
	}
}

func TestModelRecoveryRejectsDifferentTransform(test *testing.T) {
	database := tempStore(test)
	original := newAgent(test, database, agentOpts{model: &recordModel{}, crash: "before_model"})
	original.ModelMW = modelTransform(func(request *session.Request) { request.Model = "original" })
	if _, err := original.Send(test.Context(), "original"); !errors.Is(err, errCrash) {
		test.Fatal(err)
	}
	model := &recordModel{}
	restored := newAgent(test, database, agentOpts{model: model})
	restored.ModelMW = modelTransform(func(request *session.Request) { request.Model = "alternate" })
	end, err := restored.Recover(test.Context())
	if err != nil || end.Kind != session.EndFailed || len(model.reqs) != 0 {
		test.Fatalf("end=%v err=%v requests=%+v", end, err, model.reqs)
	}
}

type priorPrefixStore struct {
	store.Store
	legacy bool
	short  bool
	reads  int
}

func (database *priorPrefixStore) GetRequest(ctx context.Context, id, requestID string) (*store.RequestRecord, error) {
	record, err := database.Store.GetRequest(ctx, id, requestID)
	if err == nil && record != nil && database.legacy {
		record.PrefixBase = 0
	}
	return record, err
}

func (database *priorPrefixStore) Entries(ctx context.Context, id string, from, to int) ([]*session.Entry, error) {
	database.reads++
	if from != 0 || to != 1 {
		return nil, errors.New("unexpected history range")
	}
	if database.short {
		return nil, nil
	}
	return database.Store.Entries(ctx, id, from, to)
}

func TestResumeToolStepAfterCompaction(test *testing.T) {
	for _, scenario := range []string{"current", "legacy", "incomplete"} {
		test.Run(scenario, func(test *testing.T) {
			database := tempStore(test)
			original := newAgent(test, database, agentOpts{})
			original.Compactor = &fakeCompactor{}
			if err := original.Core.Record(session.Content{session.NewTextPart("old")}, nil); err != nil {
				test.Fatal(err)
			}
			original.ContextMW = renderFunc(func(request *session.Request) {
				if request.Messages[len(request.Messages)-1].Role == "tool" {
					original.crashAt = "before_model"
					request.Messages[1].Content[0].Text = "rendered-before"
				}
			})
			if _, err := original.Send(test.Context(), "raw"); !errors.Is(err, errCrash) {
				test.Fatal(err)
			}
			saved, err := database.GetRequest(test.Context(), "s1", original.Core.Snapshot().Header.PendingModelRequestID)
			if err != nil || saved == nil || saved.PrefixBase != 1 {
				test.Fatalf("wrong saved prefix: %+v err=%v", saved, err)
			}
			reader := &priorPrefixStore{Store: database, legacy: scenario != "current", short: scenario == "incomplete"}
			model := &recordModel{}
			restored := newAgent(test, reader, agentOpts{model: model})
			if (reader.reads == 1) != reader.legacy || reader.reads > 1 || restored.Core.Context().Base != 1 {
				test.Fatalf("reads=%d restored base=%d", reader.reads, restored.Core.Context().Base)
			}
			if (restored.resumed.req == nil) != reader.short {
				test.Fatal("unexpected restoration result")
			}
			restored.ContextMW = renderFunc(func(request *session.Request) {
				if !reader.short {
					test.Fatal("valid request was rendered again")
				}
				request.Messages[1].Content[0].Text = "rendered-after"
			})
			end, err := restored.Recover(test.Context())
			if err != nil || end.Kind != session.EndDone || len(model.reqs) != 1 {
				test.Fatalf("end=%v sends=%d err=%v", end, len(model.reqs), err)
			}
			actual, err := session.RequestHash(model.last())
			if err != nil || (actual == saved.FinalHash) == reader.short {
				test.Fatalf("saved=%s actual=%s err=%v", saved.FinalHash, actual, err)
			}
		})
	}
}

type retryCrashMiddleware struct {
	agent *Agent
	calls []RequestInfo
}

func (middleware *retryCrashMiddleware) Call(ctx context.Context, request *session.Request, kernel func(context.Context, *session.Request) (session.AssistantItem, session.StopReason, error)) (session.AssistantItem, session.StopReason, error) {
	info := RequestInfoFrom(ctx)
	middleware.calls = append(middleware.calls, info)
	if info.Retried {
		request.Model = "alternate"
		if middleware.agent != nil {
			middleware.agent.crashAt = "before_model"
		}
	}
	return kernel(ctx, request)
}

func TestRecompressionCheckpointRestoresRetryState(test *testing.T) {
	database := tempStore(test)
	original := newAgent(test, database, agentOpts{model: &overflowOnce{}})
	middleware := &retryCrashMiddleware{agent: original}
	original.ModelMW, original.Compactor = middleware, retryCompactor{}
	if _, err := original.Send(test.Context(), "question"); !errors.Is(err, errCrash) {
		test.Fatal(err)
	}
	model := &overflowOnce{}
	restored := newAgent(test, database, agentOpts{model: model})
	middleware.agent = nil
	restored.ModelMW, restored.Compactor = middleware, retryCompactor{}
	end, err := restored.Recover(test.Context())
	if err != nil || end.Kind != session.EndFailed || len(model.reqs) != 1 || model.last().Model != "alternate" ||
		len(middleware.calls) != 3 || middleware.calls[0].Retried || !middleware.calls[1].Retried || middleware.calls[1] != middleware.calls[2] {
		test.Fatalf("重试恢复重复压缩或请求标识漂移：end=%v err=%v sends=%d calls=%+v", end, err, len(model.reqs), middleware.calls)
	}
}

func TestRecompressionDoesNotResendRejectedRequest(test *testing.T) {
	model := &overflowOnce{}
	current := newAgent(test, tempStore(test), agentOpts{model: model})
	current.Compactor = retryCompactor{}
	end, err := current.Send(test.Context(), "summary")
	if err != nil || end.Code != string(modelhub.CodeContextOverflow) || len(model.reqs) != 1 {
		test.Fatalf("end=%v err=%v sends=%d", end, err, len(model.reqs))
	}
}

func BenchmarkCloneLongRequest(bench *testing.B) {
	text := strings.Repeat("x", 16<<10)
	request := session.Request{Messages: make([]session.Message, 256)}
	for index := range request.Messages {
		request.Messages[index] = session.Message{Role: "user", Content: session.Content{session.NewTextPart(text)}}
	}
	bench.ReportAllocs()
	for bench.Loop() {
		if _, err := cloneRequest(request); err != nil {
			bench.Fatal(err)
		}
	}
}

func TestRequestIsolationNestedValues(test *testing.T) {
	original := session.Request{
		System: []session.SystemBlock{{Text: "system"}},
		Tools:  []session.ToolSpec{{Name: "check", Schema: json.RawMessage(`{"type":"object"}`)}},
		Params: session.Params{Temperature: new(0.5), MaxTokens: new(uint64(100)), Reasoning: new("high"),
			ToolChoice: &session.ToolChoice{Mode: "auto"}, Extra: []session.Param{{Name: "extra", Value: map[string]any{"nested": []any{json.Number("999999999999999999")}}}}},
		Messages: []session.Message{{Role: "assistant",
			Content: session.Content{{Kind: "media", Media: &session.MediaRef{URI: "original"}},
				{Kind: "data", Data: map[string]any{"key": "value"}}, {Kind: "unknown", Raw: json.RawMessage(`{"a":1}`)}},
			ToolCalls: []session.ToolCall{{ID: "original", Name: "check", Args: json.RawMessage(`{"a":1}`)}},
			Reasoning: []session.ReasoningBlock{{Text: new("plain"), Opaque: map[string]any{"signature": "signed"}}},
		}},
	}
	before, err := session.RequestHash(original)
	if err != nil {
		test.Fatal(err)
	}
	cloned, err := cloneRequest(original)
	if err != nil {
		test.Fatal(err)
	}
	if clonedHash, err := session.RequestHash(cloned); err != nil || before != clonedHash {
		test.Fatalf("复制请求发生变化：%s vs %s %v", before, clonedHash, err)
	}
	cloned.System[0].Text = "changed"
	cloned.Tools[0].Schema[9] = 'a'
	*cloned.Params.Temperature = 0
	*cloned.Params.MaxTokens = 1
	*cloned.Params.Reasoning = "other"
	cloned.Params.ToolChoice.Mode = "other"
	cloned.Params.Extra[0].Value.(map[string]any)["nested"].([]any)[0] = "other"
	message := &cloned.Messages[0]
	message.Content[0].Media.URI = "changed"
	message.Content[1].Data.(map[string]any)["key"] = "changed"
	message.Content[2].Raw.(json.RawMessage)[2] = 'b'
	message.ToolCalls[0].Args[2] = 'b'
	*message.Reasoning[0].Text = "changed"
	message.Reasoning[0].Opaque.(map[string]any)["signature"] = "other"
	if after, err := session.RequestHash(original); err != nil || after != before {
		test.Fatalf("中间件副本污染原请求：%s vs %s %v", before, after, err)
	}
}

type missingRequestStore struct{ store.Store }

func (missingRequestStore) GetRequest(context.Context, string, string) (*store.RequestRecord, error) {
	return nil, nil
}

func TestMissingRequestRecordedAsDegraded(test *testing.T) {
	database := tempStore(test)
	original := newAgent(test, database, agentOpts{model: &recordModel{}, crash: "before_model"})
	if _, err := original.Send(test.Context(), "hello"); !errors.Is(err, errCrash) {
		test.Fatal(err)
	}
	restored := newAgent(test, missingRequestStore{database}, agentOpts{model: &recordModel{}})
	if _, err := restored.Recover(test.Context()); err != nil {
		test.Fatal(err)
	}
	for _, entry := range database.(*memstore.Store).SpansForTest("s1") {
		if entry.Kind == "request_recovery" && entry.Status == "degraded" && json.Valid(entry.Attrs) {
			return
		}
	}
	test.Fatal("缺少恢复降级记录")
}

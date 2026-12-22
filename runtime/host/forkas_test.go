package host

// ForkAs（Mortise docs/98 5.7）：从 src 分叉出 dst，但新会话的配置按另一个智能体定义重建——
// 工具清单、模型、参数、权限档位用新定义的；历史条目、回合号、fork 元信息、工作目录仍来自 src。

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// newDefRig 按定义名给不同的工具集与模型：main 有 write，reviewer 有 review。
func newDefRig(t *testing.T, m *fakeModel) *rig {
	t.Helper()
	db := memstore.New()
	t.Cleanup(func() { db.Close() })
	r := &rig{db: db, m: m, runs: new(int)}
	r.h = &Host{DB: db, New: func(id, def string) (*agent.Agent, *session.Config, error) {
		hub := toolhub.New(toolhub.Options{Store: agent.ToolStore{DB: db}})
		names := []string{"echo", "write"}
		if def == "reviewer" {
			names = []string{"echo", "review"}
		}
		for _, n := range names {
			tool := &toolhub.Tool{Spec: session.ToolSpec{Name: n, Schema: json.RawMessage(`{"type":"object"}`)},
				Risk: toolhub.Read, Call: func(context.Context, *toolhub.Cx, json.RawMessage) (toolhub.Output, error) {
					return toolhub.Text("ok"), nil
				}}
			if err := hub.Register(tool); err != nil {
				return nil, nil, err
			}
		}
		a := &agent.Agent{Store: db, SessionID: id, Model: m, Hub: hub}
		cfg := &session.Config{Model: "m-" + def, Tools: hub.Exposed(hub.SpecsFor(nil)), Policy: session.DefaultPolicy(),
			System: []session.SystemBlock{{Text: "sys:" + def}}}
		return a, cfg, nil
	}}
	withAgentAddr(t, r.h)
	return r
}

func toolNames(ts []session.ToolSpec) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Name)
	}
	return out
}

func lastRequest(t *testing.T, m *fakeModel) session.Request {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.reqs) == 0 {
		t.Fatal("模型没有被调用过")
	}
	return m.reqs[len(m.reqs)-1]
}

func TestForkAsRebuildsConfigForNewDefinition(t *testing.T) {
	ctx := context.Background()
	r := newDefRig(t, &fakeModel{})
	src, err := r.h.CreateIn(ctx, "src", "main", "wa", nil)
	if err != nil {
		t.Fatal(err)
	}
	srcRow, err := r.db.Load(ctx, "src", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b"} {
		if err := src.Do(Command{Kind: Send, Text: s}); err != nil {
			t.Fatal(err)
		}
		if err := src.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	srcEntries := append([]*session.Entry(nil), src.Agent().Committed().Entries...)
	srcReq := lastRequest(t, r.m)
	if got := toolNames(srcReq.Tools); !reflect.DeepEqual(got, []string{"echo", "write"}) {
		t.Fatalf("来源会话发给模型的工具应是 main 的 [echo write]，得 %v", got)
	}
	// 来源会话记了会话级权限档位与允许规则：分叉出的会话不继承（权限按新定义算）。
	if err := src.Do(Command{Kind: SetExt, Key: extModeKey, Value: "full"}); err != nil {
		t.Fatal(err)
	}
	if err := src.Do(Command{Kind: SetExt, Key: extRulesKey, Value: []string{"shell(go test:*)"}}); err != nil {
		t.Fatal(err)
	}

	f, err := r.h.ForkAs(ctx, "src", "rv", "reviewer", -1, "side")
	if err != nil {
		t.Fatalf("ForkAs: %v", err)
	}
	// 1. 分叉出的会话发给模型的工具列表、模型是新定义的。
	if err := f.Do(Command{Kind: Send, Text: "复盘"}); err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	req := lastRequest(t, r.m)
	if got := toolNames(req.Tools); !reflect.DeepEqual(got, []string{"echo", "review"}) {
		t.Fatalf("分叉会话发给模型的工具应是 reviewer 的 [echo review]，得 %v", got)
	}
	if req.Model != "m-reviewer" {
		t.Fatalf("分叉会话的模型应是 reviewer 的 m-reviewer，得 %q", req.Model)
	}
	if len(req.System) != 1 || req.System[0].Text != "sys:reviewer" {
		t.Fatalf("分叉会话的系统提示应是 reviewer 的：%+v", req.System)
	}
	// 2. 历史完整、回合号不变、条目 id 重新分配。
	fEntries := f.Agent().Committed().Entries
	if len(fEntries) != len(srcEntries)+2 {
		t.Fatalf("分叉会话应带来源的全部 %d 条再加本回合 2 条，得 %d 条", len(srcEntries), len(fEntries))
	}
	for i, se := range srcEntries {
		fe := fEntries[i]
		if fe.Turn != se.Turn || fe.Item.Kind != se.Item.Kind || store.EntryText(fe) != store.EntryText(se) {
			t.Fatalf("第 %d 条应与来源同回合同内容：来源 %d/%s %q，分叉 %d/%s %q", i, se.Turn, se.Item.Kind, store.EntryText(se), fe.Turn, fe.Item.Kind, store.EntryText(fe))
		}
		if fe.ID == se.ID {
			t.Fatalf("第 %d 条的条目 id 应重新分配", i)
		}
	}
	if fEntries[len(srcEntries)].Turn != 3 {
		t.Fatalf("分叉会话的新回合应接着来源的回合号：%d", fEntries[len(srcEntries)].Turn)
	}
	// 3. 来源会话不受影响。
	if got := len(messages(t, src)); got != len(srcEntries) {
		t.Fatalf("来源会话的对话不应变：%d 条", got)
	}
	if err := src.Do(Command{Kind: Send, Text: "c"}); err != nil {
		t.Fatal(err)
	}
	if err := src.Wait(); err != nil {
		t.Fatal(err)
	}
	srcReq = lastRequest(t, r.m)
	if got := toolNames(srcReq.Tools); !reflect.DeepEqual(got, []string{"echo", "write"}) || srcReq.Model != "m-main" {
		t.Fatalf("来源会话应仍是 main 的工具与模型：%v %q", got, srcReq.Model)
	}
	// 4. 会话行：定义是 reviewer、工作目录与 fork 元信息来自 src。
	l, err := r.db.Load(ctx, "rv", nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.Meta.AgentID != "reviewer" || l.Meta.Workdir != "wa" || l.Meta.SessionKey != "" {
		t.Fatalf("分叉会话行 = %+v", l.Meta)
	}
	if fi, ok := store.ForkOf(l.Meta.Meta); !ok || fi.From != "src" || fi.Kind != "side" || fi.Upto != len(srcEntries) {
		t.Fatalf("分叉元信息 = %+v（%s）", fi, l.Meta.Meta)
	}
	if _, ok := l.Snapshot.Header.Ext[extModeKey]; ok {
		t.Fatalf("分叉会话不应继承来源的会话级权限档位：%+v", l.Snapshot.Header.Ext)
	}
	if _, ok := l.Snapshot.Header.Ext[extRulesKey]; ok {
		t.Fatalf("分叉会话不应继承来源的会话级允许规则：%+v", l.Snapshot.Header.Ext)
	}
	if sl, err := r.db.Load(ctx, "src", nil); err != nil || sl.Snapshot.Header.Ext[extModeKey] != "full" {
		t.Fatalf("来源会话记的权限档位不应被改：%+v %v", sl.Snapshot.Header.Ext, err)
	}
	if sl, err := r.db.Load(ctx, "src", nil); err != nil || sl.Meta.AgentID != srcRow.Meta.AgentID ||
		sl.Meta.ConfigRef != srcRow.Meta.ConfigRef || string(sl.Meta.UseConfig) != string(srcRow.Meta.UseConfig) ||
		sl.Meta.Workdir != srcRow.Meta.Workdir || string(sl.Meta.Meta) != string(srcRow.Meta.Meta) {
		t.Fatalf("来源会话行不应被改：%+v %v", sl.Meta, err)
	}
	// 5. 既有约束：目标已存在报错；来源有进行中的回合不能分叉。
	if _, err := r.h.ForkAs(ctx, "src", "rv", "reviewer", -1, "side"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("目标已存在应返回 ErrConflict：%v", err)
	}
	m2 := &fakeModel{block: make(chan struct{})}
	r2 := newDefRig(t, m2)
	busy, err := r2.h.CreateIn(ctx, "busy", "main", "wa", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := busy.Do(Command{Kind: Send, Text: "慢"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { m2.mu.Lock(); defer m2.mu.Unlock(); return m2.calls == 1 })
	if _, err := r2.h.ForkAs(ctx, "busy", "rv2", "reviewer", -1, "side"); !errors.Is(err, session.ErrNotIdle) {
		t.Fatalf("来源有进行中的回合应返回 ErrNotIdle：%v", err)
	}
	close(m2.block)
	if err := busy.Wait(); err != nil {
		t.Fatal(err)
	}
	_ = time.Second
}

func TestForkRejectsUptoBeyondLogAndDoesNotCreateDestination(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	if _, err := r.h.CreateIn(ctx, "src", "", "wa", nil); err != nil {
		t.Fatal(err)
	}
	l, err := r.db.Load(ctx, "src", nil)
	if err != nil {
		t.Fatal(err)
	}
	upto := l.Snapshot.Header.LogLen + 1
	for _, name := range []string{"fork-if", "fork-as"} {
		var err error
		if name == "fork-if" {
			_, err = r.h.ForkIf(ctx, "src", name, upto, "side", nil)
		} else {
			_, err = r.h.ForkAs(ctx, "src", name, "reviewer", upto, "side")
		}
		if !errors.Is(err, session.ErrBadRewind) {
			t.Fatalf("%s: 越过日志末尾应返回 ErrBadRewind: %v", name, err)
		}
		if ok, checkErr := r.db.Exists(ctx, name); checkErr != nil || ok {
			t.Fatalf("%s: 边界校验失败不应创建目标: ok=%v err=%v", name, ok, checkErr)
		}
	}
}

func TestForkAsRefreshFailureCanRetryWithCorrectPrompt(test *testing.T) {
	ctx := test.Context()
	rig := newDefRig(test, &fakeModel{})
	defer rig.h.Close()
	if _, err := rig.h.CreateIn(ctx, "src", "main", "workdir-A", nil); err != nil {
		test.Fatal(err)
	}
	factory := rig.h.New
	refreshCalls := 0
	failure := errors.New("temporary prompt error")
	rig.h.New = func(id, def string) (*agent.Agent, *session.Config, error) {
		runtime, config, err := factory(id, def)
		if err != nil {
			return nil, nil, err
		}
		runtime.Ctx = callctx.New(callctx.Options{SessionID: id})
		runtime.RefreshSystem = func() ([]session.SystemBlock, error) {
			refreshCalls++
			if refreshCalls == 1 {
				return nil, failure
			}
			return []session.SystemBlock{{Text: "sys:" + runtime.Ctx.Workdir()}}, nil
		}
		return runtime, config, nil
	}
	fork := func() (Handle, error) {
		return rig.h.ForkAs(ctx, "src", "dst", "reviewer", -1, "side")
	}
	if _, err := fork(); !errors.Is(err, failure) {
		test.Fatalf("initial refresh failure: %v", err)
	}
	if _, err := rig.h.OpenExisting(ctx, "dst"); !errors.Is(err, ErrSessionNotFound) {
		test.Fatalf("incomplete fork was not rolled back: %v", err)
	}
	handle, err := fork()
	if err != nil {
		test.Fatal(err)
	}
	if err := handle.Do(Command{Kind: Send, Text: "review"}); err != nil {
		test.Fatal(err)
	}
	if err := handle.Wait(); err != nil {
		test.Fatal(err)
	}
	request := lastRequest(test, rig.m)
	if refreshCalls != 2 || len(request.System) != 1 || request.System[0].Text != "sys:workdir-A" || handle.Agent().Ctx.Workdir() != "workdir-A" {
		test.Fatalf("retry: refresh=%d system=%+v workdir=%q", refreshCalls, request.System, handle.Agent().Ctx.Workdir())
	}
}

func TestForkOnCreateReceivesSource(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	if _, err := r.h.CreateIn(ctx, "src", "", "wa", nil); err != nil {
		t.Fatal(err)
	}
	var got Origin
	r.h.Hooks.OnCreate = func(id string, origin Origin) error {
		if id == "dst" {
			got = origin
		}
		return nil
	}
	if _, err := r.h.Fork(ctx, "src", "dst", -1, "side"); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "side" || got.From != "src" {
		t.Fatalf("OnCreate 应收到分叉来源: %+v", got)
	}
}

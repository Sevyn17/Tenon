package host

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/mail"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// B4：request / notify 随便带一个 corr 不能绕过联系名单；只有回信凭 corr 进门，且要通过核对。
func TestFakeCorrDoesNotBypassContact(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	mustOpen(t, r.h, "s1")
	from := mail.Address{Kind: "agent", ID: "evil"}
	to := mail.Address{Kind: mail.AddrSession, ID: "s1"}
	err := r.h.Deliver(ctx, mail.Envelope{From: from, To: to, Kind: mail.KindRequest, Corr: "made-up", Body: "INJECTED"})
	if !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("带假 corr 的 request 应被联系名单拒绝，得 %v", err)
	}
	err = r.h.Deliver(ctx, mail.Envelope{From: from, To: to, Kind: mail.KindReply, Corr: "made-up", Body: "INJECTED"})
	if !errors.Is(err, store.ErrCorrRejected) {
		t.Fatalf("假 corr 的回信应被 corr 核对拒绝，得 %v", err)
	}
	items, _ := r.db.Inbox(ctx, "s1")
	if len(items) != 0 {
		t.Fatalf("被拒信封不应入信箱：%+v", items)
	}
}

// B5：入口 Deliver 忽略调用方给的内核字段（hop / trace），组件不能自称 human。
func TestDeliverIgnoresCallerKernelFields(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	mustOpen(t, r.h, "s1")
	env := mail.Envelope{ID: "e1", From: mail.Address{Kind: mail.AddrComponent, ID: "c"},
		To: mail.Address{Kind: mail.AddrSession, ID: "s1"}, Kind: mail.KindNotify, Mode: mail.ModeContext,
		Hop: -1000, Trace: "victim-trace", Origin: mail.OriginHuman, Body: "x"}
	if err := r.h.Deliver(ctx, env); err != nil {
		t.Fatal(err)
	}
	items, err := r.db.Inbox(ctx, "s1")
	if err != nil || len(items) != 1 {
		t.Fatalf("应入信箱一封：%v %+v", err, items)
	}
	got, _ := parseEnvelope(items[0])
	if got.Hop != 1 {
		t.Fatalf("入口信封跳数应从 0 起算（投递后 1），得 %d", got.Hop)
	}
	if got.Trace == "victim-trace" || got.Trace == "" {
		t.Fatalf("trace 应由内核新分配，得 %q", got.Trace)
	}
	if got.Origin != mail.OriginAgent {
		t.Fatalf("组件发来的信封 origin 最高 agent，得 %q", got.Origin)
	}
	if evs, _ := r.db.TraceEvents(ctx, "victim-trace"); len(evs) != 0 {
		t.Fatalf("不应往调用方指定的 trace 下记事件：%+v", evs)
	}
}

// B10：外部来源（origin=external）的信封触发的回合，内核把调用上下文标成不可信，
// 权限层据此把 allow 降为询问；下一个可信回合重设。
func TestExternalTurnMarksCtxUntrusted(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	t.Cleanup(func() { db.Close() })
	var seen []bool
	h := &Host{Workspace: "w", DB: db, New: func(id, def string) (*agent.Agent, *session.Config, error) {
		hub := toolhub.New(toolhub.Options{Store: agent.ToolStore{DB: db}})
		if err := hub.Register(&toolhub.Tool{Spec: session.ToolSpec{Name: "echo", Schema: json.RawMessage(`{"type":"object"}`)},
			Risk: toolhub.Read, Call: func(_ context.Context, cx *toolhub.Cx, _ json.RawMessage) (toolhub.Output, error) {
				seen = append(seen, cx.Ctx.Untrusted())
				return toolhub.Text("echoed"), nil
			}}); err != nil {
			return nil, nil, err
		}
		a := &agent.Agent{Store: db, SessionID: id, Model: &fakeModel{}, Hub: hub,
			Ctx: callctx.New(callctx.Options{SessionID: id})}
		return a, &session.Config{Model: "m", Tools: hub.Exposed(hub.SpecsFor(nil)), Policy: session.DefaultPolicy()}, nil
	}}
	hd := mustOpen(t, h, "s1")
	send := func(origin mail.Origin) {
		t.Helper()
		if err := h.Deliver(ctx, mail.Envelope{From: mail.Address{Kind: mail.AddrComponent, ID: "webhook"},
			To: mail.Address{Kind: mail.AddrSession, ID: "s1"}, Kind: mail.KindRequest, Origin: origin, Body: "tool"}); err != nil {
			t.Fatal(err)
		}
		if err := hd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	send(mail.OriginExternal)
	send(mail.OriginAgent)
	if len(seen) != 2 || !seen[0] || seen[1] {
		t.Fatalf("外部来源回合应标不可信、下一个可信回合重设：%v", seen)
	}
}

// capsHost 带一个 echo 工具（只读）的宿主；fakeModel 收到 "tool" 时调 echo。
func capsHost(t *testing.T) (*Host, *int) {
	t.Helper()
	db := memstore.New()
	t.Cleanup(func() { db.Close() })
	executed := new(int)
	h := &Host{Workspace: "w", DB: db, New: func(id, def string) (*agent.Agent, *session.Config, error) {
		hub := toolhub.New(toolhub.Options{Store: agent.ToolStore{DB: db}})
		if err := hub.Register(&toolhub.Tool{Spec: session.ToolSpec{Name: "echo", Schema: json.RawMessage(`{"type":"object"}`)},
			Risk: toolhub.Read, Call: func(context.Context, *toolhub.Cx, json.RawMessage) (toolhub.Output, error) {
				*executed++
				return toolhub.Text("echoed"), nil
			}}); err != nil {
			return nil, nil, err
		}
		a := &agent.Agent{Store: db, SessionID: id, Model: &fakeModel{}, Hub: hub}
		return a, &session.Config{Model: "m", Tools: hub.Exposed(hub.SpecsFor(nil)), Policy: session.DefaultPolicy()}, nil
	}}
	return h, executed
}

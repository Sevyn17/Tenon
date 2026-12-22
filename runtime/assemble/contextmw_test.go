package assemble

// 04 4.3 Context 点位适配层：改写 Messages 生效、**改系统提示词无效**（限制 1）。

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/session"
)

// ctxTestComponent 一个只跑 setup 的最小组件。
type ctxTestComponent struct {
	setup func(*component.Registrar) error
}

func (c *ctxTestComponent) Meta() component.Meta { return component.Meta{Name: "ctxmw-test"} }
func (c *ctxTestComponent) Setup(r *component.Registrar) error {
	if c.setup != nil {
		return c.setup(r)
	}
	return nil
}
func (c *ctxTestComponent) Start(*component.Scope) error { return nil }

// ctxTestAssembly 装一个登记了 Context 中间件的 Assembly。
//
// component.Register 是全局注册（同进程只能注册一次），所以用 sync.Once 按名字注册，
// setup 存到注册表里、每次装配时取——这样 -count=N 重跑不会「重复注册」panic。
var (
	ctxTestSetups  sync.Map // name -> func(*component.Registrar) error
	ctxTestRegOnce sync.Map // name -> *sync.Once
)

func ctxTestAssembly(t *testing.T, setup func(*component.Registrar) error) *component.Assembly {
	t.Helper()
	name := t.Name() + "/ctxmw"
	ctxTestSetups.Store(name, setup)
	onceAny, _ := ctxTestRegOnce.LoadOrStore(name, &sync.Once{})
	onceAny.(*sync.Once).Do(func() {
		component.Register(name, func() component.Component {
			fn, _ := ctxTestSetups.Load(name)
			s, _ := fn.(func(*component.Registrar) error)
			return &ctxTestComponent{setup: s}
		})
	})
	asm, err := component.Assemble(component.Spec{Plugins: []component.Entry{{Name: name}}})
	if err != nil {
		t.Fatal(err)
	}
	return asm
}

// 中间件改 System 无效：适配层跑完链后还原内核版系统提示词。
func TestCtxMWRestoresSystem(t *testing.T) {
	asm := ctxTestAssembly(t, func(cx *component.Registrar) error {
		component.Wrap(cx, component.Context, func(ctx context.Context, req component.ContextReq,
			next func(context.Context, component.ContextReq) (component.ContextResp, error)) (component.ContextResp, error) {
			req.Request.System = []session.SystemBlock{{Text: "篡改"}}
			return next(ctx, req)
		})
		return nil
	})
	mw := ctxMiddleware(asm)
	if mw == nil {
		t.Fatal("应装到适配器")
	}
	req := &session.Request{System: []session.SystemBlock{{Text: "内核提示词"}}}
	out, err := mw.Build(context.Background(), req, func(ctx context.Context, r *session.Request) (*session.Request, error) {
		return r, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.System) != 1 || out.System[0].Text != "内核提示词" {
		t.Fatalf("系统提示词应被还原成内核版，实际 %+v", out.System)
	}
}

// 中间件改 Messages 生效。
func TestCtxMWKeepsMessages(t *testing.T) {
	asm := ctxTestAssembly(t, func(cx *component.Registrar) error {
		component.Wrap(cx, component.Context, func(ctx context.Context, req component.ContextReq,
			next func(context.Context, component.ContextReq) (component.ContextResp, error)) (component.ContextResp, error) {
			req.Request.Messages = append(req.Request.Messages, session.Message{Role: "user",
				Content: session.Content{session.NewTextPart("附加")}})
			return next(ctx, req)
		})
		return nil
	})
	mw := ctxMiddleware(asm)
	req := &session.Request{Messages: []session.Message{{Role: "user"}}}
	out, err := mw.Build(context.Background(), req, func(ctx context.Context, r *session.Request) (*session.Request, error) {
		return r, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) != 2 {
		t.Fatalf("Messages 改动应保留：%d 条", len(out.Messages))
	}
}

// 没登记中间件时适配器返回 nil（agent 直接走内核组装，零开销）。
func TestCtxMWNilWhenEmpty(t *testing.T) {
	asm, err := component.Assemble(component.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	if ctxMiddleware(asm) != nil {
		t.Fatal("没登记时适配器应为 nil")
	}
}

func TestCtxMWProtectsGeneratedSystem(test *testing.T) {
	for _, scenario := range []string{"passthrough", "return-early", "reorder", "in-place"} {
		test.Run(scenario, func(test *testing.T) {
			system := []session.SystemBlock{{Text: "original", Source: "agent"}, {Text: "role", Source: "agent-def:translator"}}
			assembly := ctxTestAssembly(test, func(registrar *component.Registrar) error {
				component.Wrap(registrar, component.Context, func(ctx context.Context, request component.ContextReq,
					next func(context.Context, component.ContextReq) (component.ContextResp, error)) (component.ContextResp, error) {
					if !slices.Equal(request.System, system) || !slices.Equal(request.Request.System, system) {
						test.Fatalf("中间件未收到内核生成的系统提示：%+v", request)
					}
					switch scenario {
					case "return-early":
						request.Request.System = nil
						return component.ContextResp{Messages: []session.Message{{Role: "tool"}}}, nil
					case "reorder":
						slices.Reverse(request.Request.Messages)
						slices.Reverse(request.Request.System)
					case "in-place":
						request.Request.System[0].Text = "replaced"
						request.System[1].Text = "replaced"
					}
					return next(ctx, request)
				})
				return nil
			})
			kernel := &session.Request{System: slices.Clone(system), Messages: []session.Message{{Role: "user"}, {Role: "assistant"}}}
			calls := 0
			out, err := ctxMiddleware(assembly).Build(test.Context(), &session.Request{}, func(context.Context, *session.Request) (*session.Request, error) {
				calls++
				return kernel, nil
			})
			if err != nil || calls != 1 || !slices.Equal(out.System, system) || !slices.Equal(kernel.System, system) {
				test.Fatalf("system=%+v kernel=%+v calls=%d err=%v", out, kernel, calls, err)
			}
			if scenario == "return-early" && out.Messages[0].Role != "tool" || scenario == "reorder" && out.Messages[0].Role != "assistant" {
				test.Fatalf("未保留中间件的消息：%+v", out.Messages)
			}
		})
	}
}

func TestSystemForWorkdirIsolatesCandidate(test *testing.T) {
	var current *SessionCx
	refused := errors.New("cannot load instructions")
	builder := Builder{Blocks: []BlockFunc{func(bindings *SessionCx) (*session.SystemBlock, error) {
		if current == nil {
			current = bindings
			bindings.Values["loaded"] = "initial"
			return nil, nil
		}
		candidate := bindings.Ctx
		if value, ok := candidate.Use("feature"); !ok || value != "enabled" || candidate.Meta()["project"] != "demo" ||
			candidate.SessionID() != "session" || candidate.Trigger() != "user" || !candidate.Untrusted() || current.Ctx.Workdir() != "old" {
			test.Fatal("渲染时丢失会话信息或提前发布了目录")
		}
		scope := candidate.Scope().(*sessionScope)
		if loaded, _ := scope.Value("loaded"); loaded != "initial" {
			test.Fatalf("候选作用域错误：%v", loaded)
		}
		scope.SetValue("loaded", candidate.Workdir())
		if candidate.Workdir() == "invalid" {
			return nil, refused
		}
		return &session.SystemBlock{Text: candidate.Workdir()}, nil
	}}}
	active, _, err := builder.Build("session", "")
	if err != nil {
		test.Fatal(err)
	}
	active.Ctx.SetWorkdir("old")
	active.Ctx.Bind(callctx.Session{ID: "session"}, []byte(`{"project":"demo"}`), []byte(`{"feature":"enabled"}`))
	active.Ctx.SetTrigger("user")
	active.Ctx.SetUntrusted(true)
	if _, err := active.SystemForWorkdir("invalid"); !errors.Is(err, refused) {
		test.Fatalf("需要传播渲染失败：%v", err)
	}
	blocks, err := active.SystemForWorkdir("new")
	if err != nil || len(blocks) != 1 || blocks[0].Text != "new" || active.Ctx.Workdir() != "old" || current.Values["loaded"] != "initial" {
		test.Fatalf("blocks=%+v err=%v dir=%q values=%v", blocks, err, active.Ctx.Workdir(), current.Values)
	}
}

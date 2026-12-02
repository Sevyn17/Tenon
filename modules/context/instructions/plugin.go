package instructions

// 插件登记（thin-kernel-plan §2.2）：AGENTS.md 系统块 + 嵌套指令 Transform 层（每会话一份，已装载集合属于本会话）。
// 工作目录按会话取（callctx，Mortise docs/89 §3.3）：会话换了目录（set_workdir）时本会话的 Instructions 重建，
// 系统块由内核在换目录后重算，下一回合用新目录的 AGENTS.md。

import (
	"context"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/session"
)

const valueKey = "instructions"

type plug struct{}

func init() { component.Register("instructions", func() component.Component { return &plug{} }) }

func (*plug) Meta() component.Meta {
	return component.Meta{Name: "instructions", Version: "0.1.0", Description: "Project instructions: add the project's AGENTS.md to the system prompt", Default: true, Effects: []string{component.EffectSystemPrompt, component.EffectRewriteResult}}
}

// valuer 会话作用域里存取值的最小接口（SessionCx.Values 与 component.SessionScope 共用同一张表）。
type valuer interface {
	Value(key string) (any, bool)
	SetValue(key string, v any)
}

type mapValues map[string]any

func (m mapValues) Value(k string) (any, bool) { v, ok := m[k]; return v, ok }
func (m mapValues) SetValue(k string, v any)   { m[k] = v }

// forDir 取本会话、目录 dir 的 Instructions；目录变了就新建一份（已装载集合属于旧目录，作废）。
func forDir(vs valuer, dir string, history func() (int, []*session.Entry)) *Instructions {
	if vs != nil {
		if v, ok := vs.Value(valueKey); ok {
			if in, ok := v.(*Instructions); ok && in.dir == dir {
				return in
			}
		}
	}
	in := NewInstructions(dir)
	in.History = history
	if vs != nil {
		vs.SetValue(valueKey, in)
	}
	return in
}

func (*plug) Setup(cx *component.Registrar) error {
	// 04 4.3.1：ToolCall 改写区（追加嵌套目录的项目指令，超时由中间件自己实现）。
	component.Wrap(cx, component.ToolCall, func(ctx context.Context, req component.ToolCallReq,
		next func(context.Context, component.ToolCallReq) (component.ToolCallResp, error)) (component.ToolCallResp, error) {
		var vs valuer
		var hist func() (int, []*session.Entry)
		if req.Scope != nil {
			vs, hist = req.Scope, req.Scope.History
		}
		return forDir(vs, req.Workdir, hist).Middleware()(ctx, req, next)
	})
	component.RegisterAt(cx, assemble.SystemBlock, "instructions", assemble.BlockEntry{Order: 10,
		Func: func(sc *assemble.SessionCx) (*session.SystemBlock, error) {
			var hist func() (int, []*session.Entry)
			if a := sc.Agent; a != nil {
				hist = func() (int, []*session.Entry) {
					snap := a.Committed()
					off := snap.Header.CompactionBase - snap.Base
					if off < 0 || off > len(snap.Entries) {
						off = 0
					}
					return snap.Header.CompactionBase, snap.Entries[off:]
				}
			}
			return forDir(mapValues(sc.Values), sc.Ctx.Workdir(), hist).Block()
		}})
	return nil
}

func (*plug) Start(*component.Scope) error { return nil }

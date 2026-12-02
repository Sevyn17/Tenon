package hooks

// 插件登记（thin-kernel-plan §2.2）：用户脚本钩子。
// 配置不自己读文件：从部署期配置来源（component.KeyLayers）按层取（18 方案第四节）。
// 只有用户层，不读工作目录里的钩子（docs/89 K1）。产品经 ServiceExtraHooks 额外交来的钩子排在用户层之后。
// 前置钩子是 Guard（排在权限之后：被拒的调用不触发钩子），后置钩子是 Transform（只处理执行成功的结果）。

import (
	"context"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// ServiceExtraHooks 可选注入：产品在装配时额外交来的钩子（[]Hook，命令里的占位已由产品替换好）。
// 校验同配置文件；一律按第三方来源处理（子进程环境去掉密钥类变量）。产品用它接插件包里的 [[hook]]。
const ServiceExtraHooks = "service:hooks.extra"

type plug struct{ r *Runner }

func init() { component.Register("hooks", func() component.Component { return &plug{} }) }

func (*plug) Meta() component.Meta {
	return component.Meta{Name: "hooks", Version: "0.1.0", Description: "Hooks: run user scripts before and after tool calls and at turn end", Effects: []string{component.EffectExec, component.EffectRewriteResult},
		Requires: []string{assemble.ServiceWorkdir, assemble.ServiceUI, component.KeyLayers.Maybe(), toolhub.KeySandbox.Maybe(), "?" + ServiceExtraHooks},
		// service:hooks 只用来排装配顺序：文件检查点可选依赖它，于是在 hooks 之后登记中间件、包在外层（docs/50 M9）。
		Provides: []string{"service:hooks"}}
}

func (p *plug) Setup(cx *component.Registrar) error {
	root, err := component.Use[string](cx, assemble.ServiceWorkdir)
	if err != nil {
		return err
	}
	ui, err := component.Use[assemble.UI](cx, assemble.ServiceUI)
	if err != nil {
		return err
	}
	var cs []Config
	src, ok, err := component.GetOptional(cx, component.KeyLayers)
	if err != nil {
		return err
	}
	if ok {
		layers, err := src.Layers(context.Background())
		if err != nil {
			return err
		}
		for _, l := range layers {
			var c Config
			if err := component.DecodeValue(l.File("hooks"), &c); err != nil {
				return err
			}
			if err := checkHooks(c.Hook); err != nil {
				return err
			}
			// 脱敏跟来源走，不跟层的位置走：用户来源给宿主环境，其余来源不给密钥。
			if l.Origin != component.OriginUser {
				for i := range c.Hook {
					c.Hook[i].scrub = true
				}
			}
			cs = append(cs, c)
		}
	}
	// 产品额外交来的钩子（ServiceExtraHooks，如插件包里的）：排在用户级之后，按第三方来源脱敏。
	extra, _, err := component.UseOptional[[]Hook](cx, ServiceExtraHooks)
	if err != nil {
		return err
	}
	if len(extra) > 0 {
		c := Config{Hook: append([]Hook(nil), extra...)}
		if err := checkHooks(c.Hook); err != nil {
			return err
		}
		for i := range c.Hook {
			c.Hook[i].scrub = true
		}
		cs = append(cs, c)
	}
	r := New(Merge(cs...), root, func(s string) { ui.Warn("钩子", s) })
	p.r = r
	// 钩子命令放进沙箱（缺省 workspace-write，按条可改）；无沙箱插件时照常执行。
	if sb, ok, err := component.GetOptional(cx, toolhub.KeySandbox); err != nil {
		return err
	} else if ok {
		r.Confine = sb.Apply
	}
	// 04 4.3.1：不再登记「会话层」，改成 ToolCall 改写区的中间件（pre 阻止 / post 追加反馈）。
	for _, mw := range r.Middlewares() {
		component.Wrap(cx, component.ToolCall, mw)
	}
	component.RegisterAt(cx, assemble.AfterTurn, "hooks", assemble.AfterTurnFunc(r.AfterTurn))
	return cx.Provide("hooks", r)
}

// Start 关闭时等异步的 stop 钩子跑完（审查 P1-30）。
func (p *plug) Start(sc *component.Scope) error {
	sc.OnClose(func(context.Context) error {
		if p.r != nil {
			p.r.Wait()
		}
		return nil
	})
	return nil
}

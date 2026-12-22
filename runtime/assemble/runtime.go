// Package assemble 按登记的会话贡献构造会话 agent（thin-kernel-plan S2）。
//
// 会话构造（建 hub、登记工具、叠层、拼系统块）原来写在 cmd/tenon 的 mk() 里；
// 现在由这里统一完成，工具、层、系统块都以“每会话贡献函数”登记，
// 后续由插件管理器的 session_tools / 会话层 / system_block 点位填入。
package assemble

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/inject"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// SessionCx 构造一个会话时贡献函数拿到的上下文。
type SessionCx struct {
	ID    string
	Hub   *toolhub.Hub
	Agent *agent.Agent
	// Ctx 本次会话的调用上下文（工具与层在调用时通过 toolhub.Cx.Ctx 拿到它）。
	Ctx *callctx.Ctx
	// Def 本会话的智能体定义（T1b-2c）；nil = 无定义会话（用户直接新建的顶层会话）。
	Def *sessioncfg.Config
	// Values 同一会话内贡献函数之间共享的状态（如指令层与指令系统块共用一份已装载集合）。
	Values map[string]any
}

// ToolSet 装配期登记好的一组工具；BlockFunc 每会话系统块（nil 跳过）；HooksFunc 每会话钩子。
//
// 04 4.3.1：原 LayerFunc（每会话取一组 toolhub.Layer）已删——层被 ToolCall 中间件与判定区取代，
// 「每会话一次」的需求由 InitFunc（SessionInit 点位）承担。
type (
	ToolSet struct {
		Tools   func() []*toolhub.Tool
		Visible func(*SessionCx) bool // 可空 = 所有会话都要
	}
	BlockFunc func(*SessionCx) (*session.SystemBlock, error)
	HooksFunc func(*SessionCx) agent.Hooks
)

// Builder 会话构造器。Tools / Inits / Blocks 按登记顺序生效：工具顺序即暴露顺序。
type Builder struct {
	DB        store.Store
	Artifacts toolhub.Artifacts
	Models    *modelhub.Hub
	Model     string
	Compactor agent.Compactor // 可空
	// ContextMW 上下文组装中间件（04 4.3 Context 点位），可空。
	ContextMW agent.ContextMiddleware
	// ModelMW 模型请求中间件（04 4.3 ModelCall 点位），可空。
	ModelMW agent.ModelCallMiddleware
	// Policy 新会话策略（每次调用取一份）。
	Policy func() session.Policy
	// Kernel [kernel] 节（工具缺省超时 / 确认截止 / 工件阈值）；nil = 内核缺省。
	Kernel *Kernel

	Tools []ToolSet
	Inits []InitFunc
	// ToolCallMW ToolCall 中间件（04 4.3.2 改写层），装配期由 Assembly 转成 toolhub.Transform，装在最外层。
	ToolCallMW []toolhub.Transform
	Blocks     []BlockFunc
	Hooks      HooksFunc // 可空
	// Items 权限项声明（装配级，见 PointPermItems）：每个会话的 hub 先登记注册表，再登记工具。
	Items []toolhub.Item
	// Definitions 会话配置的唯一来源（docs/89 §1.5 Resolver）；nil = 会话不带配置（也没有可解析的配置名）。
	Definitions sessioncfg.Resolver
	// Statuses 状态提交登记（框架设计 12.5）：每次调模型前由 agent 收集变化的片段。
	Statuses []inject.Reg
	// PointGuards 判定区（component.WrapGuard 登记的规则）：点位名 → 该点位的判定链。
	// 04 4.3.2：与 Guards 并存——Guards 是内核守卫（GuardRule），PointGuards 是组件扩展点。
	PointGuards func(ctx context.Context, req component.ToolCallReq) (component.Verdict, string)
}

// modelFor 会话用的模型：定义写了 model 就用它（经目录解析校验，写错即报错），否则用全局缺省。
// 原先一律用全局模型，定义里的 model 不生效（2026-11-04 审查 P0-3）。
func (b *Builder) modelFor(def *sessioncfg.Config) (string, error) {
	if def == nil || def.Model == "" {
		return b.Model, nil
	}
	if b.Models != nil {
		if _, err := b.Models.Catalog().Resolve(def.Model); err != nil {
			return "", fmt.Errorf("runtime: 定义 %s 的模型 %q：%w", def.Name, def.Model, err)
		}
	}
	return def.Model, nil
}

// Build 构造会话 id 的 agent 与新会话配置。
//
// defName 是要用的定义名（空 = 无定义；恢复已有会话时从会话行 meta 里取，见 loadDefinition）。
// 会话彼此独立（docs/89 §1.2）：能用哪些工具只由配置白名单决定，内核不按会话关系收窄。
func (b *Builder) Build(id, defName string) (*agent.Agent, *session.Config, error) {
	def, ref, err := b.loadDefinition(id, defName)
	if err != nil {
		return nil, nil, err
	}
	// 调用上下文：会话身份在 agent.Open 时由会话行填全（runtime/agent/ctx.go）。
	kctx := callctx.New(callctx.Options{Tenant: store.Tenant, SessionID: id})
	a := &agent.Agent{Store: b.DB, SessionID: id, Ctx: kctx,
		Model: &modelhub.Session{Hub: b.Models, SessionKey: "tenon-" + id}}
	a.Cfg, a.CfgRef = def, ref
	a.Statuses = b.Statuses
	if b.ContextMW != nil {
		a.ContextMW = b.ContextMW
	}
	if b.ModelMW != nil {
		a.ModelMW = b.ModelMW
	}
	if b.Compactor != nil {
		a.Compactor = b.Compactor
	}
	ho := toolhub.Options{Store: agent.ToolStore{DB: b.DB}, Artifacts: b.Artifacts, OnSpan: a.HubSpan, OnProgress: a.HubProgress}
	if b.Kernel != nil {
		th := b.Kernel.Thresholds
		ho.Thresholds, ho.ToolTimeout, ho.ConfirmDeadline = &th, b.Kernel.ToolTimeout, b.Kernel.ConfirmDeadline
	}
	hub := toolhub.New(ho)
	if ms, ok := a.Model.(*modelhub.Session); ok && b.Artifacts != nil {
		ms.Media = hub.ReadArtifact // 工具结果里的图片按工件引用取回，发给支持图片的模型
	}
	cx := &SessionCx{ID: id, Hub: hub, Agent: a, Values: map[string]any{}, Ctx: kctx, Def: def}
	// 04 4.3.1：把会话作用域挂到 kctx，中间件经 ToolCallReq.Scope 拿到「每会话一份」的状态。
	kctx.SetScope(&sessionScope{cx: cx})
	for _, it := range b.Items {
		if err := hub.RegisterItem(it); err != nil {
			return nil, nil, err
		}
	}
	for _, set := range b.Tools {
		if set.Visible != nil && !set.Visible(cx) {
			continue
		}
		if set.Tools == nil {
			continue
		}
		for _, t := range set.Tools() {
			if err := hub.Register(t); err != nil {
				return nil, nil, fmt.Errorf("runtime: 登记工具 %s：%w", t.Spec.Name, err)
			}
		}
	}
	// 会话初始化（04 4.3.1）：原来「每会话取一组层」的入口，现在只做初始化
	// （如 permission/sandbox 给本会话的 Hub 设 Authorizer）。层已由 ToolCall 中间件取代。
	for _, f := range b.Inits {
		if err := f(cx); err != nil {
			return nil, nil, err
		}
	}
	// ToolCall 中间件（04 4.3）：装在最外层——先于守卫跑，但它改写后的 args 仍会交给内层守卫重判
	// （「不能绕过守卫」）。中间件可短路（Denied → 不执行工具）。
	for _, t := range b.ToolCallMW {
		hub.PrependTransform(t)
	}
	// 判定区（04 4.3.2，component.WrapGuard 登记）：组件在 ToolCall 点位上登记的准入判定。
	// 必须接线，否则 WrapGuard 登记了却永不执行（安全防护静默失效）。
	if b.PointGuards != nil {
		hub.AddGate(toolhub.Gate{Name: "component-guardpoint",
			Check: func(ctx context.Context, cx *toolhub.Cx, args json.RawMessage) (toolhub.Verdict, string) {
				req := component.ToolCallReq{Tool: toolNameOf(cx), Args: args}
				if cx != nil {
					req.SessionID = cx.SessionID
					req.CallID = cx.CallID
					if cx.Tool != nil {
						req.Risk = cx.Tool.Risk
						req.Attrs = cx.Tool.Attrs
					}
				}
				v, why := b.PointGuards(ctx, req)
				switch v {
				case component.Deny:
					return toolhub.VerdictDeny, why
				case component.Allow:
					return toolhub.VerdictAllow, ""
				default:
					return toolhub.VerdictAbstain, ""
				}
			}})
	}
	if !hub.Authorized() { // 没装权限组件：用内核缺省授权判定者（有副作用的工具一律询问，P0-7）
		hub.AddAuthorizer(toolhub.DefaultAuthorizer())
	}
	if err := hub.Validate(); err != nil {
		return nil, nil, err
	}
	allow, err := defTools(def, hub.Names())
	if err != nil {
		return nil, nil, err
	}
	ts := hub.SpecsFor(allow)
	a.Hub, a.Toolset = hub, ts
	if b.Hooks != nil {
		a.Hooks = b.Hooks(cx)
	}
	pol := session.DefaultPolicy()
	if b.Kernel != nil {
		pol = b.Kernel.Policy
	}
	if b.Policy != nil {
		pol = b.Policy()
	}
	model, err := b.modelFor(def)
	if err != nil {
		return nil, nil, err
	}
	cfg := &session.Config{Model: model, Tools: hub.Exposed(ts), Policy: pol}
	if def != nil && def.Reasoning != "" { // 配置给的推理强度（docs/89 §3.1）
		r := def.Reasoning
		cfg.Params.Reasoning = &r
	}
	sys, err := b.system(cx)
	if err != nil {
		return nil, nil, err
	}
	cfg.System = sys
	// 工作目录在会话打开后才知道、回合之间还会换（docs/89 §3.3）：内核按 Ctx 当前目录重算系统块。
	a.RefreshSystem = func() ([]session.SystemBlock, error) { return b.system(cx) }
	a.SystemForWorkdir = func(dir string) ([]session.SystemBlock, error) {
		candidate := *cx
		candidate.Ctx = cx.Ctx.WithWorkdir(dir)
		candidate.Values = maps.Clone(cx.Values)
		candidate.Ctx.SetScope(&sessionScope{cx: &candidate})
		return b.system(&candidate)
	}
	return a, cfg, nil
}

// system 按登记顺序拼本会话的系统块（组件从 sc.Ctx.Workdir() 取工作目录）。
func (b *Builder) system(cx *SessionCx) ([]session.SystemBlock, error) {
	var out []session.SystemBlock
	position := 0
	for _, f := range b.Blocks {
		blk, err := f(cx)
		if err != nil {
			return nil, err
		}
		if blk != nil {
			out = append(out, *blk)
			if blk.Source == "agent" {
				position = len(out)
			}
		}
	}
	if def := cx.Def; def != nil && def.Prompt != "" {
		out = slices.Insert(out, position, session.SystemBlock{Text: def.Prompt, Source: "agent-def:" + def.Name})
	}
	return out, nil
}

// defTools 把定义的 tools 白名单（支持 `*` / `?` 通配，03 3.2）展开成本会话的可用工具集合
// （08 8.3：有效权限 = tools ∩ [use.permission] ∩ caps …，这里是第一项）。
// 定义为 nil 或没写 tools 时返回 nil = 不收窄。写了却一项都没匹配到任何已登记工具时报错——
// 多半是拼错了名字，悄悄给一个空工具集只会让问题更难查。
func defTools(def *sessioncfg.Config, registered []string) ([]string, error) {
	if def == nil || len(def.Tools) == 0 {
		return nil, nil
	}
	out := []string{}
	seen := map[string]bool{}
	var unmatched []string
	for _, pat := range def.Tools {
		hit := false
		for _, n := range registered {
			ok, err := path.Match(pat, n)
			if err != nil {
				return nil, fmt.Errorf("runtime: 定义 %s 的 tools 项 %q 不合法：%w", def.Name, pat, err)
			}
			if ok {
				hit = true
				if !seen[n] {
					seen[n] = true
					out = append(out, n)
				}
			}
		}
		if !hit {
			unmatched = append(unmatched, pat)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("runtime: 定义 %s 的 tools 没有匹配到任何已登记工具：%s", def.Name, strings.Join(unmatched, "、"))
	}
	return out, nil
}

// loadDefinition 取会话要用的配置（docs/89 §3.1：配置只经 Resolver，内核不读多层配置）。
//
//   - 显式给了名字（子智能体 / 工作组成员由宿主按内置模板名传入）就用它；
//   - 名字为空且会话已存在时用会话行里记的配置名（重开会话还是同一个角色）；
//   - 都没有 → 无配置会话，返回 nil。
//
// 返回配置与 Resolver 给的配置引用（新会话原样存成 config_ref）。
func (b *Builder) loadDefinition(id, name string) (*sessioncfg.Config, string, error) {
	if b.Definitions == nil {
		if name == "" {
			return nil, "", nil
		}
		return nil, "", fmt.Errorf("runtime: 未配置 Resolver，无法取配置 %s", name)
	}
	if name == "" {
		if b.DB == nil {
			return nil, "", nil
		}
		l, err := host.LoadHead(context.Background(), b.DB, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, "", nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("runtime: 读会话 %s 的配置名：%w", id, err)
		}
		if name = l.Meta.AgentID; name == "" {
			return nil, "", nil
		}
	}
	cfg, ref, err := b.Definitions.Resolve(context.Background(), name)
	if err != nil {
		return nil, "", fmt.Errorf("runtime: 会话 %s 的配置 %s：%w", id, name, err)
	}
	if cfg.Name == "" {
		cfg.Name = name
	}
	return &cfg, ref, nil
}

// toolNameOf 取本次调用的工具名（cx.Tool 可能为空）。
func toolNameOf(cx *toolhub.Cx) string {
	if cx == nil || cx.Tool == nil {
		return ""
	}
	return cx.Tool.Spec.Name
}

// sessionScope 把 SessionCx 适配成 component.SessionScope（04 4.3.1）。
//
// 中间件是全局单例，不能存会话状态；需要「每会话一份」时经 ToolCallReq.Scope 拿它。
type sessionScope struct{ cx *SessionCx }

func (s *sessionScope) ID() string { return s.cx.ID }

func (s *sessionScope) Value(key string) (any, bool) {
	v, ok := s.cx.Values[key]
	return v, ok
}

func (s *sessionScope) SetValue(key string, v any) { s.cx.Values[key] = v }

func (s *sessionScope) History() (int, []*session.Entry) {
	if s.cx.Agent == nil {
		return 0, nil
	}
	snap := s.cx.Agent.Committed()
	off := snap.Header.CompactionBase - snap.Base
	if off < 0 || off > len(snap.Entries) {
		off = 0
	}
	return snap.Header.CompactionBase, snap.Entries[off:]
}

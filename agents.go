package tenon

// 智能体（会话配置）的外观（计划/08 3.1）：在代码里写配置，不给名字时按"缺省智能体"规则选（计划/08 第五节第 2 条）。
//
// 内核取配置只经 sessioncfg.Resolver（Mortise docs/89 §3.1）：WithAgent 写死的配置、WithAgents 给的 Resolver、
// 组件模板、内置缺省按这个顺序合成一条链，先问到的为准。定义包格式、副本、版本都归产品。

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/ext"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// Agent 一个会话配置（智能体）。
type Agent struct {
	Name        string // 配置名：Ask / NewSession 用它
	Description string
	Prompt      string // 系统提示词
	Model       string // 模型名或别名；空 = 应用的缺省模型
	// Tools 能用的工具名（支持 * 与 ? 通配）；空 = 不限（所有显露给会话的工具都能用）。
	Tools []string
	// Use 组件的使用配置，键是组件名（如 "permission": {"mode": "read-only"}），原样交给组件，内核不叠加。
	Use map[string]map[string]any
}

func (a Agent) config() sessioncfg.Config {
	return sessioncfg.Config{Name: a.Name, Description: a.Description, Prompt: a.Prompt, Model: a.Model,
		Tools: a.Tools, Use: a.Use}
}

// DefaultAgent 内置缺省智能体的名字：应用一个配置都没给时，不带名字的 Ask / NewSession 用它。
// 它只带 WithTools 加的工具和只读的内置工具，不带跑命令、写文件这类会改东西的工具——要用它们，写一个配置列出来。
const DefaultAgent = "default"

const defaultPrompt = "你是一个乐于助人的助手。需要时调用可用的工具，回答简洁准确。"

// WithAgent 在代码里写会话配置（同名报错）。
func WithAgent(as ...Agent) Option {
	return func(c *config) error {
		for _, a := range as {
			if strings.TrimSpace(a.Name) == "" {
				return fmt.Errorf("%w: WithAgent 的 Name 为空", ErrInvalid)
			}
			if !sessioncfg.ValidName(a.Name) {
				return fmt.Errorf("%w: WithAgent 的 Name %q 不合法", ErrInvalid, a.Name)
			}
			c.inline = append(c.inline, a)
		}
		return nil
	}
}

// WithDefaultAgent 不带名字的 Ask / NewSession 用哪个配置（应用给了多个配置或 WithAgents 时用）。
func WithDefaultAgent(name string) Option {
	return func(c *config) error {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("%w: WithDefaultAgent 的名字为空", ErrInvalid)
		}
		c.defaultAgent = name
		return nil
	}
}

// inlineConfigs WithAgent 给的配置；同名报错。
func inlineConfigs(as []Agent) (sessioncfg.Static, error) {
	out := sessioncfg.Static{}
	for _, a := range as {
		if _, dup := out[a.Name]; dup {
			return nil, fmt.Errorf("%w: WithAgent 里配置 %s 重复", ErrInvalid, a.Name)
		}
		out[a.Name] = a.config()
	}
	return out, nil
}

// appAgentNames WithAgent 给的配置名，排好序（WithAgents 的 Resolver 列不出名字，不算在内）。
func (a *App) appAgentNames() []string {
	out := a.inlineDefs.Names()
	sort.Strings(out)
	return out
}

// resolveAgent 不带名字时选配置：WithDefaultAgent 指定的 → 只有一个 WithAgent 配置就用它 →
// 什么都没给用内置缺省 → 其余情况报错（要给名字）。
func (a *App) resolveAgent(_ context.Context, name string) (string, error) {
	if strings.TrimSpace(name) != "" {
		return name, nil
	}
	if a.defaultAgent != "" {
		return a.defaultAgent, nil
	}
	names := a.appAgentNames()
	switch {
	case len(names) == 0 && !a.hasAppResolvers:
		return DefaultAgent, nil
	case len(names) == 1 && !a.hasAppResolvers:
		return names[0], nil
	case len(names) == 0:
		return "", fmt.Errorf("%w: 用了 WithAgents，要给名字或用 WithDefaultAgent 指定", ErrInvalid)
	}
	return "", fmt.Errorf("%w: 有 %d 个智能体配置（%s），要给名字或用 WithDefaultAgent 指定", ErrInvalid, len(names), strings.Join(names, "、"))
}

// putDefaultAgent 应用一个配置都没给时登记内置缺省智能体（Start 里、组件启动之后：工具这时才齐）。
func (a *App) putDefaultAgent(_ context.Context) error {
	if len(a.appAgentNames()) > 0 || a.hasAppResolvers {
		return nil
	}
	var tools []string
	seen := map[string]bool{}
	add := func(n string) {
		if n != "" && !seen[n] {
			seen[n] = true
			tools = append(tools, n)
		}
	}
	for _, t := range a.appToolNames {
		add(t)
	}
	for _, it := range a.asm.Items(assemble.PointSessionTools) {
		e, ok := it.Impl.(assemble.ToolsEntry)
		if !ok || e.Tools == nil || e.Visible != nil { // 按会话决定显露的（委派、工作组）不进缺省
			continue
		}
		for _, t := range e.Tools() {
			if t != nil && t.Risk == toolhub.Read {
				add(t.Spec.Name)
			}
		}
	}
	def := Agent{Name: DefaultAgent, Description: "内置缺省智能体：只带应用的工具与只读工具", Prompt: defaultPrompt, Tools: tools}
	if len(tools) == 0 {
		// 白名单为空在配置里等于"不限"。没有可给的工具时，装了权限组件就把它压到只读档位，
		// 免得剩下的写文件、跑命令类工具被缺省智能体拿到。
		if _, ok := a.asm.Value(ext.ServicePermission); ok {
			def.Use = map[string]map[string]any{"permission": {"mode": "read-only"}}
		}
	}
	a.builtinDefs[DefaultAgent] = def.config()
	return nil
}

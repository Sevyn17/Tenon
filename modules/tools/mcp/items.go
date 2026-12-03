package mcp

// 权限项声明（06 - 工具权限设计方案 §9.3）。
//
// MCP 的工具是启动时从服务端拉回来的，数量和名字都由服务端决定，所以权限项按“服务”一个，
// 类型是匹配型，匹配对象就是模型侧工具名 mcp__<服务>__<工具>（§9.12：规则里 server 段不许带
// 通配，否则会把以后新装的服务一并放行）。
//
// 取值写在档位的规则表里（内置档位用 "mcp.*" 缺省询问）。服务的 trust 字段让它借用另一项的取值：
// readonly → 同 fs.read，trusted → 同 fs.write（toolhub.Item.Same，只许一跳）；缺省 ask 按 mcp.* 规则。

import (
	"encoding/json"
	"strings"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// ItemID 某个 MCP 服务的权限项 id。
func ItemID(server string) string { return "mcp." + server }

// 借用取值的权限项（与 fs 插件的项 id 相同；mcp 不 import fs）。
const (
	sameRead  = "fs.read"
	sameWrite = "fs.write"
)

// Items 本插件声明的权限项：每个配置里的服务一项。
func Items(cfg Config) []toolhub.Item {
	out := make([]toolhub.Item, 0, len(cfg.Server))
	for _, sv := range cfg.Server {
		class, same := toolhub.EffectExternal, ""
		switch sv.Trust {
		case TrustReadonly:
			class, same = toolhub.EffectRead, sameRead
		case TrustTrusted:
			class, same = toolhub.EffectWrite, sameWrite
		}
		out = append(out, toolhub.Item{
			ID:      ItemID(sv.Name),
			Title:   "MCP 服务 " + sv.Name,
			Type:    toolhub.ItemMatch,
			Class:   class,
			Bounded: true,
			Same:    same,
			Subject: func(tool string, _ json.RawMessage) ([]string, error) {
				if tool == "" {
					return nil, nil
				}
				return []string{strings.ToLower(tool)}, nil
			},
		})
	}
	return out
}

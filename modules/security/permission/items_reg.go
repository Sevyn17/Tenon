package permission

// 权限项注册表与档位标注（mode.list 的 label / widened、审批的会话规则）。完整取值表（mode.show）由产品按 ItemValue 自己拼（Mortise docs/89 K8）。

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// SetItems 记下装配汇总的权限项注册表（第一次构造会话时由权限层登记）。
func (s *Sessions) SetItems(items []toolhub.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = append([]toolhub.Item(nil), items...)
	}
}

// SetItemTools 并入“权限项 → 它管的工具名”（每次构造会话时登记；mode.show 用）。取并集：子会话的工具集
// 是收窄的，MCP 工具要等连接起来才有，只记第一个会话会漏。
func (s *Sessions) SetItemTools(m map[string][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.itemTools == nil {
		s.itemTools = map[string][]string{}
	}
	for id, ns := range m {
		cur := s.itemTools[id]
		for _, n := range ns {
			if !slices.Contains(cur, n) {
				cur = append(cur, n)
			}
		}
		sort.Strings(cur)
		s.itemTools[id] = cur
	}
}

// ItemTools 权限项 id 管的工具名（按名字排序；不需要授权的工具不在里面）。
func (s *Sessions) ItemTools(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.itemTools[id]...)
}

// itemTools 从会话的工具集算出每个权限项管哪些工具（NoAuth 工具不引用权限项，自然不出现）。
func itemTools(h *toolhub.Hub) map[string][]string {
	out := map[string][]string{}
	for _, n := range h.Names() {
		t, ok := h.Get(n)
		if !ok || t.NoAuth {
			continue
		}
		for _, it := range h.ItemsOf(t) {
			out[it.ID] = append(out[it.ID], n)
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// SetLookup 记下“工具名 → 权限项”的查询（第一次构造会话时登记；各会话工具集相同）。
func (s *Sessions) SetLookup(f func(tool string) []toolhub.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lookup == nil {
		s.lookup = f
	}
}

// SessionAllow “本次会话内都允许”要生成的规则（§9.8 + 两层控制停止线）：
// 去掉被权限项 NoSessionAllow 拦下的段（如启动器类命令）；blocked 是被拦下的段，
// 全部被拦下时 rules 为空，调用方应只批准本次。
func (s *Sessions) SessionAllow(tool string, args json.RawMessage) (rules []Rule, blocked []string) {
	s.mu.Lock()
	lk := s.lookup
	s.mu.Unlock()
	var stop []func(string) bool
	if lk != nil {
		for _, it := range lk(tool) {
			if it.NoSessionAllow != nil {
				stop = append(stop, it.NoSessionAllow)
			}
		}
	}
	for _, r := range SessionAllow(tool, args) {
		seg := strings.TrimSuffix(r.Pattern, ":*")
		bad := false
		for _, f := range stop {
			if seg != "" && f(seg) {
				bad = true
				break
			}
		}
		if bad {
			blocked = append(blocked, seg)
			continue
		}
		rules = append(rules, r)
	}
	return rules, blocked
}

// Items 权限项注册表（还没有会话构造过时为空）。
func (s *Sessions) Items() []toolhub.Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]toolhub.Item(nil), s.items...)
}

// Widened 自定义档位相对其 base 放宽的权限项 id（内置档位返回空）。
// 放宽 = 缺省取值比 base 的宽、去掉了 base 的目录外条件，或加了 allow 模式；没有 base 时与内置 ask 档位比。
func Widened(d *ModeDef, items []toolhub.Item) []string {
	if d == nil || d.Builtin {
		return nil
	}
	base := d.base
	if base == nil {
		base = builtinDef(Ask)
	}
	var out []string
	for _, it := range items {
		if it.Type == toolhub.ItemLevel {
			continue
		}
		cur, _ := ItemValue(d, it)
		was, _ := ItemValue(base, it)
		_, own := d.File.Items[it.ID]
		if cur.Default.Severity() < was.Default.Severity() || (was.Outside != "" && cur.Outside.Severity() < was.Outside.Severity()) ||
			(own && len(d.File.Items[it.ID].Allow) > 0) {
			out = append(out, it.ID)
		}
	}
	sort.Strings(out)
	return out
}

// Label 档位的显示名：自定义档位带基础档位与放宽清单，如
// "local（基于 workspace，放宽 2 项：shell.exec、web.fetch）"。
func Label(d *ModeDef, items []toolhub.Item) string {
	if d == nil {
		return ""
	}
	name := string(d.ID)
	if d.Title != "" && d.Title != name {
		name += " " + d.Title
	}
	if d.Builtin {
		return name
	}
	base := "无基础档位"
	if d.Base != "" {
		base = "基于 " + string(d.Base)
	}
	w := Widened(d, items)
	if len(w) == 0 {
		return fmt.Sprintf("%s（%s）", name, base)
	}
	return fmt.Sprintf("%s（%s，放宽 %d 项：%s）", name, base, len(w), strings.Join(w, "、"))
}

// Short 档位的简称（工具栏等窄处显示）：显示名与 id 不同时用显示名，否则用 id。
// 内置档位的显示名写在内置档位文件的 name 里。
func Short(d *ModeDef) string {
	if d == nil {
		return ""
	}
	if d.Title != "" && d.Title != string(d.ID) {
		return d.Title
	}
	return string(d.ID)
}

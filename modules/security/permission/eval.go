package permission

// 按权限项判定（Mortise docs/89 §3.6）。
//
// 每个工具声明它涉及的权限项（toolhub.Item），档位的规则表给每项取值；本次调用涉及的所有项逐项求值，
// 任一 deny 即拒、任一 ask 即问、全部 allow 才放行。
//
// 一项在档位里的取值按这个顺序找：规则表里的精确键 → 项声明了 Same 时取 Same 那一项的取值（只借缺省值与目录外取值，
// 不借模式清单；只许一跳，见 CheckItems）→ 规则表里最长的通配键 → 档位的缺省动作。

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// ItemValue 权限项在档位 d 下的取值，以及取值来源说明（界面与 CLI 的取值表用）。
func ItemValue(d *ModeDef, it toolhub.Item) (ItemSetting, string) {
	if s, ok := d.Items[it.ID]; ok {
		return fill(d, it, s), "档位 " + d.Title
	}
	if it.Same != "" {
		if s, key, ok := d.ItemOf(it.Same); ok {
			return fill(d, it, ItemSetting{Default: s.Default, Outside: s.Outside, Level: s.Level}),
				fmt.Sprintf("档位 %s（同 %s）", d.Title, key)
		}
	}
	if s, key, ok := d.ItemOf(it.ID); ok {
		return fill(d, it, s), fmt.Sprintf("档位 %s（%s）", d.Title, key)
	}
	return fill(d, it, ItemSetting{}), "档位 " + d.Title + " 缺省动作"
}

// fill 没写取值的字段按档位补齐：动作取档位缺省动作，级别取第一个级别。
func fill(d *ModeDef, it toolhub.Item, s ItemSetting) ItemSetting {
	if it.NeedsLevel() {
		if s.Level == "" && len(it.Levels) > 0 {
			s.Level = it.Levels[0]
		}
		return s
	}
	if s.Default == "" {
		s.Default = d.Default
	}
	return s
}

// CheckItems 装配期校验注册表：Same 只许一跳，指向的项必须已注册、不是 level 型、本身没有 Same。
func CheckItems(items []toolhub.Item) error {
	byID := map[string]toolhub.Item{}
	for _, it := range items {
		byID[it.ID] = it
	}
	var bad []string
	for _, it := range items {
		if it.Same == "" {
			continue
		}
		t, ok := byID[it.Same]
		switch {
		case it.NeedsLevel():
			bad = append(bad, fmt.Sprintf("%s（%s）是 level 型，不能写 Same", it.ID, it.Owner))
		case !ok:
			bad = append(bad, fmt.Sprintf("%s（%s）的 Same %s 没有注册", it.ID, it.Owner, it.Same))
		case t.Same != "":
			bad = append(bad, fmt.Sprintf("%s（%s）的 Same %s 自己还有 Same %s（只许一跳）", it.ID, it.Owner, it.Same, t.Same))
		case t.NeedsLevel():
			bad = append(bad, fmt.Sprintf("%s（%s）的 Same %s 是 level 型", it.ID, it.Owner, it.Same))
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("permission: 权限项声明不合法，拒绝启动：\n  %s", strings.Join(bad, "\n  "))
	}
	return nil
}

func toAction(a toolhub.ItemAction) Action {
	switch a {
	case toolhub.ActionAllow:
		return Allow
	case toolhub.ActionDeny:
		return Deny
	}
	return AskUser
}

func severity(a Action) int {
	switch a {
	case Allow:
		return 0
	case Deny:
		return 2
	}
	return 1
}

// evalItem 单项求值；level 型项不参与 allow/ask/deny（ok=false）。outside 是本次调用的"目录外"条件（why 是说明）。
func evalItem(d *ModeDef, it toolhub.Item, tool string, args json.RawMessage, outside bool, why string) (Decision, bool) {
	if it.Type == toolhub.ItemLevel {
		return Decision{}, false
	}
	det := func(act Action, sub, pat string) *toolhub.ReasonDetail {
		return &toolhub.ReasonDetail{Mode: string(d.ID), ModeLabel: d.Title, ModeBuiltin: d.Builtin, Item: it.ID, ItemTitle: it.Title,
			Action: string(act), Subject: sub, Pattern: pat}
	}
	s, _ := ItemValue(d, it)
	def := toAction(s.Default)
	// 目录外条件：取缺省值与 outside 里更严的那个（只影响未命中模式时的缺省值）。
	defWhy := ""
	if outside && s.Outside != "" {
		if o := toAction(s.Outside); severity(o) > severity(def) {
			def, defWhy = o, why
		}
	}
	reason := func(base string) string {
		if defWhy != "" {
			return defWhy
		}
		return base
	}
	if it.Type == toolhub.ItemSwitch {
		return Decision{Action: def, Reason: reason(fmt.Sprintf("档位 %s：%s → %s", d.Title, it.Title, def)), Detail: det(def, "", "")}, true
	}
	subs, err := it.Subject(tool, args)
	if err != nil {
		return Decision{Action: AskUser, Reason: fmt.Sprintf("%s：无法取出匹配对象（%v）", it.Title, err)}, true
	}
	if len(subs) == 0 {
		return Decision{Action: def, Reason: reason(fmt.Sprintf("档位 %s：%s → %s", d.Title, it.Title, def)), Detail: det(def, "", "")}, true
	}
	worst := Decision{Action: Allow}
	for _, sub := range subs {
		act, why, pat := def, reason(fmt.Sprintf("档位 %s：%s %q 未命中，按缺省 %s", d.Title, it.Title, sub, def)), ""
		if p, ok := matchAny(s.Deny, sub); ok {
			act, why, pat = Deny, fmt.Sprintf("档位 %s：%s %q 命中 deny %s", d.Title, it.Title, sub, p), p
		} else if p, ok := matchAny(s.Ask, sub); ok {
			act, why, pat = AskUser, fmt.Sprintf("档位 %s：%s %q 命中 ask %s", d.Title, it.Title, sub, p), p
		} else if p, ok := matchAny(s.Allow, sub); ok {
			act, why, pat = Allow, fmt.Sprintf("档位 %s：%s %q 命中 allow %s", d.Title, it.Title, sub, p), p
		}
		if severity(act) > severity(worst.Action) || worst.Reason == "" {
			worst = Decision{Action: act, Reason: why, Detail: det(act, sub, pat)}
		}
	}
	return worst, true
}

func matchAny(pats []string, s string) (string, bool) {
	for _, p := range pats {
		if Glob(p, s) {
			return p, true
		}
	}
	return "", false
}

// evalItems 本次调用涉及的所有项求值：任一 deny 拒，任一 ask 问，全 allow 放行。
// ok=false 表示工具没有参与判定的项（调用方按"未声明一律询问"处理）。
func evalItems(d *ModeDef, items []toolhub.Item, tool string, args json.RawMessage, outside bool, why string) (Decision, bool) {
	var out Decision
	any := false
	for _, it := range items {
		dec, ok := evalItem(d, it, tool, args, outside, why)
		if !ok {
			continue
		}
		if !any || severity(dec.Action) > severity(out.Action) {
			out = dec
		}
		any = true
	}
	return out, any
}

// Visible 工具在档位 d 下是否进模型工具列表：与参数无关地必然 deny 的工具不显露。
// 只看 switch 型取 deny、或 match 型缺省 deny 且没有 allow/ask 模式的项。
func Visible(d *ModeDef, t *toolhub.Tool, items []toolhub.Item) bool {
	if t == nil || t.NoAuth {
		return true
	}
	for _, it := range items {
		if it.Type == toolhub.ItemLevel {
			continue
		}
		s, _ := ItemValue(d, it)
		if s.Default != toolhub.ActionDeny {
			continue
		}
		if it.Type == toolhub.ItemSwitch || (len(s.Allow) == 0 && len(s.Ask) == 0) {
			return false
		}
	}
	return true
}

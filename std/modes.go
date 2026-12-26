package std

// 权限档位：permission 插件 → appapi.Modes（mode.list / get / set 与审批里的会话规则）。
// mode.show 与档位编辑由产品经扩展命令注册（Mortise docs/89 K8）。

import (
	"encoding/json"

	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/modules/security/permission"
)

// PermModes 用 permission 插件的会话服务实现 appapi.Modes。
type PermModes struct {
	P *permission.Sessions
}

var _ appapi.Modes = PermModes{}

func (m PermModes) List() []appapi.ModeInfo {
	items := m.P.Items()
	var out []appapi.ModeInfo
	for _, d := range m.P.Registry().List() {
		out = append(out, appapi.ModeInfo{ID: string(d.ID), Label: permission.Label(d, items), Short: permission.Short(d), Builtin: d.Builtin,
			Widened: permission.Widened(d, items), Description: d.Description})
	}
	return out
}

// DefaultMode 新会话的缺省档位（appapi.ModeDefaulter）：permissions.toml 的 mode 或强制档位。
func (m PermModes) DefaultMode() string { return string(m.P.DefaultMode()) }

var _ appapi.ModeDefaulter = PermModes{}

func (m PermModes) state(p permission.Policy) appapi.ModeState {
	return appapi.ModeState{Mode: string(p.Mode), Label: permission.Label(p.Def, m.P.Items()), Sandbox: string(p.SandboxOf("shell"))}
}

func (m PermModes) Get(id string) appapi.ModeState {
	return m.state(m.P.Policy(id))
}

// ModeView 与授权使用同一解析器；空 id 只取已提交快照。
func (m PermModes) ModeView(id, saved string) appapi.ModeState {
	// 直接编辑文件后，查询可能早于下一次工具调用。读取失败时只保留选择标识。
	err := m.P.Reload()
	st := m.state(m.P.ModeView(id, saved))
	if err != nil {
		st.Label, st.Sandbox = "权限模板无法核实，暂停执行", ""
	}
	return st
}

func (m PermModes) Set(id, mode string) (appapi.ModeState, error) {
	if err := m.P.Reload(); err != nil {
		return appapi.ModeState{}, err
	}
	_, ok := m.P.Registry().Get(permission.Mode(mode))
	if !ok {
		return appapi.ModeState{}, appapi.Errorf(appapi.CodeNotFound, "没有档位 %q", mode)
	}
	if err := m.P.SetMode(id, permission.Mode(mode)); err != nil {
		return appapi.ModeState{}, err
	}
	// 写入命令携带本次已验证的选择，不能再从并发可变的缓存取命令参数。
	return m.state(m.P.ModeView("", mode)), nil
}

func (m PermModes) Notice(id string) string { return m.P.Notice(id) }

// NoticeOf 档位变化提示带稳定键（appapi.ModeNoticer）。
func (m PermModes) NoticeOf(id string) (string, map[string]string, string) {
	n := m.P.NoticeOf(id)
	return n.Key, n.Args, n.Text
}

func (m PermModes) SessionRules(id string) []string { return m.P.SessionRules(id) }

func (m PermModes) SessionAllow(tool string, args json.RawMessage) (rules, blocked []string) {
	rs, blocked := m.P.SessionAllow(tool, args)
	for _, r := range rs {
		rules = append(rules, r.String())
	}
	return rules, blocked
}

func (m PermModes) AllowForSession(id, tool string, args json.RawMessage) (added, all []string) {
	rs, _ := m.P.SessionAllow(tool, args)
	for _, r := range rs {
		all = m.P.AllowForSession(id, r)
		added = append(added, r.String())
	}
	if all == nil { // 没生成规则：持久化时保留已有规则
		all = m.P.SessionRules(id)
	}
	return added, all
}

func (PermModes) ExtKeys() (mode, rules string) { return permission.ExtMode, permission.ExtRules }

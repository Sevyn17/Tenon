package apphost

// plugins.set 的文件侧（appapi.Profiles）：只有用户层 ~/.tenon/profile.toml（不读工作目录里的 profile，docs/89 K1）。
// 只改这一层；-profile 指定的文件与插件包不动（它们在叠加顺序里各有位置，界面改不到时 pending 会显示出来）。

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/Sevyn17/tenon/adapters/profile"
	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
)

// Profiles 实现 appapi.Profiles。
type Profiles struct {
	Base  string // 产品内置 profile 原文（空 = DefaultProfileTOML）
	Extra string // -profile
	// Layers 产品配置层（Contrib.Layers）：Reload 按同一套叠加重读，pending 才不会把它们算成改动。
	Layers []Layer
}

func (p Profiles) path(scope string) (string, error) {
	switch scope {
	case "user":
		h := Home()
		if h == "" {
			return "", fmt.Errorf("取不到用户目录（可设 %s）", appid.EnvName("HOME"))
		}
		return filepath.Join(h, "profile.toml"), nil
	}
	return "", fmt.Errorf("未知 scope %q", scope)
}

// Scopes 只有用户层。
func (p Profiles) Scopes() []wire.ProfileScope {
	var out []wire.ProfileScope
	for _, s := range []string{"user"} {
		path, err := p.path(s)
		if err != nil {
			out = append(out, wire.ProfileScope{Scope: s, Reason: err.Error()})
			continue
		}
		rev, err := profile.Revision(path)
		sc := wire.ProfileScope{Scope: s, Path: path, Revision: rev, Writable: err == nil}
		if err != nil {
			sc.Reason = err.Error()
		}
		out = append(out, sc)
	}
	return out
}

func (p Profiles) Edit(scope string, e component.PluginEdit, ifRevision *string) (string, error) {
	path, err := p.path(scope)
	if err != nil {
		return "", err
	}
	if e.Enabled != nil && !*e.Enabled && providesDB(e.Name) { // 存储不锁定是哪个插件，但不能一个都不剩
		cur, err := p.Reload()
		if err != nil {
			return "", err
		}
		left := false
		for _, st := range cur.States() {
			left = left || (st.On && st.Name != e.Name && providesDB(st.Name))
		}
		if !left {
			return "", appapi.Errorf(wire.CodeInvalid, "关掉 %s 就没有存储组件了：先开另一个提供 %s 的插件", e.Name, assemble.ServiceDB)
		}
	}
	return profile.Edit(path, e, ifRevision)
}

// providesDB 插件是否提供会话存储（service:db）。
func providesDB(name string) bool {
	m, ok := component.MetaOf(name)
	return ok && slices.Contains(m.Provides, assemble.ServiceDB)
}

// Reload 与启动时同一套叠加（LoadProfiles）。
func (p Profiles) Reload() (*component.Profile, error) {
	q, _, err := LoadProfiles(p.Base, p.Extra, p.Layers...)
	return q, err
}

// ReservedKeys 保留配置键（插件名 → 键）：只能写在用户级配置里，见 ReserveKeys。
func (p Profiles) ReservedKeys() map[string][]string {
	return reservedAll()
}

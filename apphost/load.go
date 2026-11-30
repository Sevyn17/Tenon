// Package apphost 是框架的进程宿主：加载 profile 与插件包、装配 Runtime 并起 web / CLI 服务。
// 产品（CLI、桌面端）经它启动，不直接碰内核。
//
// 只读用户层与全局配置：不读工作目录里的任何项目配置（profile、插件包、权限、钩子、技能、MCP），
// 也没有项目信任（docs/89 K1）。
package apphost

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Sevyn17/tenon/adapters/plugins"
	"github.com/Sevyn17/tenon/adapters/profile"
	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/pkgs"
)

//go:embed profile.toml
var defaultProfileTOML string

// DefaultProfileTOML 框架缺省的 base profile 原文（只写强制插件）。产品有自己的内置 profile 时
// 经 Flags.BaseProfile / LoadAll 的 base 传入，代替它。
func DefaultProfileTOML() string { return defaultProfileTOML }

// Home 用户级目录：$<前缀>_HOME，缺省 ~/<数据目录>（应用身份见 tenon.SetAppID，缺省 $TENON_HOME、~/.tenon）；取不到返回空。
func Home() string { return appid.Home() }

// PackageNotices 插件包带了内容、但负责的内置插件没开时的提示（插件包不替用户开插件）。
func PackageNotices(p *component.Profile, ps []*pkgs.Package) []string {
	on := map[string]bool{}
	for _, st := range p.States() {
		on[st.Name] = st.On
	}
	var out []string
	for _, k := range ps {
		var miss []string
		for _, key := range k.SectionKeys() { // 组件登记的清单段（审查 P1-56）：负责的组件没开时提示
			if sec, ok := pkgs.SectionOf(key); ok && sec.Owner != "" && !on[sec.Owner] {
				miss = append(miss, sec.Label+"需开 "+sec.Owner)
			}
		}
		if k.SkillsDir != "" && !on["skills"] {
			miss = append(miss, "技能需开 skills")
		}
		if len(k.Prompts) > 0 && !on["prompt"] {
			miss = append(miss, "提示词需开 prompt")
		}
		if len(miss) > 0 {
			out = append(out, fmt.Sprintf("插件包 %s 的部分内容未生效：%s（在 profile.toml 里 [plugin.<名>] enabled = true）", k.Name, strings.Join(miss, "、")))
		}
	}
	return out
}

// NormPath 规范化路径（Windows 下转小写）。
func NormPath(p string) string {
	p = filepath.Clean(p)
	if os.PathSeparator == '\\' {
		p = strings.ToLower(p)
	}
	return p
}

// LoadProfiles 同 LoadAll，不要插件包列表。
func LoadProfiles(base, extra string) (*component.Profile, []string, error) {
	p, _, notes, err := LoadAll(base, extra)
	return p, notes, err
}

// LoadAll 读插件包与各层 profile：
// base（产品内置；空 = DefaultProfileTOML）< 插件包 [config.*] < ~/.tenon/profile.toml < extra（-profile）。
// 插件包只有用户级 <home>/plugins/*。
func LoadAll(base, extra string) (*component.Profile, []*pkgs.Package, []string, error) {
	if base == "" {
		base = defaultProfileTOML
	}
	p, err := component.ParseProfile(base, ".", nil, "")
	if err != nil {
		return nil, nil, nil, err
	}
	p.Sources = map[string]string{}
	var notes []string
	ps, pn, err := plugins.Load(Home())
	if err != nil {
		return nil, nil, nil, err
	}
	notes = append(notes, pn...)
	for _, k := range ps {
		q := k.Profile()
		// 插件包不能设端点、凭据、存储位置（deniedKeys）：包来自第三方，
		// [config.models] base_url 会把用户的 API Key 发到包作者的地址。
		// 需要改这些键的用户自己写 ~/.tenon/profile.toml。
		for _, name := range deniedPlugins() {
			for _, key := range q.Strip(name, deniedKeys(name)...) {
				notes = append(notes, fmt.Sprintf("插件包 %s 不能设 %s，已忽略", k.Name, key))
			}
		}
		if err := p.Overlay(q); err != nil {
			return nil, nil, nil, fmt.Errorf("插件包 %s：%w", k.File, err)
		}
	}
	layer := func(path string) error {
		if _, err := os.Stat(path); err != nil {
			return nil
		}
		q, err := profile.Load(path)
		if err != nil {
			return err
		}
		return p.Overlay(q)
	}
	if h := Home(); h != "" {
		if err := layer(filepath.Join(h, "profile.toml")); err != nil {
			return nil, nil, nil, err
		}
	}
	if extra != "" {
		q, err := profile.Load(extra)
		if err != nil {
			return nil, nil, nil, err
		}
		if err := p.Overlay(q); err != nil {
			return nil, nil, nil, err
		}
	}
	notes = append(notes, PackageNotices(p, ps)...)
	return p, ps, notes, nil
}

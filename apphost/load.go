// Package apphost 是框架的进程宿主：加载 profile、装配 Runtime 并起 web / CLI 服务。
// 产品（CLI、桌面端）经它启动，不直接碰内核。
//
// 只读用户层与全局配置：不读工作目录里的任何项目配置（profile、权限、钩子、MCP），
// 也没有项目信任（docs/89 K1）。
package apphost

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Sevyn17/tenon/adapters/profile"
	"github.com/Sevyn17/tenon/runtime/appid"
	"github.com/Sevyn17/tenon/runtime/component"
)

//go:embed profile.toml
var defaultProfileTOML string

// DefaultProfileTOML 框架缺省的 base profile 原文（只写强制插件）。产品有自己的内置 profile 时
// 经 Flags.BaseProfile / LoadProfiles 的 base 传入，代替它。
func DefaultProfileTOML() string { return defaultProfileTOML }

// Home 用户级目录：$<前缀>_HOME，缺省 ~/<数据目录>（应用身份见 tenon.SetAppID，缺省 $TENON_HOME、~/.tenon）；取不到返回空。
func Home() string { return appid.Home() }

// NormPath 规范化路径（Windows 下转小写）。
func NormPath(p string) string {
	p = filepath.Clean(p)
	if os.PathSeparator == '\\' {
		p = strings.ToLower(p)
	}
	return p
}

// Layer 产品在装配时交来的一层 profile（只含组件配置，不开关组件）。
type Layer struct {
	Name    string             // 提示里怎么称呼这一层，如「插件包 demo」
	Profile *component.Profile // 这一层的组件配置
}

// Contrib 产品在装配时交给运行时的东西（Mortise docs/89 K8）。每个字段只为一个现有用法而设：
//   - Layers：叠在内置 profile 之后、用户 profile 之前的配置层。产品用它放插件包等外部来源的 [config.*]。
//   - Services：装配时注入给组件的服务。产品用它交给组件额外的内容，如
//     MCP 服务（mcp.ServiceExtraServers）、钩子（hooks.ServiceExtraHooks）、提示块（prompt.ServiceExtraBlocks）、
//     技能目录（由产品自己的技能组件取）。
//   - Notes：启动提示（横幅 / notice）。产品用它报加载外部内容时跳过的项与原因。
type Contrib struct {
	Layers   []Layer
	Services map[string]any
	Notes    []string
}

// ContribFunc 每次建运行时（启动、workspace.reload、切换工作区）调一次，读最新的产品贡献；nil = 没有。
type ContribFunc func() (Contrib, error)

// LoadProfiles 读各层 profile：base（产品内置；空 = DefaultProfileTOML）< layers < <home>/profile.toml < extra（-profile）。
// layers 里不能设端点、凭据、存储位置（禁设键，见 DenyProjectKeys）：读的时候剥离并在 notes 里提示。
func LoadProfiles(base, extra string, layers ...Layer) (*component.Profile, []string, error) {
	if base == "" {
		base = defaultProfileTOML
	}
	p, err := component.ParseProfile(base, ".", nil, "")
	if err != nil {
		return nil, nil, err
	}
	p.Sources = map[string]string{}
	var notes []string
	for _, l := range layers {
		if l.Profile == nil {
			continue
		}
		q := l.Profile
		for _, name := range deniedPlugins() {
			for _, key := range q.Strip(name, deniedKeys(name)...) {
				notes = append(notes, fmt.Sprintf("%s 不能设 %s，已忽略", l.Name, key))
			}
		}
		if err := p.Overlay(q); err != nil {
			return nil, nil, fmt.Errorf("%s：%w", l.Name, err)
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
			return nil, nil, err
		}
	}
	if extra != "" {
		q, err := profile.Load(extra)
		if err != nil {
			return nil, nil, err
		}
		if err := p.Overlay(q); err != nil {
			return nil, nil, err
		}
	}
	return p, notes, nil
}

// ServiceStartDir 进程启动目录（string，绝对路径）。过渡，K11 改按会话目录：内核组件已一律按会话取目录（callctx），
// 只给还没改造的产品组件兜底；K11 结束时本键应删除、全仓 grep 为零（Mortise docs/89 K9 报告）。
const ServiceStartDir = "service:apphost.start_dir"

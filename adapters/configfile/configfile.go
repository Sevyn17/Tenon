// Package configfile 从 TOML 文件读用户层部署期配置（18 方案第四节的文件实现）。
//
// 放在内核之外：runtime/ 只定义 component.UserConfig 接口，不读文件。
// apphost 用它接用户级配置；嵌入方想要文件配置时显式传给 tenon.WithUserConfig。
//
// 只读 <home>/<文件名>.toml：不读工作目录里的项目配置（docs/89 K1）。
// 产品另交的配置层与服务不在这里：走 apphost.Contrib。
package configfile

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/Sevyn17/tenon/runtime/component"
)

// Source 按目录读 TOML 的配置来源。
type Source struct {
	// Home 用户级目录（如 ~/.tenon）；空 = 没有配置。
	Home string
}

// New 用用户级目录构造来源。
func New(home string) *Source { return &Source{Home: home} }

// Files 本实现认识的配置文件标识（不含扩展名）。
var Files = []string{"hooks", "permissions", "mcp"}

// Load 见 component.UserConfig。文件不存在的标识不出现在 Values 里。
func (s *Source) Load(context.Context) (component.ConfigFiles, error) {
	out := component.ConfigFiles{Where: s.Home, Values: map[string]any{}}
	if s.Home == "" {
		return out, nil
	}
	for _, f := range Files {
		path := filepath.Join(s.Home, f+".toml")
		v := map[string]any{}
		if _, err := toml.DecodeFile(path, &v); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return component.ConfigFiles{}, fmt.Errorf("configfile: 读 %s: %w", path, err)
		}
		out.Values[f] = v
	}
	return out, nil
}

// Package configfile 从 TOML 文件读部署期配置（18 方案第四节的文件实现）。
//
// 放在内核之外：runtime/ 只定义 component.LayeredConfig 接口，不读文件。
// apphost 用它接用户级配置；嵌入方想要文件配置时显式传给 tenon.WithLayeredConfig。
//
// 只有用户层 <home>/<文件名>.toml：不读工作目录里的项目配置（docs/89 K1）。文件都不存在时没有层。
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

// Layers 见 component.LayeredConfig。
func (s *Source) Layers(context.Context) ([]component.ConfigLayer, error) {
	if s.Home == "" {
		return nil, nil
	}
	l, err := readLayer(s.Home)
	if err != nil || l == nil {
		return nil, err
	}
	return []component.ConfigLayer{*l}, nil
}

// readLayer 读一个目录下认识的配置文件；一个都没有返回 nil。
func readLayer(dir string) (*component.ConfigLayer, error) {
	l := component.ConfigLayer{Name: "user", Origin: component.OriginUser, Where: dir, Values: map[string]any{}}
	found := false
	for _, f := range Files {
		path := filepath.Join(dir, f+".toml")
		v := map[string]any{}
		if _, err := toml.DecodeFile(path, &v); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("configfile: 读 %s: %w", path, err)
		}
		l.Values[f] = v
		found = true
	}
	if !found {
		return nil, nil
	}
	return &l, nil
}

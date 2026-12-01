package component

// 部署期配置的分层来源（18 方案第四节，2026-11-12）。
//
// 内核不读文件、不合并、不规定格式：只定义「一层配置」长什么样。
// 应用经注入提供来源（SDK 是 tenon.WithLayeredConfig），组件经 KeyLayers 取。
// 没注入时组件只用代码里给的值。
//
// 与会话配置的 use.*（sessioncfg.Config.Use，由产品的 Resolver 给出最终值）不是一回事；
// 这里是进程启动时定下来的部署期配置（hooks.toml、permissions.toml 这类）。

import (
	"bytes"
	"context"
	"fmt"

	"github.com/BurntSushi/toml"

	"github.com/Sevyn17/tenon/runtime/ext"
)

// KeyLayers 部署期配置来源的服务键。组件在 Requires 里写 KeyLayers.Maybe()，
// 用 GetOptional 取；没注入 = 没有外部配置。
var KeyLayers = ext.NewKey[LayeredConfig](ext.ServiceLayers)

// DecodeValue 把一份通用配置值（ConfigLayer.Values 里的）解码进 out 指向的结构体，
// 字段按 toml 标签对应。v 为 nil 时不动 out。
func DecodeValue(v any, out any) error {
	if v == nil {
		return nil
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(v); err != nil {
		return fmt.Errorf("配置值无法编码：%w", err)
	}
	_, err := toml.Decode(buf.String(), out)
	return err
}

// LayeredConfig 部署期配置的来源。内核不关心它背后是文件、数据库还是远程。
type LayeredConfig interface {
	// Layers 配置层，按「低优先级 → 高优先级」返回。
	Layers(ctx context.Context) ([]ConfigLayer, error)
}

// 来源标记（ConfigLayer.Origin）。只有用户层：不读工作目录里的项目配置（docs/89 K1）。
const OriginUser = "user"

// ConfigLayer 一层配置。
type ConfigLayer struct {
	// Name 层名，explain 和报错用，如 "user"。
	Name string
	// Origin 来源（OriginUser，或提供方自定的标记）。
	Origin string
	// Where 出错时指给用户看的位置（文件路径、"数据库 xxx"）；可空。
	Where string
	// Values 与格式无关的配置值，key 是文件标识（"hooks"、"permissions"、"mcp"）。
	// 值是解码后的通用结构（map、切片、标量），组件按自己的结构体再解码并决定怎么合并。
	Values map[string]any
}

// File 取本层里标识为 key 的那份配置；没有返回 nil。
func (l ConfigLayer) File(key string) any {
	if l.Values == nil {
		return nil
	}
	return l.Values[key]
}

// Package sessioncfg 会话配置与它的唯一来源 Resolver（Mortise docs/89 §1.5、§3.1）。
//
// 内核只消费配置，不算配置：定义怎么存、怎么分层、副本怎么遮住内置、组件配置怎么叠加，
// 都由产品在 Resolver 里做完，交给内核的是最终结果。内核把 Resolve 返回的 ref 原样存成
// 会话的 config_ref，不解析它。
package sessioncfg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/Sevyn17/tenon/runtime/store"
)

// ErrNotFound 名字没有对应的配置。
var ErrNotFound = errors.New("sessioncfg: 配置不存在")

// Config 一个会话的配置。内核只读，不合并、不校验组件配置的内容。
type Config struct {
	// Name 配置名（会话行 agent_id 记它，重开会话时按它再解析一次）。
	Name string `json:"name"`
	// Prompt 系统提示正文（接在组件贡献的系统块之后）；空 = 不加。
	Prompt string `json:"prompt,omitempty"`
	// Tools 工具白名单，支持 * 与 ? 通配；空 = 不限。
	Tools []string `json:"tools,omitempty"`
	// Model 模型名或别名；空 = 应用的缺省模型。
	Model string `json:"model,omitempty"`
	// Reasoning 推理强度；空 = 厂商缺省。
	Reasoning string `json:"reasoning,omitempty"`
	// Use 组件配置：组件名 → 该组件的最终配置。新会话原样存成会话行 use_config，组件经 callctx 读。
	Use map[string]map[string]any `json:"use,omitempty"`

	// Description 给 agent: 路由的名片用；K5 迁路由时再定去留，新代码不要依赖它。
	Description string `json:"description,omitempty"`
	// Resident 常驻（agent: 路由投递到固定会话）；K5 迁路由时再定去留，新代码不要依赖它。
	Resident bool `json:"resident,omitempty"`
}

// Resolver 名字 → 会话配置 + 配置引用。内核取配置只走这一条路（docs/89 §1.7 第 6 条）。
//
// 名字不存在时返回包裹 ErrNotFound 的错误。ref 是产品自己的版本标记（如内容哈希），内核原样存。
type Resolver interface {
	Resolve(ctx context.Context, name string) (cfg Config, ref string, err error)
}

// StoreBinder 可选：Resolver 要读存储（如产品存在 definitions 表里的副本）时实现它。存储往往由组件提供、
// 装配之后才打开，所以内核在装配完成时交给它一个取存储的函数（打开之前返回 nil），而不是存储本身。
type StoreBinder interface {
	BindStore(db func() store.Store)
}

// Func 把函数当 Resolver 用。
type Func func(ctx context.Context, name string) (Config, string, error)

// Resolve 实现 Resolver。
func (f Func) Resolve(ctx context.Context, name string) (Config, string, error) { return f(ctx, name) }

// Chain 依次问每个 Resolver，第一个不报 ErrNotFound 的为准；nil 跳过。
func Chain(rs ...Resolver) Resolver {
	kept := make([]Resolver, 0, len(rs))
	for _, r := range rs {
		if r != nil {
			kept = append(kept, r)
		}
	}
	return chain(kept)
}

type chain []Resolver

func (c chain) Resolve(ctx context.Context, name string) (Config, string, error) {
	for _, r := range c {
		cfg, ref, err := r.Resolve(ctx, name)
		if err == nil {
			return cfg, ref, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return Config{}, "", err
		}
	}
	return Config{}, "", fmt.Errorf("%w：%s", ErrNotFound, name)
}

// Static 写死的一组配置（SDK 的 WithAgent、组件内置模板、测试）：键是名字，ref 是配置内容的哈希。
type Static map[string]Config

// Resolve 实现 Resolver。
func (s Static) Resolve(_ context.Context, name string) (Config, string, error) {
	cfg, ok := s[name]
	if !ok {
		return Config{}, "", fmt.Errorf("%w：%s", ErrNotFound, name)
	}
	if cfg.Name == "" {
		cfg.Name = name
	}
	return cfg, Ref(cfg), nil
}

// Names 按字典序列出全部名字。
func (s Static) Names() []string {
	out := make([]string, 0, len(s))
	for n := range s {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Ref 配置内容的哈希（sha256 十六进制）：同一份配置恒得同一个值。
func Ref(cfg Config) string {
	b, _ := json.Marshal(cfg) // map 键按序编码，结果确定
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// ValidName 配置名是否合法：字母数字开头，字母数字与 _ . -，最长 64。
func ValidName(s string) bool { return nameRe.MatchString(s) }

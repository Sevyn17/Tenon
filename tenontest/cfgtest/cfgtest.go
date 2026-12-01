// Package cfgtest 测试辅助：用 agent.toml 风格的文本写会话配置（取代原 agentdef.Mem，Mortise docs/89 K4）。
//
// 只给测试用。字段：id、description、model、prompt（内联文本）、tools、resident、[use.*]；format 与 [x.*] 忽略。
package cfgtest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/Sevyn17/tenon/runtime/sessioncfg"
)

type manifest struct {
	Format      string                    `toml:"format"`
	ID          string                    `toml:"id"`
	Description string                    `toml:"description"`
	Model       string                    `toml:"model"`
	Prompt      string                    `toml:"prompt"`
	Reasoning   string                    `toml:"reasoning"`
	Tools       []string                  `toml:"tools"`
	Resident    bool                      `toml:"resident"`
	Use         map[string]map[string]any `toml:"use"`
	X           map[string]map[string]any `toml:"x"`
}

// Parse 把一段 agent.toml 文本解析成配置；id 为空时用 name。
func Parse(name, body string) (sessioncfg.Config, error) {
	var m manifest
	if _, err := toml.Decode(body, &m); err != nil {
		return sessioncfg.Config{}, fmt.Errorf("cfgtest %s：%w", name, err)
	}
	if m.ID == "" {
		m.ID = name
	}
	return sessioncfg.Config{Name: m.ID, Description: m.Description, Model: m.Model, Prompt: m.Prompt,
		Reasoning: m.Reasoning, Tools: m.Tools, Resident: m.Resident, Use: m.Use}, nil
}

// Dir 测试用：按 root/platform/<名字>/agent.toml 读配置的 Resolver（prompt = "@文件" 取同目录文件）。
// 每次 Resolve 重新读盘；ref 是配置内容哈希。
func Dir(root string) sessioncfg.Resolver {
	return sessioncfg.Func(func(_ context.Context, name string) (sessioncfg.Config, string, error) {
		if !sessioncfg.ValidName(name) {
			return sessioncfg.Config{}, "", fmt.Errorf("%w：%s", sessioncfg.ErrNotFound, name)
		}
		dir := filepath.Join(root, "platform", name)
		b, err := os.ReadFile(filepath.Join(dir, "agent.toml"))
		if errors.Is(err, fs.ErrNotExist) {
			return sessioncfg.Config{}, "", fmt.Errorf("%w：%s", sessioncfg.ErrNotFound, name)
		}
		if err != nil {
			return sessioncfg.Config{}, "", err
		}
		c, err := Parse(name, string(b))
		if err != nil {
			return sessioncfg.Config{}, "", err
		}
		if f, ok := strings.CutPrefix(c.Prompt, "@"); ok {
			p, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
			if err != nil {
				return sessioncfg.Config{}, "", fmt.Errorf("cfgtest %s：prompt：%w", name, err)
			}
			c.Prompt = string(p)
		}
		return c, sessioncfg.Ref(c), nil
	})
}

// Mem 可逐个写入的内存配置集（取代原 agentdef.Mem）；本身就是 Resolver。
type Mem struct{ sessioncfg.Static }

// NewMem 空的 Mem。
func NewMem() Mem { return Mem{Static: sessioncfg.Static{}} }

// Put 按 agent.toml 文本写入一份配置。
func (m Mem) Put(name, body string) error {
	c, err := Parse(name, body)
	if err != nil {
		return err
	}
	m.Static[name] = c
	return nil
}

// TB testing.TB 的子集（避免本包依赖 testing）。
type TB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Static 名字 → agent.toml 文本，解析成 sessioncfg.Static；解析失败即 Fatalf。
func Static(t TB, defs map[string]string) sessioncfg.Static {
	t.Helper()
	out := sessioncfg.Static{}
	for name, body := range defs {
		c, err := Parse(name, body)
		if err != nil {
			t.Fatalf("%v", err)
		}
		out[name] = c
	}
	return out
}

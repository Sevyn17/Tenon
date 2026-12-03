package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
)

// fakeUser 测试用的用户层配置来源。
type fakeUser component.ConfigFiles

func (f fakeUser) Load(context.Context) (component.ConfigFiles, error) {
	return component.ConfigFiles(f), nil
}

type testUI struct{}

func (testUI) Print(string)        {}
func (testUI) Warn(string, string) {}
func (testUI) Ask(context.Context, string, []string) (string, error) {
	return "", errors.New("no ui")
}

func mcpFiles(servers ...map[string]any) fakeUser {
	return fakeUser{Where: "user", Values: map[string]any{"mcp": map[string]any{"server": servers}}}
}

func server(name, url string) map[string]any {
	return map[string]any{"name": name, "url": url}
}

func assembleMCP(t *testing.T, src component.UserConfig) (*plug, error) {
	t.Helper()
	p := &plug{}
	inject := map[string]any{assemble.ServiceUI: testUI{}}
	if src != nil {
		inject[component.KeyUserConfig.Name()] = src
	}
	_, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "mcp"}},
		Inject:    inject,
		Instances: map[string]component.Component{"mcp": p},
	})
	return p, err
}

// 用户层是全局定义（docs/89 K1：没有项目层）。
func TestMCPFromUserConfig(t *testing.T) {
	t.Setenv("TENON_HOME", t.TempDir()) // 启用记录读用户级目录：用空目录
	g := server("user", "http://user.example")
	g["scope"] = "global"
	p, err := assembleMCP(t, mcpFiles(g, server("plain", "http://a.example")))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Server{}
	for _, s := range p.cfg.Server {
		got[s.Name] = s
	}
	if len(p.cfg.Server) != 2 || got["user"].Source != SourceUser || got["user"].Scope != ScopeGlobal ||
		got["plain"].Source != SourceUser || got["plain"].Scope != ScopeGlobal {
		t.Fatalf("读入结果不对：%+v", p.cfg.Server)
	}
}

// 用户层的服务照样校验（与文件、插件包共用 checkServers）；旧的 scope = "workspace" 报错（docs/89 K10）。
func TestMCPUserConfigValidates(t *testing.T) {
	for scope, want := range map[string]string{"session": "不合法", "workspace": "已不支持"} {
		_, err := assembleMCP(t, mcpFiles(map[string]any{"name": "a", "url": "http://x", "scope": scope}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("scope %q 应报含 %q 的错：%v", scope, want, err)
		}
	}
	if _, err := assembleMCP(t, mcpFiles(map[string]any{"name": "bad name", "url": "http://x"})); err == nil {
		t.Fatal("非法服务名应报错")
	}
}

// 没注入配置来源：没有外部服务（嵌入场景的缺省）。
func TestMCPWithoutUserConfig(t *testing.T) {
	p, err := assembleMCP(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(p.cfg.Server); n != 0 {
		t.Fatalf("没有配置来源时应无服务，得 %d 个", n)
	}
}

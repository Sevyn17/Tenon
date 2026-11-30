package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
)

type fakeLayers []component.ConfigLayer

func (f fakeLayers) Layers(context.Context) ([]component.ConfigLayer, error) { return f, nil }

type testUI struct{}

func (testUI) Print(string)        {}
func (testUI) Warn(string, string) {}
func (testUI) Ask(context.Context, string, []string) (string, error) {
	return "", errors.New("no ui")
}

func mcpLayer(origin string, servers ...map[string]any) component.ConfigLayer {
	return component.ConfigLayer{Name: origin, Origin: origin, Where: origin,
		Values: map[string]any{"mcp": map[string]any{"server": servers}}}
}

func server(name, url string) map[string]any {
	return map[string]any{"name": name, "url": url}
}

func assembleMCP(t *testing.T, layers component.LayeredConfig) *plug {
	t.Helper()
	p := &plug{}
	inject := map[string]any{assemble.ServiceUI: testUI{}}
	if layers != nil {
		inject[component.KeyLayers.Name()] = layers
	}
	if _, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "mcp"}},
		Inject:    inject,
		Instances: map[string]component.Component{"mcp": p},
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// 用户层是全局定义（docs/89 K1：没有项目层）。层之间重名时后者覆盖并提示。
func TestMCPFromLayers(t *testing.T) {
	t.Setenv("TENON_HOME", t.TempDir()) // 启用记录读用户级目录：用空目录
	g := server("user", "http://user.example")
	g["scope"] = "global"
	p := assembleMCP(t, fakeLayers{
		mcpLayer(component.OriginUser, g, server("same", "http://a.example")),
		mcpLayer(component.OriginUser, server("same", "http://b.example")),
	})
	got := map[string]Server{}
	for _, s := range p.cfg.Server {
		got[s.Name] = s
	}
	if len(p.cfg.Server) != 2 || got["user"].Source != SourceUser || got["user"].Scope != ScopeGlobal ||
		got["same"].Source != SourceUser || got["same"].URL != "http://b.example" {
		t.Fatalf("合并结果不对：%+v", p.cfg.Server)
	}
}

// 配置层的服务照样校验（与文件、插件包共用 checkServers）。
func TestMCPLayerValidates(t *testing.T) {
	for _, l := range []component.ConfigLayer{
		mcpLayer(component.OriginUser, map[string]any{"name": "a", "url": "http://x", "scope": "session"}),
	} {
		p := &plug{}
		if _, err := component.Assemble(component.Spec{
			Plugins:   []component.Entry{{Name: "mcp"}},
			Inject:    map[string]any{assemble.ServiceUI: testUI{}, component.KeyLayers.Name(): fakeLayers{l}},
			Instances: map[string]component.Component{"mcp": p},
		}); err == nil {
			t.Fatal("非法 scope 应报错")
		}
	}
	bad := mcpLayer(component.OriginUser, map[string]any{"name": "bad name", "url": "http://x"})
	p := &plug{}
	_, err := component.Assemble(component.Spec{
		Plugins: []component.Entry{{Name: "mcp"}},
		Inject: map[string]any{
			assemble.ServiceUI:         testUI{},
			component.KeyLayers.Name(): fakeLayers{bad},
		},
		Instances: map[string]component.Component{"mcp": p},
	})
	if err == nil {
		t.Fatal("非法服务名应报错")
	}
}

// 没注入配置来源：没有外部服务（嵌入场景的缺省）。
func TestMCPWithoutLayers(t *testing.T) {
	p := assembleMCP(t, nil)
	if n := len(p.cfg.Server); n != 0 {
		t.Fatalf("没有配置来源时应无服务，得 %d 个", n)
	}
}

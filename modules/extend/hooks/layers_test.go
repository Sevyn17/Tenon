package hooks

import (
	"context"
	"errors"
	"testing"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
)

// fakeLayers 测试用的配置来源：层按给定顺序返回。
type fakeLayers []component.ConfigLayer

func (f fakeLayers) Layers(context.Context) ([]component.ConfigLayer, error) { return f, nil }

type testUI struct{}

func (testUI) Print(string)        {}
func (testUI) Warn(string, string) {}
func (testUI) Ask(context.Context, string, []string) (string, error) {
	return "", errors.New("no ui")
}

func hookLayer(origin string, cmd string) component.ConfigLayer {
	return component.ConfigLayer{Name: origin, Origin: origin,
		Values: map[string]any{"hooks": map[string]any{
			"hook": []map[string]any{{"event": "stop", "command": cmd}}}}}
}

// assembleHooks 只装 hooks 一个组件；layers 为 nil 时不注入配置来源。
func assembleHooks(t *testing.T, layers component.LayeredConfig) *plug {
	t.Helper()
	p := &plug{}
	inject := map[string]any{assemble.ServiceWorkdir: t.TempDir(), assemble.ServiceUI: testUI{}}
	if layers != nil {
		inject[component.KeyLayers.Name()] = layers
	}
	_, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "hooks"}},
		Inject:    inject,
		Instances: map[string]component.Component{"hooks": p},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// 18 方案第四节：hooks 不自己读文件，从配置层取；只有用户层（docs/89 K1），用户来源不脱敏，
// 其余来源脱敏（脱敏跟来源走）。
func TestHooksFromLayers(t *testing.T) {
	p := assembleHooks(t, fakeLayers{
		hookLayer(component.OriginUser, "user"),
		hookLayer("other", "other"),
	})
	hs := p.r.Cfg.Hook
	if len(hs) != 2 || hs[0].Command != "user" || hs[1].Command != "other" {
		t.Fatalf("应按来源顺序得到 user、other：%+v", hs)
	}
	if hs[0].scrub || !hs[1].scrub {
		t.Fatalf("用户来源不脱敏、其余来源脱敏：user=%v other=%v", hs[0].scrub, hs[1].scrub)
	}
}

// 配置层里的钩子照样校验（与文件、插件包共用 checkHooks）。
func TestHooksFromLayersValidates(t *testing.T) {
	bad := component.ConfigLayer{Name: "user", Origin: component.OriginUser,
		Values: map[string]any{"hooks": map[string]any{
			"hook": []map[string]any{{"event": "nope", "command": "x"}}}}}
	p := &plug{}
	_, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "hooks"}},
		Inject:    map[string]any{assemble.ServiceWorkdir: t.TempDir(), assemble.ServiceUI: testUI{}, component.KeyLayers.Name(): fakeLayers{bad}},
		Instances: map[string]component.Component{"hooks": p},
	})
	if err == nil {
		t.Fatal("非法 event 应报错")
	}
}

// 没注入配置来源：不从外部取配置（嵌入场景的缺省）。
func TestHooksWithoutLayers(t *testing.T) {
	p := assembleHooks(t, nil)
	if n := len(p.r.Cfg.Hook); n != 0 {
		t.Fatalf("没有配置来源时应无钩子，得 %d 条", n)
	}
}

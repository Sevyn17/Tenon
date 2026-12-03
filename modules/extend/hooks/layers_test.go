package hooks

import (
	"context"
	"errors"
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

func hookFiles(cmd string) fakeUser {
	return fakeUser{Where: "user", Values: map[string]any{"hooks": map[string]any{
		"hook": []map[string]any{{"event": "stop", "command": cmd}}}}}
}

// assembleHooks 只装 hooks 一个组件；src 为 nil 时不注入配置来源。extra 是产品额外交来的钩子（可空）。
func assembleHooks(t *testing.T, src component.UserConfig, extra []Hook) *plug {
	t.Helper()
	p := &plug{}
	inject := map[string]any{assemble.ServiceUI: testUI{}}
	if src != nil {
		inject[component.KeyUserConfig.Name()] = src
	}
	if extra != nil {
		inject[ServiceExtraHooks] = extra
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

// 18 方案第四节：hooks 不自己读文件，从用户层取（docs/89 K1）；用户的钩子不脱敏，
// 产品额外交来的（插件包）排在后面并脱敏。
func TestHooksFromUserConfig(t *testing.T) {
	p := assembleHooks(t, hookFiles("user"), []Hook{{Event: Stop, Command: "pkg"}})
	hs := p.r.Cfg.Hook
	if len(hs) != 2 || hs[0].Command != "user" || hs[1].Command != "pkg" {
		t.Fatalf("应按顺序得到 user、pkg：%+v", hs)
	}
	if hs[0].scrub || !hs[1].scrub {
		t.Fatalf("用户钩子不脱敏、产品交来的脱敏：user=%v pkg=%v", hs[0].scrub, hs[1].scrub)
	}
}

// 用户层里的钩子照样校验（与文件、插件包共用 checkHooks）。
func TestHooksFromUserConfigValidates(t *testing.T) {
	bad := fakeUser{Where: "user", Values: map[string]any{"hooks": map[string]any{
		"hook": []map[string]any{{"event": "nope", "command": "x"}}}}}
	p := &plug{}
	_, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "hooks"}},
		Inject:    map[string]any{assemble.ServiceUI: testUI{}, component.KeyUserConfig.Name(): bad},
		Instances: map[string]component.Component{"hooks": p},
	})
	if err == nil {
		t.Fatal("非法 event 应报错")
	}
}

// 没注入配置来源：不从外部取配置（嵌入场景的缺省）。
func TestHooksWithoutUserConfig(t *testing.T) {
	p := assembleHooks(t, nil, nil)
	if n := len(p.r.Cfg.Hook); n != 0 {
		t.Fatalf("没有配置来源时应无钩子，得 %d 条", n)
	}
}

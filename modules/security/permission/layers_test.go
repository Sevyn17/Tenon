package permission

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// fakeUser 测试用的用户层配置来源。
type fakeUser component.ConfigFiles

func (f fakeUser) Load(context.Context) (component.ConfigFiles, error) {
	return component.ConfigFiles(f), nil
}

// nilDB 装配用的存储句柄：DB() 返回 nil，权限组件遇到 nil 不读会话状态。
type nilDB struct{}

func (nilDB) DB() store.Store          { return nil }
func (nilDB) Blobs() toolhub.Artifacts { return nil }

func permFiles(body map[string]any) fakeUser {
	return fakeUser{Where: "user", Values: map[string]any{"permissions": body}}
}

// assemblePerm 只装 permission；inject 里放额外注入（用户层配置来源、产品内置档位）。
func assemblePerm(t *testing.T, extra map[string]any) *Sessions {
	t.Helper()
	p := &plug{}
	inject := map[string]any{assemble.ServiceDB: nilDB{}}
	for k, v := range extra {
		inject[k] = v
	}
	a, err := component.Assemble(component.Spec{
		Plugins:   []component.Entry{{Name: "permission"}},
		Inject:    inject,
		Instances: map[string]component.Component{"permission": p},
	})
	if err != nil {
		t.Fatal(err)
	}
	v, ok := a.Value(Service)
	if !ok {
		t.Fatal("permission 没提供服务")
	}
	return v.(*Sessions)
}

// 18 方案第四节：permission 不自己读文件，从用户层配置取 permissions.toml。
func TestPermissionFromUserConfig(t *testing.T) {
	s := assemblePerm(t, map[string]any{component.KeyUserConfig.Name(): permFiles(map[string]any{
		"mode": "read-only", "deny": []any{"shell(rm:*)"}, "ask": []any{"shell(git push:*)"}})})
	if s.Default != ReadOnly {
		t.Fatalf("用户层的 mode 应生效，得 %s", s.Default)
	}
	if n := len(s.Rules); n != 2 {
		t.Fatalf("应有 2 条规则，得 %d 条", n)
	}
	if s.Pinned != "" {
		t.Fatalf("用户层的 mode 不钉住档位，得 %q", s.Pinned)
	}
	if s.UserHome == "" {
		t.Fatal("注入了用户层配置来源时档位应可编辑")
	}
}

// 用户层写 allow 照样报错（公共规则只能加严，与 LoadConfig 同一套检查）。
func TestPermissionUserConfigRejectsAllow(t *testing.T) {
	p := &plug{}
	_, err := component.Assemble(component.Spec{
		Plugins: []component.Entry{{Name: "permission"}},
		Inject: map[string]any{
			assemble.ServiceDB:             nilDB{},
			component.KeyUserConfig.Name(): permFiles(map[string]any{"allow": []any{"shell"}}),
		},
		Instances: map[string]component.Component{"permission": p},
	})
	if err == nil {
		t.Fatal("用户层写 allow 应报错")
	}
}

// 没注入配置来源：没有外部规则（嵌入场景的缺省）。
func TestPermissionWithoutUserConfig(t *testing.T) {
	s := assemblePerm(t, nil)
	if s.Default != Default || len(s.Rules) != 0 || s.UserHome != "" {
		t.Fatalf("没有配置来源时应无外部规则，得 mode=%s rules=%d home=%q", s.Default, len(s.Rules), s.UserHome)
	}
}

// 产品经 ServiceBuiltins 交自己的内置档位：整套替换内核那份；缺四个固定档位之一时报错。
func TestProductBuiltins(t *testing.T) {
	mk := func(extra string) fstest.MapFS {
		m := fstest.MapFS{}
		for _, id := range Builtins {
			m[string(id)+".toml"] = &fstest.MapFile{Data: []byte("name = \"P " + string(id) + "\"\n[items]\n\"x.y\" = { default = \"deny\" }\n")}
		}
		if extra != "" {
			m[extra+".toml"] = &fstest.MapFile{Data: []byte("base = \"ask\"\n")}
		}
		return m
	}
	s := assemblePerm(t, map[string]any{ServiceBuiltins: mk("team")})
	d, ok := s.Registry().Get(Workspace)
	if !ok || d.Title != "P workspace" || !d.Builtin {
		t.Fatalf("内置档位应来自产品：%+v", d)
	}
	if v, _ := ItemValue(d, toolhub.Item{ID: "x.y", Type: toolhub.ItemSwitch}); v.Default != toolhub.ActionDeny {
		t.Fatalf("产品档位的规则应生效：%+v", v)
	}
	if d, ok := s.Registry().Get("team"); !ok || !d.Builtin || d.Base != Ask {
		t.Fatalf("产品可以多带内置档位：%+v", d)
	}
	// 内核自带的那份不受影响（测试互不影响，不是包级全局替换）。
	if k := builtinDef(Workspace); k.Title != "Workspace" {
		t.Fatalf("内核内置档位不应被替换：%s", k.Title)
	}
	bad := mk("")
	delete(bad, "full.toml")
	if _, err := NewRegistryFS(bad); err == nil {
		t.Fatal("缺 full.toml 应报错")
	}
}

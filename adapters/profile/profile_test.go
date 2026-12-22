package profile

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/component"
)

func TestLoadIncludeMandatoryUnion(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("base.toml", `
mandatory = ["permission"]
[[plugin]]
name = "permission"
[[plugin]]
name = "compact"
config = { threshold = 0.8 }
`)
	child := write("child.toml", `
include = ["base.toml"]
mandatory = ["redact"]
[[plugin]]
name = "redact"
[[plugin]]
name = "compact"
config = { threshold = 0.9 }
`)
	p, err := Load(child)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Mandatory, ",") != "permission,redact" {
		t.Fatalf("mandatory 应取并集: %v", p.Mandatory)
	}
	if len(p.Plugins) != 3 || p.Plugins[1].Config["threshold"] != 0.9 {
		t.Fatalf("后写覆盖整行: %+v", p.Plugins)
	}
	if !strings.HasSuffix(p.Sources["compact"], "child.toml") || !strings.HasSuffix(p.Sources["permission"], "base.toml") {
		t.Fatalf("来源 %v", p.Sources)
	}
	bad := write("bad.toml", `
include = ["base.toml"]
[[plugin]]
name = "permission"
disabled = true
`)
	if _, err := Load(bad); err == nil {
		t.Fatal("子 profile 不能停用父 profile 的强制插件")
	}
	loop := write("loop.toml", `include = ["loop.toml"]`)
	if _, err := Load(loop); err == nil {
		t.Fatal("include 循环应报错")
	}
}

func TestEdit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.toml")
	src := `# 注释
include = ["base.toml"]
mandatory = ["store-sqlite"]

[kernel]
max_tool_calls_per_step = 16

[[plugin]]
name = "web"
enabled = true

[[plugin]]
name = "compact-basic"
disabled = true
[plugin.config]
headroom = 100
`
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "base.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rev, err := Revision(path)
	if err != nil || rev == "" {
		t.Fatal(rev, err)
	}
	on := true
	stale := "x"
	if _, err := Edit(path, component.PluginEdit{Name: "compact-basic", Enabled: &on}, &stale); !errors.Is(err, component.ErrRevision) {
		t.Fatalf("revision 不符应 ErrRevision：%v", err)
	}
	rev2, err := Edit(path, component.PluginEdit{Name: "compact-basic", Enabled: &on, Config: map[string]any{"auto": false, "headroom": nil}}, &rev)
	if err != nil {
		t.Fatal(err)
	}
	if now, _ := Revision(path); now != rev2 || rev2 == rev {
		t.Fatalf("新 revision %s / %s", now, rev2)
	}
	if b, _ := os.ReadFile(path + ".bak"); string(b) != src {
		t.Fatal("应备份原文件")
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]component.Entry{}
	for _, e := range p.Plugins {
		got[e.Name] = e
	}
	if e := got["web"]; e.Enabled == nil || !*e.Enabled {
		t.Fatalf("其他插件保留：%+v", e)
	}
	c := got["compact-basic"]
	if c.Enabled == nil || !*c.Enabled || c.Config["auto"] != false || c.Config["headroom"] != nil {
		t.Fatalf("改后的插件：%+v", c)
	}
	if p.Kernel["max_tool_calls_per_step"] != int64(16) || len(p.Mandatory) != 1 {
		t.Fatalf("kernel / mandatory 保留：%+v %v", p.Kernel, p.Mandatory)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `include = ["base.toml"]`) || strings.Contains(string(b), "disabled") {
		t.Fatalf("重写结果：\n%s", b)
	}
	// 开关写回缺省、配置删光：这一行去掉。
	if _, err := Edit(path, component.PluginEdit{Name: "compact-basic", Config: map[string]any{"auto": nil}, Enabled: nil}, nil); err != nil {
		t.Fatal(err)
	}
	// 新文件
	np := filepath.Join(dir, "sub", "profile.toml")
	empty := ""
	if _, err := Edit(np, component.PluginEdit{Name: "web", Enabled: &on}, &empty); err != nil {
		t.Fatal(err)
	}
	q, err := Load(np)
	if err != nil || len(q.Plugins) != 1 || q.Plugins[0].Name != "web" {
		t.Fatalf("新建：%+v %v", q, err)
	}
	if _, err := Edit(np, component.PluginEdit{Name: "web", Enabled: &on}, &empty); !errors.Is(err, component.ErrRevision) {
		t.Fatalf("文件已存在时 if_revision 为空应冲突：%v", err)
	}
}

func TestEditRepeatedPlugin(test *testing.T) {
	directory := test.TempDir()
	base := filepath.Join(directory, "base.toml")
	path := filepath.Join(directory, "profile.toml")
	parent := `[[plugin]]
name = "demo"
config = { inherited = 7, fallback = "base" }
`
	source := `include = ["base.toml"]
mandatory = ["other"]
[kernel]
max_steps = 4
[[plugin]]
name = "demo"
enabled = true
config = { first = 1, replace = 1, remove = 1, fallback = "first", keep = "first" }
[[plugin]]
name = "other"
config = { keep = "yes" }
[[plugin]]
name = "demo"
disabled = true
config = { replace = 2, remove = 2, fallback = "last", keep = "last" }
[[plugin]]
name = "other"
config = { more = 3 }
[[plugin]]
name = "demo"
config = { last = 3 }
`
	if err := os.WriteFile(base, []byte(parent), 0o600); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		test.Fatal(err)
	}
	enabled := true
	edit := component.PluginEdit{Name: "demo", Enabled: &enabled, Config: map[string]any{"replace": 5, "remove": nil, "fallback": nil}}
	revision := hash([]byte(source))
	updated, err := Edit(path, edit, &revision)
	if err != nil {
		test.Fatal(err)
	}
	if _, err := Edit(path, edit, &revision); !errors.Is(err, component.ErrRevision) {
		test.Fatalf("旧版本应冲突：%v", err)
	}
	if current, err := Revision(path); err != nil || current != updated {
		test.Fatalf("版本不一致：%s / %s，%v", current, updated, err)
	}
	if backup, err := os.ReadFile(path + ".bak"); err != nil || string(backup) != source {
		test.Fatalf("原文件备份异常：%v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		test.Fatal(err)
	}
	want := []component.Entry{
		{Name: "demo", Enabled: &enabled, Config: map[string]any{
			"first": int64(1), "replace": int64(5), "last": int64(3), "keep": "last",
			"inherited": int64(7), "fallback": "base",
		}},
		{Name: "other", Config: map[string]any{"keep": "yes", "more": int64(3)}},
	}
	if !reflect.DeepEqual(loaded.Plugins, want) || loaded.Kernel["max_steps"] != int64(4) || strings.Join(loaded.Mandatory, ",") != "other" {
		test.Fatalf("重载后与编辑不一致：%+v", loaded)
	}
	output, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(output), "inherited") || strings.Count(string(output), `name = "other"`) != 2 {
		test.Fatalf("不应展开 include 或合并无关插件：%s，%v", output, err)
	}
}

func TestEditDisabledPrecedence(test *testing.T) {
	path := filepath.Join(test.TempDir(), "profile.toml")
	source := `[[plugin]]
name = "legacy"
enabled = true
disabled = true
[[plugin]]
name = "clear"
config = { old = 1 }
[[plugin]]
name = "clear"
config = { old = 2 }
`
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		test.Fatal(err)
	}
	enabled := true
	for _, edit := range []component.PluginEdit{
		{Name: "clear", Config: map[string]any{"old": nil}},
		{Name: "legacy", Config: map[string]any{"keep": true}},
		{Name: "legacy", Enabled: &enabled},
	} {
		if _, err := Edit(path, edit, nil); err != nil {
			test.Fatal(err)
		}
		loaded, err := Load(path)
		if err != nil {
			test.Fatal(err)
		}
		if len(loaded.Plugins) != 1 || loaded.Plugins[0].Name != "legacy" {
			test.Fatalf("清空后旧值不应复活：%+v", loaded.Plugins)
		}
		if state := loaded.Plugins[0].Enabled; state == nil || *state != (edit.Enabled != nil) {
			test.Fatalf("只有显式启用才能覆盖 disabled：%+v", edit)
		}
	}
}

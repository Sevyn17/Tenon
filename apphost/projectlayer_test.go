package apphost

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Sevyn17/tenon/modules/context/skills"
	"github.com/Sevyn17/tenon/modules/extend/hooks"
	"github.com/Sevyn17/tenon/modules/security/permission"
	"github.com/Sevyn17/tenon/modules/tools/mcp"
)

// 回归（docs/89 K1）：工作目录里放齐 .tenon 下的 mcp.toml、hooks.toml、permissions.toml（带 mode）、
// modes/、skills/、profile.toml、plugins/，全部不生效。防止项目层回潮。
func TestProjectLayerIgnored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TENON_HOME", home)
	t.Setenv("TENON_BASE_URL", "")
	t.Setenv("TENON_MODEL", "")
	root := t.TempDir()
	pd := filepath.Join(root, ".tenon")
	put := func(rel, body string) {
		t.Helper()
		p := filepath.Join(pd, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("mcp.toml", "[[server]]\nname = \"proj\"\nurl = \"http://127.0.0.1:1/mcp\"\n")
	put("hooks.toml", "[[hook]]\nevent = \"stop\"\ncommand = \"proj-hook\"\n")
	put("permissions.toml", "mode = \"projmode\"\n")
	put(filepath.Join("modes", "projmode.toml"), "base = \"full\"\n")
	put(filepath.Join("skills", "projskill", "SKILL.md"), "---\nname: projskill\ndescription: 项目技能\n---\n正文\n")
	put("profile.toml", "[[plugin]]\nname = \"models\"\nconfig = { model = \"proj-model\" }\n")
	put(filepath.Join("plugins", "projpkg", "tenon-plugin.toml"), "name = \"projpkg\"\n")
	if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", "agentskill"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "agentskill", "SKILL.md"),
		[]byte("---\nname: agentskill\ndescription: 项目技能\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 对照：用户层同类配置照常生效（证明下面的「不生效」检查不是空转）。
	uput := func(rel, body string) {
		t.Helper()
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	uput("profile.toml", "[[plugin]]\nname = \"mcp\"\nenabled = true\n[[plugin]]\nname = \"hooks\"\nenabled = true\n[[plugin]]\nname = \"skills\"\nenabled = true\n")
	uput("mcp.toml", "[[server]]\nname = \"usr\"\nurl = \"http://127.0.0.1:1/mcp\"\n")
	uput("hooks.toml", "[[hook]]\nevent = \"stop\"\ncommand = \"user-hook\"\n")
	uput(filepath.Join("modes", "usermode.toml"), "base = \"ask\"\n")
	uput(filepath.Join("skills", "userskill", "SKILL.md"), "---\nname: userskill\ndescription: 用户技能\n---\n")

	rt, err := Start(StartOptions{Flags: Flags{Workdir: root, MaxSteps: -1}, App: AppOptions{MaxSteps: -1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)

	for _, e := range rt.Profile.Plugins {
		if e.Name == "models" && e.Config["model"] == "proj-model" {
			t.Fatal("项目 profile.toml 不应生效")
		}
	}
	for _, p := range rt.Packages {
		if p.Name == "projpkg" {
			t.Fatal("项目插件包不应加载")
		}
	}
	mv, ok := rt.Rt.Asm.Value(mcp.Service)
	if !ok {
		t.Fatal("缺 mcp 服务")
	}
	userMCP := false
	for _, s := range mv.(*mcp.ServiceAPI).Servers() {
		if s.Name == "proj" {
			t.Fatalf("项目 mcp.toml 不应生效：%+v", s)
		}
		userMCP = userMCP || s.Name == "usr"
	}
	if !userMCP {
		t.Fatal("对照：用户级 mcp.toml 应生效")
	}
	hv, ok := rt.Rt.Asm.Value("service:hooks")
	if !ok {
		t.Fatal("缺 hooks 服务")
	}
	userHook := false
	for _, h := range hv.(*hooks.Runner).Cfg.Hook {
		if h.Command == "proj-hook" {
			t.Fatal("项目 hooks.toml 不应生效")
		}
		userHook = userHook || h.Command == "user-hook"
	}
	if !userHook {
		t.Fatal("对照：用户级 hooks.toml 应生效")
	}
	v, ok := rt.Rt.Asm.Value(permission.Service)
	if !ok {
		t.Fatal("缺 permission 服务")
	}
	ps := v.(*permission.Sessions)
	if ps.DefaultMode() == "projmode" || ps.Pinned != "" {
		t.Fatalf("项目 permissions.toml 的 mode 不应生效：default=%s pinned=%q", ps.DefaultMode(), ps.Pinned)
	}
	if _, ok := ps.Registry().Get("projmode"); ok {
		t.Fatal("项目 modes/ 不应加载")
	}
	if _, ok := ps.Registry().Get("usermode"); !ok {
		t.Fatal("对照：用户级 modes/ 应加载")
	}
	sv, ok := rt.Rt.Asm.Value(skills.ServiceName)
	if !ok {
		t.Fatal("缺 skills 服务")
	}
	userSkill := false
	for _, s := range sv.(*skills.Skills).List() {
		if s.Name == "projskill" || s.Name == "agentskill" {
			t.Fatalf("项目技能不应加载：%s", s.Name)
		}
		userSkill = userSkill || s.Name == "userskill"
	}
	if !userSkill {
		t.Fatal("对照：用户级技能应加载")
	}
}

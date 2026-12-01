package tenon_test

// T4d 审查回归（H2）：插件包带的定义不算应用定义，不参与缺省智能体与单定义解析。
// docs/89 K4 起内核不把包定义接进 Resolver（由产品决定），这里只验它们不干扰缺省选择。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/pkgs"
	"github.com/Sevyn17/tenon/tenontest"
)

// mkPkg 在临时目录里写一个带定义目录的插件包并解析。defNames 是 platform 层的定义名。
func mkPkg(t *testing.T, name string, scope string, defNames ...string) *pkgs.Package {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "name = \"" + name + "\"\nversion = \"0.1.0\"\nagents = \"agents\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tenon-plugin.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dn := range defNames {
		dd := filepath.Join(dir, "agents", "platform", dn)
		if err := os.MkdirAll(dd, 0o755); err != nil {
			t.Fatal(err)
		}
		def := "format = \"tenon/v1\"\nid = \"" + dn + "\"\ndescription = \"来自包 " + name + "\"\n"
		if err := os.WriteFile(filepath.Join(dd, "agent.toml"), []byte(def), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := pkgs.Parse(dir, scope)
	if err != nil {
		t.Fatalf("pkgs.Parse: %v", err)
	}
	return p
}

// 装了只带一个定义的包，不带名字的 Ask 仍走内置缺省智能体，不报错、也不误用包里的定义
// （H2 回归：以前包定义算应用定义，会让"应用只有一个定义"命中它）。
func TestPackageAgentSingleDoesNotShadowDefault(t *testing.T) {
	p := mkPkg(t, "one", "user", "pkgbot")
	app := tenontest.New(t, tenon.WithPackages([]*pkgs.Package{p}),
		tenontest.Model(tenontest.Reply("我是缺省")))
	r, err := app.Ask(context.Background(), "", "在吗", nil)
	if err != nil {
		t.Fatalf("单定义包不该让不带名字的 Ask 报错（H2）：%v", err)
	}
	if r.Text != "我是缺省" {
		t.Fatalf("回答 %q", r.Text)
	}
}

// 装了带多个定义的包，不带名字的 Ask 也不该报"有 N 个定义"的歧义（H2 回归）。
func TestPackageAgentMultiNoAmbiguity(t *testing.T) {
	p := mkPkg(t, "many", "user", "a", "b")
	app := tenontest.New(t, tenon.WithPackages([]*pkgs.Package{p}),
		tenontest.Model(tenontest.Reply("缺省应答")))
	if _, err := app.Ask(context.Background(), "", "在吗", nil); err != nil {
		t.Fatalf("多定义包不该让不带名字的 Ask 歧义（H2）：%v", err)
	}
}

package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 启用记录：都没写 = 启用；只有全局记录（Mortise docs/89 K8）；旧文件里的按工作区覆盖不生效、写回时丢掉。
func TestEnabledRecord(t *testing.T) {
	p := filepath.Join(t.TempDir(), EnabledFile)
	e := &Enabled{Path: p}
	st, err := e.Statuses([]string{"x"})
	if err != nil || !st["x"].Enabled {
		t.Fatalf("没有记录应启用：%+v %v", st, err)
	}
	if err := e.Set("x", false, EnableGlobal); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.Statuses([]string{"x"}); st["x"].Enabled || st["x"].Scope != EnableGlobal {
		t.Fatalf("全局停用后：%+v", st)
	}
	if err := e.Set("x", true, ""); err != nil { // 空 = global
		t.Fatal(err)
	}
	if st, _ := e.Statuses([]string{"x"}); !st["x"].Enabled {
		t.Fatalf("重新启用后：%+v", st)
	}
	if err := e.Set("x", true, "workspace"); err == nil {
		t.Fatal("workspace 范围已不支持，应报错")
	}
	if err := e.Set("x", true, "bogus"); err == nil {
		t.Fatal("非法 scope 应报错")
	}
	var nilE *Enabled
	if st, _ := nilE.Statuses([]string{"x"}); !st["x"].Enabled {
		t.Fatal("nil 记录应全部启用")
	}
}

// 旧版文件里的 [workspaces.*] 覆盖：读入不报错、不生效；下一次写回时丢掉。
func TestEnabledLegacyWorkspaces(t *testing.T) {
	p := filepath.Join(t.TempDir(), EnabledFile)
	old := "[global]\ndisabled = [\"a\"]\n\n[workspaces.'c:\\w']\nenabled = [\"a\"]\ndisabled = [\"b\"]\n"
	if err := os.WriteFile(p, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	e := &Enabled{Path: p}
	st, err := e.Statuses([]string{"a", "b"})
	if err != nil || st["a"].Enabled || !st["b"].Enabled {
		t.Fatalf("旧覆盖不应生效：%+v %v", st, err)
	}
	if err := e.Set("c", false, EnableGlobal); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	if strings.Contains(string(raw), "workspaces") {
		t.Fatalf("写回应丢掉旧覆盖：\n%s", raw)
	}
}

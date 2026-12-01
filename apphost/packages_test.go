package apphost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// agentTOML 一份最小定义。id 须与目录名相同。
func agentTOML(id string) string {
	return "format = \"tenon/v1\"\nid = \"" + id + "\"\ndescription = \"测试定义\"\n"
}

// writePkg 在 plugins 根下写一个带定义的插件包。
func writePkg(t *testing.T, pluginsRoot, name, defName string) {
	t.Helper()
	defDir := filepath.Join(pluginsRoot, name, "agents", "platform", defName)
	if err := os.MkdirAll(defDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "name = \"" + name + "\"\nversion = \"0.1.0\"\nagents = \"agents\"\n"
	if err := os.WriteFile(filepath.Join(pluginsRoot, name, "tenon-plugin.toml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defDir, "agent.toml"), []byte(agentTOML(defName)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPackageAgents 插件包带的定义进可用定义列表，explain 能看到；工作目录里的项目级包一律不加载（docs/89 K1）。
func TestPackageAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TENON_HOME", home)
	writePkg(t, filepath.Join(home, "plugins"), "user-pkg", "from-user")

	root := t.TempDir()
	writePkg(t, filepath.Join(root, ".tenon", "plugins"), "proj-pkg", "from-project")

	rt, err := Start(StartOptions{Flags: Flags{Workdir: root, Yes: true, MaxSteps: -1},
		App: AppOptions{MaxSteps: -1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	// 包里的定义只进 explain 摘要；接不接进 Resolver 由产品决定（docs/89 K4，内核不解析定义格式）。
	var b strings.Builder
	rt.Rt.Asm.Explain(&b, nil)
	out := b.String()
	for _, want := range []string{"插件包", "user-pkg", "platform:from-user"} {
		if !strings.Contains(out, want) {
			t.Fatalf("explain 缺 %q：\n%s", want, out)
		}
	}
	if strings.Contains(out, "proj-pkg") {
		t.Fatalf("explain 不应出现项目包：\n%s", out)
	}
}

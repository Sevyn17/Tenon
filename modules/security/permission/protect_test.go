package permission

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// Mortise docs/63 W-6：受保护目录先于一切规则拒绝，full 档位加 allow 规则也覆盖不了。
// 路径用 TempDir 构造，Windows 上是带盘符的真实形态。
func TestProtectedDirs(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".mortise")
	root := t.TempDir()
	p := Policy{Mode: Full, Root: root, Protected: []string{home},
		Rules: []Rule{{Tool: "*", Action: Allow}}}
	cx := func(name string) *toolhub.Cx {
		return &toolhub.Cx{Tool: &toolhub.Tool{Spec: session.ToolSpec{Name: name}}}
	}
	escape, err := filepath.Rel(root, filepath.Join(home, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	path := func(s string) string { b, _ := json.Marshal(map[string]string{"path": s}); return string(b) }
	cmd := func(s string) string { b, _ := json.Marshal(map[string]string{"command": s}); return string(b) }
	cases := []struct {
		name, tool, args string
		deny             bool
	}{
		{"读 home 下文件", "read_file", path(filepath.Join(home, "sessions.db")), true},
		{"home 本身", "list_dir", path(home), true},
		{"相对路径跳出到 home", "read_file", path(escape), true},
		{"前缀相同的兄弟目录不算", "read_file", path(filepath.Join(home+"-old", "x")), false},
		{"工作区文件", "read_file", path("src/a.go"), false},
		{"命令直接读", "shell", cmd("cat " + filepath.Join(home, "config.toml")), true},
		{"复合命令任一段", "shell", cmd("ls && type " + filepath.Join(home, "keys")), true},
		{"启动器内层", "shell", cmd("bash -c 'cp " + filepath.ToSlash(filepath.Join(home, "db")) + " /tmp'"), true},
		{"普通命令", "shell", cmd("go test ./..."), false},
	}
	for _, c := range cases {
		d := p.Decide(cx(c.tool), json.RawMessage(c.args))
		if (d.Action == Deny) != c.deny {
			t.Errorf("%s：得到 %s（%s）", c.name, d.Action, d.Reason)
		}
	}
}

func TestProtectedDirectoryLinks(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	link := filepath.Join(root, "alias")
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, home).CombinedOutput(); err != nil {
			t.Skipf("建不了 junction：%v %s", err, out)
		}
	} else if err := os.Symlink(home, link); err != nil {
		t.Skipf("建不了符号链接：%v", err)
	}
	for _, test := range []struct {
		tool, protected, path string
		want                  toolhub.DecisionAction
	}{
		{"list_dir", home, "alias", toolhub.DecisionDeny},
		{"read_file", home, filepath.Join(link, "sessions.db"), toolhub.DecisionDeny},
		{"write_file", home, filepath.Join("alias", "new", "config.toml"), toolhub.DecisionDeny},
		{"read_file", link, filepath.Join(home, "config.toml"), toolhub.DecisionDeny},
		{"read_file", home, filepath.Join("alias-old", "data"), toolhub.DecisionAllow},
	} {
		policy := Policy{Mode: Full, Root: root, Protected: []string{test.protected}, Rules: []Rule{{Tool: "*", Action: Allow}}}
		auth := Authorizer(func(string) Policy { return policy })
		cx := &toolhub.Cx{Tool: &toolhub.Tool{Spec: session.ToolSpec{Name: test.tool}}, Approved: true}
		args, err := json.Marshal(map[string]string{"path": test.path})
		if err != nil {
			t.Fatal(err)
		}
		decision, err := auth.Authorize(context.Background(), cx, args)
		if err != nil || decision.Action != test.want {
			t.Errorf("%s %s：得到 %+v，期望 %v，错误 %v", test.tool, test.path, decision, test.want, err)
		}
	}
}

// Windows 写法：反斜杠、大小写都归一。
func TestProtectedDirsWindowsForm(t *testing.T) {
	old := foldCase
	foldCase = true
	defer func() { foldCase = old }()
	p := Policy{Mode: Full, Protected: []string{`C:\Users\U\.mortise`}}
	cx := &toolhub.Cx{Tool: &toolhub.Tool{Spec: session.ToolSpec{Name: "shell"}}}
	d := p.Decide(cx, json.RawMessage(`{"command":"type c:/users/u/.MORTISE/keys.json"}`))
	if d.Action != Deny {
		t.Fatalf("Windows 写法应被拒：%s（%s）", d.Action, d.Reason)
	}
}

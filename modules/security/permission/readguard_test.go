package permission_test

// 读类工具的"目录外"条件（Mortise docs/98 6.1 第 3 条、7.2 第 2 项）：
// workspace 档位下目录内读放行、目录外读询问；目录外是受保护目录时任何档位都拒绝；
// ask / read-only / full 读目录外不询问；shell 读目录外不受影响（命令执行不在权限项里）。

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Sevyn17/tenon/modules/security/permission"
	"github.com/Sevyn17/tenon/modules/tools/fs"
	"github.com/Sevyn17/tenon/modules/tools/shell"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

func TestReadOutsideWorkdir(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	items := map[string]toolhub.Item{}
	for _, it := range append(fs.Items(root), shell.Items()...) {
		items[it.ID] = it
	}
	tools := map[string]*toolhub.Tool{}
	for _, tl := range []*toolhub.Tool{
		fs.ReadFile(root).WithItems(fs.ItemRead),
		fs.Grep(root).WithItems(fs.ItemRead),
		fs.Glob(root).WithItems(fs.ItemRead),
		fs.ListDir(root).WithItems(fs.ItemRead),
	} {
		tools[tl.Spec.Name] = tl
	}
	for _, tl := range shell.NewShell(root).Tools() {
		tools[tl.Spec.Name] = tl
	}
	// decide 按给定的工作目录判定（root = 工作目录；"" = 无目录会话）。
	decide := func(p permission.Policy, tool string, args map[string]any) permission.Decision {
		t.Helper()
		tl, ok := tools[tool]
		if !ok {
			t.Fatalf("没有工具 %s", tool)
		}
		var its []toolhub.Item
		for _, id := range tl.Items {
			its = append(its, items[id])
		}
		raw, _ := json.Marshal(args)
		return p.Decide(&toolhub.Cx{SessionID: "s", CallID: "c1", Tool: tl, Items: its, Args: raw}, raw)
	}
	ws := func() permission.Policy { return permission.Policy{Mode: permission.Workspace, Root: root} }

	readers := []string{"read_file", "grep", "glob", "list_dir"}
	outFile := filepath.Join(outside, "b.txt")
	relOut, err := filepath.Rel(root, outFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range readers {
		// workspace：目录内读不询问。
		if d := decide(ws(), tool, map[string]any{"path": "src/a.txt"}); d.Action != allow {
			t.Errorf("workspace × %s 读目录内：得到 %s，期望 allow（%s）", tool, d.Action, d.Reason)
		}
		// 不带 path（默认工作目录）也是目录内。
		if d := decide(ws(), tool, map[string]any{"pattern": "x"}); d.Action != allow {
			t.Errorf("workspace × %s 不带 path：得到 %s，期望 allow（%s）", tool, d.Action, d.Reason)
		}
		// workspace：目录外读询问（绝对路径与相对路径越界）。
		for _, p := range []string{outFile, relOut, outside} {
			if d := decide(ws(), tool, map[string]any{"path": p}); d.Action != ask {
				t.Errorf("workspace × %s 读目录外 %s：得到 %s，期望 ask（%s）", tool, p, d.Action, d.Reason)
			}
		}
		// 无目录会话：没有"目录内"，读也要询问。
		if d := decide(permission.Policy{Mode: permission.Workspace}, tool, map[string]any{"path": outFile}); d.Action != ask {
			t.Errorf("无目录会话 × %s：得到 %s，期望 ask（%s）", tool, d.Action, d.Reason)
		}
		// ask / read-only / full：读目录外保持现状，不询问。
		for _, m := range []permission.Mode{permission.Ask, permission.ReadOnly, permission.Full} {
			p := permission.Policy{Mode: m, Root: root}
			if d := decide(p, tool, map[string]any{"path": outFile}); d.Action != allow {
				t.Errorf("%s × %s 读目录外：得到 %s，期望 allow（%s）", m, tool, d.Action, d.Reason)
			}
		}
		// 目录外是受保护目录：任何档位都拒绝。
		home := filepath.Join(outside, ".mortise")
		for _, m := range permission.Builtins {
			p := permission.Policy{Mode: m, Root: root, Protected: []string{home}}
			if d := decide(p, tool, map[string]any{"path": filepath.Join(home, "sessions.db")}); d.Action != deny {
				t.Errorf("%s × %s 读受保护目录：得到 %s，期望 deny（%s）", m, tool, d.Action, d.Reason)
			}
		}
	}
	// shell 仍能读工作目录外的文件：命令执行不在权限项里，这一层没有读边界。
	if d := decide(ws(), "shell", map[string]any{"command": "type " + outFile}); d.Action != allow {
		t.Errorf("workspace × shell 读目录外：得到 %s，期望 allow（%s）", d.Action, d.Reason)
	}
}

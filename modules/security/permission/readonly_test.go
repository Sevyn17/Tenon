package permission_test

// 只读档位（Mortise docs/89 K3：计划模式删除后，"只计划不改动"由内置 read-only 档位表达）。
// 写文件工具在判定阶段被拒；shell 判定为询问，即使批准，命令也在 read-only 沙箱里执行，写不进文件。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sevyn17/tenon/modules/security/permission"
	"github.com/Sevyn17/tenon/modules/security/sandbox"
	"github.com/Sevyn17/tenon/modules/tools/shell"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

func TestReadOnlyModeRejectsWrites(t *testing.T) {
	r := newMatrixRig(t)
	ro := permission.Policy{Mode: permission.ReadOnly}

	// 写文件工具：工作目录内外都拒绝。
	for _, p := range []string{"src/a.txt", filepath.Join(r.outside, "b.txt")} {
		if d := r.decide(t, ro, "write_file", map[string]string{"path": p, "content": "x"}); d.Action != deny {
			t.Errorf("read-only 写 %s：得到 %s，期望 deny（%s）", p, d.Action, d.Reason)
		}
	}
	// shell 不直接放行。
	if d := r.decide(t, ro, "shell", map[string]string{"command": "echo x > a.txt"}); d.Action == allow {
		t.Fatalf("read-only 下 shell 不应直接放行（%s）", d.Reason)
	}
	// 档位给 shell 的沙箱是 read-only。
	if sb := ro.SandboxOf("shell"); sb != toolhub.SandboxReadOnly {
		t.Fatalf("read-only 档位的沙箱应为 read-only，得到 %s", sb)
	}

	// 用户批准之后，shell 写操作仍被 read-only 沙箱挡住。
	if !sandbox.PlatformSupported() {
		t.Skip("本平台没有受限沙箱实现")
	}
	root := t.TempDir()
	sh := shell.NewShell(root)
	sh.Sandbox = &sandbox.Sandbox{Root: root}
	sh.ModeFor = func(string) toolhub.SandboxMode { return ro.SandboxOf("shell") }
	var tool *toolhub.Tool
	for _, tl := range sh.Tools() {
		if tl.Spec.Name == "shell" {
			tool = tl
		}
	}
	target := filepath.Join(root, "ro.txt")
	args, _ := json.Marshal(map[string]string{"command": "echo x > ro.txt"})
	if _, err := tool.Call(context.Background(), &toolhub.Cx{SessionID: "s", Tool: tool, Approved: true}, args); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); err == nil {
		t.Fatal("read-only 档位下 shell 不应能写文件")
	}
}

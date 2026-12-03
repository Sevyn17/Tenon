package tenon

import (
	"context"
	"testing"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

func newTestTool(name string) Tool {
	return Func(name, "测试", func(ctx context.Context, args struct{}) (any, error) { return "", nil })
}

// Dangerous 交给权限组件判定（不是 NoAuth），Risk 记为 Dangerous。
func TestDangerousNeedsAuth(t *testing.T) {
	tool := newTestTool("rm").Dangerous()
	if tool.t.Risk != toolhub.Dangerous {
		t.Fatalf("Risk 应为 Dangerous，实际 %v", tool.t.Risk)
	}
	if tool.t.NoAuth {
		t.Fatal("Dangerous 不应标 NoAuth")
	}
	if w := newTestTool("w").Writes(); w.t.NoAuth || w.t.Risk != toolhub.Write {
		t.Fatalf("Writes 应交给权限组件、Risk 为 Write：%+v", w.t)
	}
}

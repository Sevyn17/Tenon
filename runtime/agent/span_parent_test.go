package agent

import (
	"testing"

	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// 子调用（<父>#<n>）的 span 挂在父调用下，普通调用挂在步骤下。
func TestHubSpanParent(t *testing.T) {
	a := &Agent{}
	a.tools.setStep("step-1", 3)
	a.HubSpan(toolhub.SpanEvent{CallID: "c1", Tool: "run_code"})
	a.HubSpan(toolhub.SpanEvent{CallID: "c1#1", Tool: "read_file"})
	if len(a.tools.spans) != 2 {
		t.Fatalf("spans = %d", len(a.tools.spans))
	}
	for _, sp := range a.tools.spans { // 工具 span 记当前 step 的回合（Mortise docs/86 G12）
		if sp.Turn != 3 {
			t.Fatalf("%s turn = %d", sp.ID, sp.Turn)
		}
	}
	if p := a.tools.spans[0].Parent; p != "step-1" {
		t.Fatalf("父调用 parent = %q", p)
	}
	if p := a.tools.spans[1].Parent; p != "tool-c1" {
		t.Fatalf("子调用 parent = %q", p)
	}
}

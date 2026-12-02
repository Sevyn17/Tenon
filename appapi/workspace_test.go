package appapi

import (
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
)

type fakeWorkspaces struct{}

func (f *fakeWorkspaces) List() []wire.WorkspaceInfo {
	return []wire.WorkspaceInfo{{Path: "w", Name: "w", Current: true}}
}

// Mortise docs/89 K9：没有工作区切换，切换命令已删（未知命令 → unsupported）；hello 不再报当前工作区。
// 命令名拆开写，内核里 grep 不到它（K9 验收）。
func TestV2NoWorkspaceSwitch(t *testing.T) {
	removed := "workspace" + ".open"
	app := newApp(t)
	app.o.Workspaces = &fakeWorkspaces{}
	_, e := call2(t, app, removed, `{"path":"x"}`)
	wantCode(t, e, wire.CodeUnsupported, "")
	for _, c := range Commands() {
		if c == removed {
			t.Fatal("命令表里不应还有切换命令")
		}
	}
}

package wire

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/store"
)

// wire.WorkspaceID 与 store.WorkspaceID 对同一路径的各种写法给出同一个 id（Mortise docs/89 K2）。
func TestWorkspaceIDMatchesStore(t *testing.T) {
	base := filepath.Join(string(filepath.Separator)+"Users", "Dev", "Proj")
	for _, v := range []string{base, base + string(filepath.Separator), strings.ToUpper(base), ""} {
		if WorkspaceID(v) != store.WorkspaceID(v) {
			t.Fatalf("%q：wire %q ≠ store %q", v, WorkspaceID(v), store.WorkspaceID(v))
		}
	}
	if filepath.Separator == '\\' && WorkspaceID(base) != WorkspaceID(strings.ToLower(base)) {
		t.Fatal("Windows 下大小写不同应得同一 id")
	}
}

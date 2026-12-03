package toolhub

// 「按型取值」的判断收进 Item 自身：调用方只问语义（NeedsLevel），不再问类型。

import (
	"testing"
)

// NeedsLevel：只有 level 型要「级别」，其它型要「动作」。
func TestItemNeedsLevel(t *testing.T) {
	cases := []struct {
		typ  ItemType
		want bool
	}{
		{ItemSwitch, false},
		{ItemMatch, false},
		{ItemLevel, true},
	}
	for _, c := range cases {
		it := Item{Type: c.typ}
		if got := it.NeedsLevel(); got != c.want {
			t.Errorf("Type=%s NeedsLevel()=%v，期望 %v", c.typ, got, c.want)
		}
	}
}

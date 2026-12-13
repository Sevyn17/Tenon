package session

// 窗口化内核（base = 压缩点）的回退：回退会用到窗口之前的条目时拒绝并保持状态不变，
// 由宿主从 0 重读整份日志后再回退（Mortise docs/98 5.9）。

import (
	"errors"
	"testing"
)

// windowedTwoCompactions 造一个两次压缩的会话并按第二次的压缩点开窗：
// 记录 a b c d（下标 0–3），第一次压缩 upto=2（条目在下标 4），记录 e f（下标 5、6），
// 第二次压缩 upto=4（条目在下标 7），记录 g（下标 8）。窗口 = [4, 9)，
// 里面留着第一次压缩的条目（upto=2，早于窗口起点）。
func windowedTwoCompactions(t *testing.T) (*Core, Snapshot) {
	t.Helper()
	h := newHarness(t, 8)
	for _, s := range []string{"a", "b", "c", "d"} {
		if err := h.core.Record(txt(s), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.core.Compact(txt("s1"), 2, nil); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"e", "f"} {
		if err := h.core.Record(txt(s), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.core.Compact(txt("s2"), 4, nil); err != nil {
		t.Fatal(err)
	}
	if err := h.core.Record(txt("g"), nil); err != nil {
		t.Fatal(err)
	}
	snap := h.core.Snapshot()
	c, err := Restore(Snapshot{Header: snap.Header, Base: 4, Entries: snap.Entries[4:]})
	if err != nil {
		t.Fatal(err)
	}
	return c, snap
}

// 回退截掉压缩条目、更早的压缩点早于窗口起点：拒绝（ErrBadRewind），状态不变。
// 截到下标 5 会截掉第二次压缩条目，上一次压缩点 2 在窗口起点 4 之前，窗口里放不下 [2, 4)。
func TestRewindWindowedEarlierCompactionBeforeWindow(t *testing.T) {
	c, full := windowedTwoCompactions(t)
	if err := c.Rewind(5); !errors.Is(err, ErrBadRewind) {
		t.Fatalf("更早的压缩点早于窗口起点时应 ErrBadRewind：%v", err)
	}
	s := c.Snapshot()
	if s.Header.CompactionBase != 4 || s.Header.LogLen != 9 || s.Base != 4 || len(s.Entries) != 5 {
		t.Fatalf("被拒的回退不应改状态：base=%d 条数=%d log_len=%d compaction_base=%d",
			s.Base, len(s.Entries), s.Header.LogLen, s.Header.CompactionBase)
	}
	// 宿主从 0 重读后同样的回退成功，压缩点退回 2。
	f, err := Restore(full)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Rewind(5); err != nil {
		t.Fatalf("全长内核回退应成功：%v", err)
	}
	if s := f.Snapshot(); s.Header.CompactionBase != 2 || s.Header.LogLen != 5 {
		t.Fatalf("压缩点应退回 2、剩 5 条：log_len=%d compaction_base=%d", s.Header.LogLen, s.Header.CompactionBase)
	}
}

// 回退点在窗口之前或正好是窗口起点：拒绝，状态不变。
func TestRewindWindowedTargetBeforeWindow(t *testing.T) {
	for _, to := range []int{2, 4} {
		c, _ := windowedTwoCompactions(t)
		if err := c.Rewind(to); !errors.Is(err, ErrBadRewind) {
			t.Fatalf("Rewind(%d) 应 ErrBadRewind：%v", to, err)
		}
		if s := c.Snapshot(); s.Header.CompactionBase != 4 || s.Header.LogLen != 9 || len(s.Entries) != 5 {
			t.Fatalf("Rewind(%d) 被拒后状态应不变：%+v", to, s.Header)
		}
	}
}

// 窗口内的回退不碰压缩条目：照常成功。截到下标 8 只去掉 g。
func TestRewindWindowedInsideWindow(t *testing.T) {
	c, _ := windowedTwoCompactions(t)
	if err := c.Rewind(8); err != nil {
		t.Fatalf("窗口内回退应成功：%v", err)
	}
	if s := c.Snapshot(); s.Header.CompactionBase != 4 || s.Header.LogLen != 8 || len(s.Entries) != 4 {
		t.Fatalf("应剩 [4,8)、压缩点不变：base=%d 条数=%d log_len=%d compaction_base=%d",
			s.Base, len(s.Entries), s.Header.LogLen, s.Header.CompactionBase)
	}
}

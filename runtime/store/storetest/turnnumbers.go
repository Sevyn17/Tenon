package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// testTurnNumbers 可选的 TurnLister（Mortise docs/98 5.9）：日志里还在的回合号升序、去重，与扫 Entries 得到的回合集合一致；
// 空日志与未知会话返回空；回退截掉的回合不再列出。
func testTurnNumbers(t *testing.T, st store.Store) {
	tl, ok := st.(store.TurnLister)
	if !ok {
		t.Skip("存储未实现可选的 TurnLister")
	}
	ctx := context.Background()
	c := newCore()
	create(t, st, store.SessionMeta{Workdir: "w", ID: "tn"}, c)
	if got, err := tl.TurnNumbers(ctx, "tn"); err != nil || len(got) != 0 {
		t.Fatalf("空日志应返回空：%v %v", got, err)
	}
	if got, err := tl.TurnNumbers(ctx, "nope"); err != nil || len(got) != 0 {
		t.Fatalf("未知会话应返回空：%v %v", got, err)
	}
	for _, text := range []string{"一", "二", "三", "四"} {
		n, err := c.Input(txt(text), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ModelDone(n.Model.RequestID, n.ID, session.AssistantItem{Content: txt("re:" + text)}, session.StopReason{V: "stop"}); err != nil {
			t.Fatal(err)
		}
	}
	n := commitAll(t, st, "tn", c, 0, nil)
	// 与「扫 Entries 得到的回合集合」一致：扫当前日志条目去重、升序。
	want := func() []uint32 {
		var out []uint32
		for _, e := range c.Snapshot().Entries {
			if !slices.Contains(out, e.Turn) {
				out = append(out, e.Turn)
			}
		}
		slices.Sort(out)
		return out
	}
	check := func(why string) {
		t.Helper()
		got, err := tl.TurnNumbers(ctx, "tn")
		if err != nil {
			t.Fatal(err)
		}
		if w := want(); !slices.Equal(got, w) {
			t.Fatalf("%s：回合号 %v，期望 %v", why, got, w)
		}
	}
	check("写入后")
	// 回退到第 3 回合起点：第 3、4 回合不再存在。
	to := -1
	for i, e := range c.Snapshot().Entries {
		if e.Turn == 3 {
			to = i
			break
		}
	}
	if to < 0 {
		t.Fatal("没有第 3 回合")
	}
	if err := c.Rewind(to); err != nil {
		t.Fatal(err)
	}
	s := c.Snapshot()
	if err := st.Commit(ctx, store.Checkpoint{SessionID: "tn", ExpectLogLen: n, TruncateFrom: &to, AppendFrom: to,
		Header: s.Header, RunState: "idle"}); err != nil {
		t.Fatal(err)
	}
	check("回退后")
	if got, _ := tl.TurnNumbers(ctx, "tn"); slices.Contains(got, 3) {
		t.Fatalf("回退截掉的回合不应再列出：%v", got)
	}
}

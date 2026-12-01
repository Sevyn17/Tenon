package host

import (
	"context"
	"errors"
	"testing"
)

// 只读查询（Mortise docs/89 §3.4）：回合边界按回合号升序，rewind 截掉的回合不在结果里；不存在的会话 not_found。
func TestQueryTurnsAndWorkdir(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	hd := mustOpen(t, r.h, "s1")
	for _, text := range []string{"一", "二", "三"} {
		if err := hd.Do(Command{Kind: Send, Text: text}); err != nil {
			t.Fatal(err)
		}
		if err := hd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := r.h.Turns(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 3 || ts[0].Turn != 1 || ts[2].Turn != 3 || ts[0].Start != 0 || ts[1].Start <= ts[0].Start {
		t.Fatalf("回合边界：%+v", ts)
	}
	if r.h.InTurn("s1") {
		t.Fatal("空闲会话不应在回合中")
	}
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 2}); err != nil {
		t.Fatal(err)
	}
	ts, err = r.h.Turns(ctx, "s1")
	if err != nil || len(ts) != 1 || ts[0].Turn != 1 {
		t.Fatalf("rewind 后只剩第 1 回合：%+v %v", ts, err)
	}
	if _, err := r.h.SessionWorkdir(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Turns(ctx, "nope"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("不存在的会话：%v", err)
	}
	if _, err := r.h.SessionWorkdir(ctx, "nope"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("不存在的会话：%v", err)
	}
}

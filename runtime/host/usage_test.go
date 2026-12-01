package host

// K5（Mortise docs/89 §11.2）：内核不记预算账，每回合结束发 usage 事件（会话 id、回合号、本回合用量）；
// Cancel 只取消本会话并发 session.cancelled。

import (
	"context"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/session"
)

func TestTurnEndPublishesUsage(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{usage: session.Usage{Input: 10, Output: 5, CacheRead: 2}})
	r.h.Bus = bus.New(64)
	sub := r.h.Bus.Subscribe(ctx, bus.Filter{Kinds: []string{EventUsage}})
	defer sub.Close()
	hd := mustOpen(t, r.h, "s1")
	if err := hd.Do(Command{Kind: Send, ItemID: NewItemID(), Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-sub.C():
		u, ok := e.Data.(Usage)
		if !ok || e.Session != "s1" || u.Session != "s1" || u.Turn == 0 || u.Input != 10 || u.Output != 5 || u.CacheRead != 2 || u.Total() != 17 {
			t.Fatalf("usage 事件 = %+v %+v", e, e.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("回合结束应发 usage 事件")
	}
}

func TestCancelPublishesCancelled(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	r.h.Bus = bus.New(64)
	sub := r.h.Bus.Subscribe(ctx, bus.Filter{Kinds: []string{EventCancelled}})
	defer sub.Close()
	hd := mustOpen(t, r.h, "s1")
	if err := hd.Do(Command{Kind: Cancel}); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-sub.C():
		if e.Session != "s1" {
			t.Fatalf("取消事件 = %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Cancel 应发 session.cancelled")
	}
}

package appapi

// 压缩过的会话里回退 / 分叉到压缩点之前（Mortise docs/98 5.9）：session.rewind {to_turn} 与 session.fork {upto_turn}。

import (
	"context"
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// seedCompacted 直接在存储里建一个压缩过的会话：四回合（每回合 2 条），压缩点 = 第 3 回合起点（下标 4），
// 压缩条目在下标 6，第 4 回合在下标 7、8。
func seedCompacted(t *testing.T, db store.Store, id string) {
	t.Helper()
	c := session.New(&session.Config{Model: "m", Policy: session.DefaultPolicy()})
	ask := func(q string) {
		t.Helper()
		n, err := c.Input(session.Content{session.NewTextPart(q)}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.ModelDone(n.Model.RequestID, n.ID,
			session.AssistantItem{Content: session.Content{session.NewTextPart("re:" + q)}}, session.StopReason{V: "stop"}); err != nil {
			t.Fatal(err)
		}
	}
	ask("a")
	ask("b")
	ask("c")
	if err := c.Compact(session.Content{session.NewTextPart("摘要")}, 4, nil); err != nil {
		t.Fatal(err)
	}
	ask("d")
	s := c.Snapshot()
	if err := db.CreateSession(context.Background(), store.SessionMeta{ID: id}, s.Header, s.Entries); err != nil {
		t.Fatal(err)
	}
}

func TestV2RewindAndForkBeforeCompactionPoint(t *testing.T) {
	app := newApp(t)
	seedCompacted(t, app.o.DB, "s")
	seedCompacted(t, app.o.DB, "t")

	// 回退到压缩点之前的回合：截到第 2 回合起点（下标 2），压缩条目被截掉，压缩点退回 0。
	rr, e := call2(t, app, "session.rewind", `{"session":"s","to_turn":2}`)
	if e != nil {
		t.Fatalf("回退到压缩点之前应成功：%+v", e)
	}
	if rr.(wire.RewindResult).To != 2 {
		t.Fatalf("应截到下标 2：%+v", rr)
	}
	out, e := call2(t, app, "session.get", `{"session":"s"}`)
	if e != nil {
		t.Fatal(e)
	}
	if log := out.(wire.SessionSnapshot).Log; log.Len != 2 || log.Base != 0 {
		t.Fatalf("应剩 2 条、无压缩点：%+v", log)
	}
	// 再退到第 1 回合起点。
	if rr, e = call2(t, app, "session.rewind", `{"session":"s","to_turn":1}`); e != nil || rr.(wire.RewindResult).To != 0 {
		t.Fatalf("回退到第 1 回合：%+v %+v", rr, e)
	}

	// 分叉到压缩点之前：分叉读整份日志，照常成功。
	f, e := call2(t, app, "session.fork", `{"session":"t","to":"f","upto_turn":2}`)
	if e != nil {
		t.Fatalf("分叉到压缩点之前应成功：%+v", e)
	}
	if log := f.(wire.SessionSnapshot).Log; log.Len != 2 {
		t.Fatalf("分叉会话应带前 2 条：%+v", log)
	}
	// 分叉到压缩点之后（第 4 回合起点，下标 7）：压缩条目在下标 6，不在截断范围里，压缩点保留。
	g, e := call2(t, app, "session.fork", `{"session":"t","to":"g","upto_turn":4}`)
	if e != nil {
		t.Fatalf("分叉到压缩点之后应成功：%+v", e)
	}
	if log := g.(wire.SessionSnapshot).Log; log.Len != 7 || log.Base != 4 {
		t.Fatalf("分叉会话应带 7 条、压缩点 4：%+v", log)
	}
	// 来源会话不受影响。
	out, e = call2(t, app, "session.get", `{"session":"t"}`)
	if e != nil {
		t.Fatal(e)
	}
	if log := out.(wire.SessionSnapshot).Log; log.Len != 9 || log.Base != 4 {
		t.Fatalf("来源会话不应被改：%+v", log)
	}
}

package host

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// Mortise docs/89 K9：没有「当前工作区」。Open 新建的会话不带目录（无目录会话），
// 同一宿主能打开任何目录的会话；会话行原样不变。
func TestOpenAnyWorkdir(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	if _, err := r.h.Open(ctx, "cli-1"); err != nil {
		t.Fatal(err)
	}
	l, err := r.db.Load(ctx, "cli-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.Meta.Workdir != "" {
		t.Fatalf("Open 新建的会话应无目录：%+v", l.Meta)
	}
	c := session.New(&session.Config{Model: "m", Policy: session.DefaultPolicy()})
	for _, s := range []struct{ id, wd string }{{"a", "wa"}, {"b", "wb"}} {
		if err := r.db.CreateSession(ctx, store.SessionMeta{ID: s.id, Workdir: s.wd, Title: s.id}, c.Snapshot().Header, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := r.h.Open(ctx, s.id); err != nil {
			t.Fatalf("打开目录 %s 的会话：%v", s.wd, err)
		}
		l, err := r.db.Load(ctx, s.id, nil)
		if err != nil || l.Meta.Workdir != s.wd {
			t.Fatalf("会话行不应被改写：%+v %v", l.Meta, err)
		}
	}
}

// CreateIn 原样记工作目录；空 = 无目录会话。
func TestCreateInWorkdir(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	if _, err := r.h.CreateIn(ctx, "s1", "", `C:\Proj\App`, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.CreateIn(ctx, "s2", "", "", nil); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"s1": `C:\Proj\App`, "s2": ""} {
		l, err := r.db.Load(ctx, id, nil)
		if err != nil || l.Meta.Workdir != want {
			t.Fatalf("%s 工作目录应为 %q：%+v %v", id, want, l.Meta, err)
		}
	}
}

// 分叉复制来源会话的工作目录（create 不继承，fork 显式复制）。
func TestForkCopiesWorkdir(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, nil, &fakeModel{})
	c := session.New(&session.Config{Model: "m", Policy: session.DefaultPolicy()})
	if err := r.db.CreateSession(ctx, store.SessionMeta{ID: "src", Workdir: "wa"}, c.Snapshot().Header, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Fork(ctx, "src", "child", -1, "fork"); err != nil {
		t.Fatal(err)
	}
	l, err := r.db.Load(ctx, "child", nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.Meta.Workdir != "wa" || !forkedFrom(l.Meta.Meta, "src") {
		t.Fatalf("分叉应复制来源目录 wa：%+v", l.Meta)
	}
}

// forkedFrom 业务键 fork.from 是否为 src。
func forkedFrom(meta json.RawMessage, src string) bool {
	f, ok := store.ForkOf(meta)
	return ok && f.From == src
}

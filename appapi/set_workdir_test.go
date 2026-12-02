package appapi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

// session.set_workdir（Mortise docs/89 §3.3、K2）：回合进行中返回 not_idle 且不改；空闲时立即生效，
// 原样保存（保留大小写），并写一条系统条目；相对路径返回 invalid；空串清除目录（K9 放开）。
func TestSetWorkdir(t *testing.T) {
	app := newApp(t)
	ctx := context.Background()
	if _, e := call2(t, app, "session.create", `{"session":"s"}`); e != nil {
		t.Fatal(e)
	}
	before, err := app.o.DB.Load(ctx, "s", nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "MixedCase Dir")
	args := func(d string) string { return `{"session":"s","workdir":` + quote(d) + `}` }

	_, e := call2(t, app, "session.set_workdir", args("rel/dir"))
	wantCode(t, e, wire.CodeInvalid, "")

	// 回合进行中（停在工具确认上）：not_idle，会话行不变。
	c := app.NewConn(ctx, LocalPrincipal)
	defer c.Close()
	if err := c.Subscribe(ctx, wire.SubscribeArgs{Session: "s"}); err != nil {
		t.Fatal(err)
	}
	waitKind(t, c, wire.EvSynced)
	if _, e := call2(t, app, "session.send", `{"session":"s","text":"call tool","client_id":"c1"}`); e != nil {
		t.Fatal(e)
	}
	opened := waitKind(t, c, wire.EvInteractionOpen)
	_, e = call2(t, app, "session.set_workdir", args(dir))
	wantCode(t, e, wire.CodeNotIdle, "")
	if l, _ := app.o.DB.Load(ctx, "s", nil); l.Meta.Workdir != before.Meta.Workdir {
		t.Fatalf("回合中被拒后不应改目录：%q", l.Meta.Workdir)
	}
	it := opened[len(opened)-1].Data.(wire.Interaction)
	if _, e := call2(t, app, "interaction.respond", `{"interaction":"`+it.ID+`","response":{"approve":false}}`); e != nil {
		t.Fatal(e)
	}
	for {
		evs := waitKind(t, c, wire.EvStateChanged)
		if evs[len(evs)-1].Data.(wire.StateChanged).RunState == wire.RunIdle {
			break
		}
	}

	// 空闲：立即生效，原样保存，写系统条目。
	if _, e := call2(t, app, "session.set_workdir", args(dir)); e != nil {
		t.Fatalf("空闲时应生效：%v", e)
	}
	l, err := app.o.DB.Load(ctx, "s", nil)
	if err != nil || l.Meta.Workdir != dir {
		t.Fatalf("工作目录应原样为 %q：%q %v", dir, l.Meta.Workdir, err)
	}
	last := l.Snapshot.Entries[len(l.Snapshot.Entries)-1]
	if last.Item.Kind != session.KindUser || last.Meta[session.MetaSource] != "system" ||
		!strings.Contains(store.SearchText(last.Item.User.Content), "工作目录已改为 "+dir) {
		t.Fatalf("应写系统条目：%+v", last)
	}
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

// K9：set_workdir "" 清除目录，会话照常能打开、能对话（Mortise docs/89 §12.3a）。
func TestSetWorkdirClear(t *testing.T) {
	app := newApp(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, e := call2(t, app, "session.create", `{"session":"s","workdir":`+quote(dir)+`}`); e != nil {
		t.Fatal(e)
	}
	if l, _ := app.o.DB.Load(ctx, "s", nil); l.Meta.Workdir != dir {
		t.Fatalf("session.create 应记 workdir：%q", l.Meta.Workdir)
	}
	if _, e := call2(t, app, "session.set_workdir", `{"session":"s","workdir":""}`); e != nil {
		t.Fatalf("清除目录应成功：%v", e)
	}
	l, err := app.o.DB.Load(ctx, "s", nil)
	if err != nil || l.Meta.Workdir != "" {
		t.Fatalf("目录应为空：%q %v", l.Meta.Workdir, err)
	}
	if _, e := call2(t, app, "session.get", `{"session":"s"}`); e != nil {
		t.Fatalf("空目录会话应能打开：%v", e)
	}
	c := subscribeLive(t, app, "s")
	sendTurnEnded(t, app, c, "s", "你好")
}

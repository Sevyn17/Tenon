package apphost

// Mortise docs/89 K9 §3.3：hello.workdir 报启动目录（绝对路径），是客户端新会话的缺省目录；
// 缺省由客户端显式传给 session.create，后端不隐式继承——不带 workdir 建的就是无目录会话。

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/store"
)

func TestHelloWorkdirIsStartDirNoInherit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TENON_HOME", home)
	t.Setenv("TENON_BASE_URL", "")
	t.Setenv("TENON_MODEL", "")
	root := t.TempDir()
	wm, err := OpenWorkspaceManager(WorkspaceOptions{Flags: Flags{Workdir: root, MaxSteps: -1},
		RecentPath: filepath.Join(home, "recent.json")})
	if err != nil {
		t.Fatal(err)
	}
	defer wm.Close()
	h := apiCall[wire.HelloResult](t, wm, "hello", `{}`)
	if !filepath.IsAbs(h.Workdir) || !store.SameWorkdir(h.Workdir, root) {
		t.Fatalf("hello.workdir 应是启动目录 %q：%q", root, h.Workdir)
	}
	apiCall[wire.SessionSnapshot](t, wm, "session.create", `{"session":"given","workdir":`+strconv.Quote(h.Workdir)+`}`)
	apiCall[wire.SessionSnapshot](t, wm, "session.create", `{"session":"none"}`)
	db := wm.Current().Runtime.App.Internals().DB
	for id, want := range map[string]string{"given": h.Workdir, "none": ""} {
		l, err := db.Load(context.Background(), id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if l.Meta.Workdir != want {
			t.Fatalf("会话 %s 目录 = %q，期望 %q（不带 workdir 不继承启动目录）", id, l.Meta.Workdir, want)
		}
	}
}

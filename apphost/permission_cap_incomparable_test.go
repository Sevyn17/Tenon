package apphost

// F1 补充：两个互不可比的自定义上限档位（各禁一项）。会话行冻结的上限与定义当前的上限
// 必须各判一层、都生效；不能只挑其中一个当"更严"。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/tenontest/cfgtest"
)

func TestPermissionCapsIncomparableCustomModes(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("TENON_HOME", home)
	t.Setenv("TENON_BASE_URL", "")
	t.Setenv("TENON_MODEL", "")
	modes := filepath.Join(home, "modes")
	if err := os.MkdirAll(modes, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMode := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(modes, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeMode("no-write", "name = \"no-write\"\nbase = \"full\"\n[items]\n\"fs.write\" = { default = \"deny\" }\n")
	writeMode("no-shell", "name = \"no-shell\"\nbase = \"full\"\n[items]\n\"shell.exec\" = { default = \"deny\" }\n")

	rt, err := Start(StartOptions{Flags: Flags{Workdir: root, Yes: true, MaxSteps: -1},
		App: AppOptions{MaxSteps: -1}})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	built, err := rt.BuildApp()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defs := cfgtest.NewMem()
	put := func(name, body string) {
		t.Helper()
		if err := defs.Put(name, "format = \"tenon/v1\"\nid = \""+name+"\"\ndescription = \"t\"\n"+body); err != nil {
			t.Fatal(err)
		}
	}
	built.Builder.Definitions = sessioncfg.Chain(rt.Rt.Defs, defs)

	n := 0
	call := func(id, def, tool, args string) string {
		t.Helper()
		n++
		a, cfg, err := built.Builder.Build(id, def)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.OpenAs(ctx, cfg, store.SessionMeta{Workdir: root, ID: id, AgentID: def}); err != nil {
			t.Fatal(err)
		}
		run := a.Hub.ExecuteIn(ctx, a.Toolset, a.Ctx,
			[]session.ToolCall{{ID: fmt.Sprintf("c%d", n), Name: tool, Args: json.RawMessage(args)}}, nil)
		res, _ := run.Next()
		out := ""
		for _, p := range res.Output.Content {
			out += p.Text
		}
		return out
	}
	write := func(id, def string) string {
		return call(id, def, "write_file", fmt.Sprintf(`{"path":"%s-%d.txt","content":"x"}`, id, n+1))
	}
	shell := func(id, def string) string {
		return call(id, def, "shell", `{"command":"echo x"}`)
	}
	denied := func(out string) bool { return strings.Contains(out, "智能体权限上限") }

	// 建会话时上限 no-write：写被拒，shell 放行。
	put("swap", "[use.permission]\nmode = \"no-write\"\n")
	if out := write("s-swap", "swap"); !denied(out) {
		t.Fatalf("no-write 上限应拒写：%q", out)
	}
	if out := shell("s-swap", "swap"); denied(out) {
		t.Fatalf("no-write 上限不应拒 shell：%q", out)
	}

	// 定义换成互不可比的 no-shell：老会话两层都要生效。
	put("swap", "[use.permission]\nmode = \"no-shell\"\n")
	if out := write("s-swap", "swap"); !denied(out) {
		t.Fatalf("冻结的 no-write 上限不应被新定义放宽：%q", out)
	}
	if out := shell("s-swap", "swap"); !denied(out) {
		t.Fatalf("定义当前的 no-shell 上限应对老会话立即生效：%q", out)
	}

	// 新会话只按新定义：写放行，shell 被拒。
	if out := write("s-swap-new", "swap"); denied(out) {
		t.Fatalf("新会话不应受旧 no-write 约束：%q", out)
	}
	if out := shell("s-swap-new", "swap"); !denied(out) {
		t.Fatalf("新会话应按 no-shell 拒 shell：%q", out)
	}
}

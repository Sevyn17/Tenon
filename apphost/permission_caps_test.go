package apphost

// MN-53（Mortise docs/49）：[use.permission] 可以带多层上限（caps）。互不可比的自定义档位
// 无法压成一个档位串，每一项各判一层、取最严；不存在的档位名按 read-only（fail closed）；
// mode 与 caps 重复时只判一次；只有 mode 的旧配置行为不变；default 不得宽于任何一层。
// 全部走 SessionInit → capDefs → policy 的真实装配路径，不手搓 Policy。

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

// capsEnv 一套带自定义档位 no-write / no-shell（互不可比）的真实运行时；会话档位 full（-yes）。
type capsEnv struct {
	t     *testing.T
	root  string
	built *Built
	defs  cfgtest.Mem
	n     int
}

func newCapsEnv(t *testing.T) *capsEnv {
	t.Helper()
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("TENON_HOME", home)
	t.Setenv("TENON_BASE_URL", "")
	t.Setenv("TENON_MODEL", "")
	modes := filepath.Join(home, "modes")
	if err := os.MkdirAll(modes, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"no-write": "name = \"no-write\"\nbase = \"full\"\n[items]\n\"fs.write\" = { default = \"deny\" }\n",
		"no-shell": "name = \"no-shell\"\nbase = \"full\"\n[items]\n\"shell.exec\" = { default = \"deny\" }\n",
	} {
		if err := os.WriteFile(filepath.Join(modes, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rt, err := Start(StartOptions{Flags: Flags{Workdir: root, Yes: true, MaxSteps: -1}, // -yes：会话档位 full
		App: AppOptions{MaxSteps: -1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.Close() })
	built, err := rt.BuildApp()
	if err != nil {
		t.Fatal(err)
	}
	e := &capsEnv{t: t, root: root, built: built, defs: cfgtest.NewMem()}
	built.Builder.Definitions = sessioncfg.Chain(rt.Rt.Defs, e.defs)
	return e
}

func (e *capsEnv) put(name, body string) {
	e.t.Helper()
	if err := e.defs.Put(name, "format = \"tenon/v1\"\nid = \""+name+"\"\ndescription = \"t\"\n"+body); err != nil {
		e.t.Fatal(err)
	}
}

// buildErr 只构造会话（SessionInit 在这里跑），返回构造错误。
func (e *capsEnv) buildErr(id, def string) error {
	e.t.Helper()
	_, _, err := e.built.Builder.Build(id, def)
	return err
}

// call 构造并打开会话（不存在则建，存在则按会话行恢复），执行一次工具调用，返回结果文本。
// 每次调用用不同的 call id：同会话同 call id 会命中工具结果的幂等记录，不会重新判定。
func (e *capsEnv) call(id, def, tool, args string) string { return e.callUse(id, def, "", tool, args) }

// callUse 同 call；use 非空时把这份 use_config 原样写进新建会话的会话行（模拟产品算好的冻结值）。
func (e *capsEnv) callUse(id, def, use, tool, args string) string {
	e.t.Helper()
	e.n++
	a, cfg, err := e.built.Builder.Build(id, def)
	if err != nil {
		e.t.Fatal(err)
	}
	meta := store.SessionMeta{Workdir: e.root, ID: id, AgentID: def}
	if use != "" {
		meta.UseConfig = json.RawMessage(use)
	}
	if _, err := a.OpenAs(context.Background(), cfg, meta); err != nil {
		e.t.Fatal(err)
	}
	run := a.Hub.ExecuteIn(context.Background(), a.Toolset, a.Ctx,
		[]session.ToolCall{{ID: fmt.Sprintf("c%d", e.n), Name: tool, Args: json.RawMessage(args)}}, nil)
	res, _ := run.Next()
	out := ""
	for _, p := range res.Output.Content {
		out += p.Text
	}
	return out
}

func (e *capsEnv) write(id, def string) string {
	return e.call(id, def, "write_file", fmt.Sprintf(`{"path":"%s-%d.txt","content":"x"}`, id, e.n+1))
}

func (e *capsEnv) shell(id, def string) string {
	return e.call(id, def, "shell", `{"command":"echo x"}`)
}

func deniedByCap(out string) bool { return strings.Contains(out, "智能体权限上限") }

// 两个互不可比的自定义档位：mode 禁写、caps 禁 shell —— 两层都要生效，写文件与 shell 都被拒。
func TestPermissionCapsIncomparableBothDenied(t *testing.T) {
	e := newCapsEnv(t)
	e.put("both", "[use.permission]\nmode = \"no-write\"\ncaps = [\"no-shell\"]\n")
	if out := e.write("s-both", "both"); !deniedByCap(out) {
		t.Fatalf("no-write 上限应拒写：%q", out)
	}
	if out := e.shell("s-both", "both"); !deniedByCap(out) {
		t.Fatalf("caps 里的 no-shell 上限应拒 shell：%q", out)
	}
	// 重开老会话（冻结的 use_config）两层仍在。
	if out := e.shell("s-both", "both"); !deniedByCap(out) {
		t.Fatalf("重开老会话后 caps 上限仍应拒 shell：%q", out)
	}
}

// caps 里有不存在的档位名：按 read-only 处理（fail closed），不因笔误放开。
func TestPermissionCapsUnknownNameFailsClosed(t *testing.T) {
	e := newCapsEnv(t)
	e.put("unknown", "[use.permission]\ncaps = [\"nope\"]\n")
	if out := e.write("s-unknown", "unknown"); !deniedByCap(out) {
		t.Fatalf("不存在的 caps 档位应按 read-only 拒写：%q", out)
	}
	if out := e.shell("s-unknown", "unknown"); !deniedByCap(out) {
		t.Fatalf("不存在的 caps 档位应按 read-only 拒 shell：%q", out)
	}
}

// 只有 mode 的旧配置行为不变：no-write 只拒写，shell 放行。
func TestPermissionCapsModeOnlyUnchanged(t *testing.T) {
	e := newCapsEnv(t)
	e.put("only-mode", "[use.permission]\nmode = \"no-write\"\n")
	if out := e.write("s-only-mode", "only-mode"); !deniedByCap(out) {
		t.Fatalf("no-write 上限应拒写：%q", out)
	}
	if out := e.shell("s-only-mode", "only-mode"); deniedByCap(out) {
		t.Fatalf("只有 mode 时不应拒 shell：%q", out)
	}
}

// mode 与 caps 重复（同一档位出现多次）只判一次：结论不变，且上限原因只带一层。
func TestPermissionCapsDuplicateJudgedOnce(t *testing.T) {
	e := newCapsEnv(t)
	e.put("dup", "[use.permission]\nmode = \"no-write\"\ncaps = [\"no-write\", \"no-shell\", \"no-write\"]\n")
	out := e.write("s-dup", "dup")
	if !deniedByCap(out) {
		t.Fatalf("重复的 no-write 上限应拒写：%q", out)
	}
	if n := strings.Count(out, "智能体权限上限 no-write"); n != 1 {
		t.Fatalf("重复的档位只应判一次（上限原因出现 %d 次）：%q", n, out)
	}
	if out := e.shell("s-dup", "dup"); !deniedByCap(out) {
		t.Fatalf("caps 里的 no-shell 上限应拒 shell：%q", out)
	}
}

// default 不得宽于任何一层上限：caps 里有一层比 default 严时建会话报错。
func TestPermissionCapsDefaultNotWiderThanAnyCap(t *testing.T) {
	e := newCapsEnv(t)
	e.put("bad", "[use.permission]\ndefault = \"workspace\"\ncaps = [\"read-only\"]\n")
	err := e.buildErr("s-bad-default", "bad")
	if err == nil || !strings.Contains(err.Error(), "[use.permission] default") {
		t.Fatalf("default 宽于 caps 上限时应拒绝建会话：%v", err)
	}
	// default 不宽于任何一层时照常建会话。
	e.put("ok", "[use.permission]\ndefault = \"read-only\"\nmode = \"no-write\"\ncaps = [\"no-shell\"]\n")
	if err := e.buildErr("s-ok-default", "ok"); err != nil {
		t.Fatalf("default 不宽于任何一层时应能建会话：%v", err)
	}
}

// 冻结层（会话行 use_config）类型写错时不能静默丢层：caps 不是列表、caps 里有非字符串项、
// mode 不是字符串，一律按 read-only（fail closed）。定义本身不带上限，判定的只有冻结层。
func TestPermissionCapsFrozenLayerTypeErrorFailsClosed(t *testing.T) {
	e := newCapsEnv(t)
	e.put("plain", "")
	for _, tc := range []struct{ name, use string }{
		{"caps-not-list", `{"permission":{"mode":"full","caps":"oops"}}`},
		{"mode-not-string", `{"permission":{"mode":123}}`},
		{"caps-item-not-string", `{"permission":{"caps":["no-shell",123]}}`},
	} {
		id := "s-frozen-" + tc.name
		out := e.callUse(id, "plain", tc.use, "write_file", fmt.Sprintf(`{"path":"%s-%d.txt","content":"x"}`, id, e.n+1))
		if !deniedByCap(out) {
			t.Fatalf("%s：冻结层类型写错应 fail closed（拒写）：%q", tc.name, out)
		}
		if out := e.callUse(id, "plain", tc.use, "shell", `{"command":"echo x"}`); !deniedByCap(out) {
			t.Fatalf("%s：冻结层类型写错应 fail closed（拒 shell）：%q", tc.name, out)
		}
	}
}

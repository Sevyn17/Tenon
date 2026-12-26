package apphost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/modules/security/permission"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/tenontest/cfgtest"
)

func bindingApp(t *testing.T, force string) (*Runtime, *Built) {
	t.Helper()
	t.Setenv("TENON_HOME", t.TempDir())
	t.Setenv("TENON_MODEL", "")
	t.Setenv("TENON_BASE_URL", "")
	defs := cfgtest.NewMem()
	if err := defs.Put("review", "format = \"tenon/v1\"\nid = \"review\"\ndescription = \"review\"\n[use.permission]\ndefault = \"ask\"\n"); err != nil {
		t.Fatal(err)
	}
	rt, err := Start(StartOptions{Flags: Flags{Workdir: t.TempDir(), MaxSteps: -1, Mode: force}, App: AppOptions{MaxSteps: -1, Agents: []sessioncfg.Resolver{defs}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	b, err := rt.BuildApp()
	if err != nil {
		t.Fatal(err)
	}
	return rt, b
}

func checkBinding(t *testing.T, b *Built, id, want string, committed bool) {
	t.Helper()
	args := wire.SessionArgs{Session: id}
	m, err := b.API.ModeGet(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	s, err := b.API.Get(t.Context(), args)
	if err != nil {
		t.Fatal(err)
	}
	p := b.Perms.Policy(id)
	if m.Committed != committed || m.State.Mode != want || s.Mode == nil || *s.Mode != m.State || string(p.Mode) != want || string(p.SandboxOf("shell")) != m.State.Sandbox {
		t.Errorf("%s: want %s committed=%t, got mode=%+v snapshot=%+v policy=%s", id, want, committed, m, s.Mode, p.Mode)
	}
}

func TestT29FirstHeaderAndFork(t *testing.T) {
	rt, b := bindingApp(t, "")
	ctx := t.Context()
	b.Perms.SetDefault(permission.ReadOnly)
	first := map[string]any{}
	rt.Host.Hooks.OnCreate = func(id string, _ host.Origin) error {
		h, err := host.LoadHead(ctx, b.DB, id)
		if err == nil {
			first[id] = h.Snapshot.Header.Ext[permission.ExtMode]
		}
		return err
	}
	if _, err := b.API.Create(ctx, wire.CreateArgs{Session: "blank"}); err != nil {
		t.Fatal(err)
	}
	b.Perms.SetDefault(permission.Workspace)
	if _, err := rt.Host.Fork(ctx, "blank", "fork", -1, "fork"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Host.ForkAs(ctx, "blank", "reviewer", "review", -1, "side"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Host.Create(ctx, "blank/child", "review", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Host.Open(ctx, "fresh"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"blank": "read-only", "fork": "read-only", "reviewer": "ask", "fresh": "workspace"} {
		if first[id] != want {
			t.Errorf("first header %s: %v want %s", id, first[id], want)
		}
		checkBinding(t, b, id, want, true)
	}
	checkBinding(t, b, "blank/child", "read-only", true)
	if _, err := rt.Host.Fork(ctx, "blank/child", "detached", -1, "fork"); err != nil {
		t.Fatal(err)
	}
	checkBinding(t, b, "detached", "read-only", true)
	if _, err := rt.Host.Fork(ctx, "blank", "fresh/child", -1, "fork"); err != nil {
		t.Fatal(err)
	}
	if first["fresh/child"] != nil || first["blank/child"] != nil {
		t.Fatal("child has independent mode")
	}
	checkBinding(t, b, "fresh/child", "workspace", true)
}

// 从存储快照重新装配，不共享宿主、档位缓存或注册表。真实 SQLite 重开由产品侧复验。
func TestT29Reopen(t *testing.T) {
	ctx := t.Context()
	install := func(b *Built) {
		t.Helper()
		dir := filepath.Join(os.Getenv("TENON_HOME"), "modes")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "guarded.toml"), []byte(`base = "workspace"
[items]
"fs.write" = { default = "ask" }
`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := b.Perms.Reload(); err != nil {
			t.Fatal(err)
		}
	}
	rt, b := bindingApp(t, "")
	install(b)
	b.Perms.SetDefault("guarded")
	m := &bindingModel{} // 只生成文本，留下非空历史
	b.Builder.Inits = append(b.Builder.Inits, func(sc *assemble.SessionCx) error { sc.Agent.Model = m; return nil })
	if _, err := rt.Host.Open(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	hd, err := rt.Host.Open(ctx, "used")
	if err != nil {
		t.Fatal(err)
	}
	if err := hd.Do(host.Command{Kind: host.Send, ItemID: "first", Text: "sample.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Host.Fork(ctx, "used", "branch", -1, "fork"); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"changedDefault", "deletedTemplate"} {
		t.Run(scenario, func(t *testing.T) {
			r, fresh := bindingApp(t, "")
			if scenario == "changedDefault" {
				install(fresh)
			}
			fresh.Perms.SetDefault(permission.Workspace)
			for _, id := range []string{"empty", "used", "branch"} {
				l, err := b.DB.Load(ctx, id, nil)
				if err != nil {
					t.Fatal(err)
				}
				if id != "empty" && len(l.Snapshot.Entries) == 0 {
					t.Fatal("missing history")
				}
				if err := fresh.DB.CreateSession(ctx, l.Meta, l.Snapshot.Header, l.Snapshot.Entries); err != nil {
					t.Fatal(err)
				}
				if _, err := r.Host.OpenExisting(ctx, id); err != nil {
					t.Fatal(err)
				}
				checkBinding(t, fresh, id, "guarded", true)
				p := fresh.Perms.Policy(id)
				if scenario == "deletedTemplate" {
					if p.SandboxOf("shell") != "read-only" || p.Def.Default != "ask" {
						t.Fatalf("%s: unsafe fallback %+v", id, p)
					}
				} else if p.Def.Items["fs.write"].Default != "ask" {
					t.Fatalf("%s: lost write confirmation", id)
				}
			}
			if scenario == "changedDefault" {
				if err := os.Remove(filepath.Join(os.Getenv("TENON_HOME"), "modes", "guarded.toml")); err != nil {
					t.Fatal(err)
				}
				checkBinding(t, fresh, "used", "guarded", true)
				if fresh.Perms.SandboxMode("used") != "read-only" {
					t.Fatal("query did not observe deleted template")
				}
			}
		})
	}
}

func TestT29Force(t *testing.T) {
	rt, b := bindingApp(t, "read-only")
	ctx := t.Context()
	if _, err := rt.Host.Create(ctx, "new", "review", nil); err != nil {
		t.Fatal(err)
	}
	checkBinding(t, b, "new", "read-only", true)
	c := session.New(&session.Config{Model: "test", Policy: session.DefaultPolicy()})
	if err := c.SetExt(permission.ExtMode, "workspace"); err != nil {
		t.Fatal(err)
	}
	if err := b.DB.CreateSession(ctx, store.SessionMeta{ID: "old"}, c.Snapshot().Header, nil); err != nil {
		t.Fatal(err)
	}
	checkBinding(t, b, "old", "read-only", false)
	if _, err := b.API.ModeSet(ctx, wire.ModeSetArgs{Session: "new", Mode: "full"}); err == nil {
		t.Error("force_mode must not be replaced")
	}
	checkBinding(t, b, "new", "read-only", true)
}

// 模型停在工具请求之前，确保配置变动发生在入队后、实际判定前。
type bindingModel struct {
	ready, release chan struct{}
}

func (m *bindingModel) Stream(ctx context.Context, req session.Request, _ func(string)) (session.AssistantItem, session.StopReason, error) {
	last := req.Messages[len(req.Messages)-1]
	if last.Role == "tool" || m.release == nil {
		return session.AssistantItem{Content: session.Content{session.NewTextPart("done")}}, session.StopReason{V: "stop"}, nil
	}
	select {
	case m.ready <- struct{}{}:
	default:
	}
	select {
	case <-m.release:
	case <-ctx.Done():
		return session.AssistantItem{}, session.StopReason{}, ctx.Err()
	}
	args, _ := json.Marshal(map[string]string{"path": last.Content[0].Text, "content": "saved"})
	return session.AssistantItem{ToolCalls: []session.ToolCall{{Name: "write_file", Args: args}}}, session.StopReason{V: "tool_calls"}, nil
}

func TestT29WakeAndQueue(t *testing.T) {
	t.Run("missing", func(t *testing.T) { checkWakeAndQueue(t, false) })
	t.Run("removedAfterAdmission", func(t *testing.T) { checkWakeAndQueue(t, true) })
}

func checkWakeAndQueue(t *testing.T, remove bool) {
	rt, b := bindingApp(t, "")
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	m := &bindingModel{make(chan struct{}, 1), make(chan struct{})}
	b.Builder.Inits = append(b.Builder.Inits, func(sc *assemble.SessionCx) error { sc.Agent.Model = m; return nil })
	_, cfg, err := b.Builder.Build("seed", "")
	if err != nil {
		t.Fatal(err)
	}
	c := session.New(cfg)
	want := "ask"
	var path string
	if remove {
		want = "guarded"
		dir := filepath.Join(os.Getenv("TENON_HOME"), "modes")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(dir, "guarded.toml")
		if err := os.WriteFile(path, []byte(`base = "workspace"`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := b.Perms.Reload(); err != nil {
			t.Fatal(err)
		}
		if err := c.SetExt(permission.ExtMode, want); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SetExt(permission.ExtRules, []string{"write_file"}); err != nil {
		t.Fatal(err)
	}
	if err := b.DB.CreateSession(ctx, store.SessionMeta{ID: "legacy", Workdir: root}, c.Snapshot().Header, nil); err != nil {
		t.Fatal(err)
	}
	checkBinding(t, b, "legacy", want, remove)
	conn := b.API.NewConn(ctx, appapi.LocalPrincipal)
	defer conn.Close()
	if err := conn.Subscribe(ctx, wire.SubscribeArgs{Session: "legacy"}); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(session.Content{session.NewTextPart("wake.txt")})
	if _, err := b.DB.Admit(ctx, "legacy", store.InboxItem{Kind: store.InboxQueued, ItemID: "a", Input: string(body)}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Host.ScanMail(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	hd, ok := rt.Host.Get("legacy")
	if !ok {
		t.Fatal("no actor")
	}
	if err := hd.Do(host.Command{Kind: host.Send, Queue: true, Text: "queued.txt", ItemID: "b"}); err != nil {
		t.Fatal(err)
	}
	b.Perms.SetDefault(permission.Full)
	if remove {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	} // 不调用 Reload，判定时必须自己发现。
	close(m.release)
	denied, ended := 0, 0
	for ended < 2 {
		events, err := conn.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			switch ev.Kind {
			case wire.EvInteractionOpen:
				it := ev.Data.(wire.Interaction)
				no := false
				if it.Approval == nil || it.Approval.Tool != "write_file" {
					t.Fatalf("unexpected approval %+v", it)
				}
				if _, err := b.API.Respond(ctx, wire.RespondArgs{Interaction: it.ID, Response: wire.Response{Approve: &no, Scope: "once"}}); err != nil {
					t.Fatal(err)
				}
				denied++
			case wire.EvTurnEnded:
				ended++
			}
		}
	}
	if denied != 2 {
		t.Errorf("got %d write approvals, want 2", denied)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range hd.Agent().Committed().Entries {
		if r := e.Item.ToolResult; r != nil {
			n++
			if r.Status != session.ToolError {
				t.Errorf("expected rejected write: %+v", r.Status)
			}
		}
	}
	if n != 2 {
		t.Fatalf("tool results: %d", n)
	}
	for _, name := range []string{"wake.txt", "queued.txt"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Errorf("unexpected file %s: %v", name, err)
		}
	}
	checkBinding(t, b, "legacy", want, remove)

	head, err := host.LoadHead(ctx, b.DB, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	saved, ok := head.Snapshot.Header.Ext[permission.ExtMode]
	if ok != remove || remove && saved != want {
		t.Fatalf("unexpected migration: %v", saved)
	}
	selected, err := b.API.ModeSet(ctx, wire.ModeSetArgs{Session: "legacy", Mode: "workspace"})
	if err != nil || !selected.Committed {
		t.Fatalf("explicit selection: %+v %v", selected, err)
	}
	checkBinding(t, b, "legacy", "workspace", true)
	if err := hd.Do(host.Command{Kind: host.Send, ItemID: "control", Text: "control.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "control.txt")); err != nil || string(data) != "saved" {
		t.Fatalf("control write: %q %v", data, err)
	}
}

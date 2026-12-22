package tenon_test

// K9 验收（Mortise docs/89 §4 K9、§3.3、§3.6）：组件按会话取工作目录，一个进程同时服务不同目录的会话。
// 用真实组件（std.Default：fs、shell、permission、sandbox、instructions、prompt……），模型是按最后一条消息
// 决定动作的脚本模型：用户消息 "CALL <工具> <参数 JSON>" → 调这个工具；工具结果 → 回 "done"；其余回 "ok"。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/appapi"
	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/std"
)

type k9Adapter struct {
	mu     sync.Mutex
	system map[string][]string // 会话缓存键 → 每次请求的系统提示全文
}

func (*k9Adapter) Protocol() string { return "k9" }

func (a *k9Adapter) Stream(_ context.Context, r *modelhub.Request, ep modelhub.Endpoint) <-chan modelhub.Event {
	var sys []string
	for _, b := range r.Req.System {
		sys = append(sys, b.Text)
	}
	a.mu.Lock()
	a.system[r.SessionKey] = append(a.system[r.SessionKey], strings.Join(sys, "\n"))
	a.mu.Unlock()
	ch := make(chan modelhub.Event, 2)
	go func() {
		defer close(ch)
		last := r.Req.Messages[len(r.Req.Messages)-1]
		reply := session.AssistantItem{Model: ep.Model, Content: session.Content{session.NewTextPart("ok")}}
		stop := session.StopReason{V: "EndTurn"}
		txt := ""
		for _, p := range last.Content {
			txt += p.Text
		}
		switch {
		case last.Role == "tool":
			reply.Content = session.Content{session.NewTextPart("done")}
		case strings.HasPrefix(txt, "CALL "):
			name, args, _ := strings.Cut(strings.TrimPrefix(txt, "CALL "), " ")
			reply.Content = nil
			reply.ToolCalls = []session.ToolCall{{Name: name, Args: json.RawMessage(args)}}
			stop = session.StopReason{V: "ToolUse"}
		}
		ch <- modelhub.Event{Done: &modelhub.Done{Reply: reply, Stop: stop}}
	}()
	return ch
}

func (a *k9Adapter) systemOf(id string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.system["tenon-"+id]...)
}

type k9Rig struct {
	t   *testing.T
	api *appapi.App
	ad  *k9Adapter
}

func newK9Rig(t *testing.T) *k9Rig {
	t.Helper()
	t.Setenv("TENON_HOME", t.TempDir()) // 应用 home 放临时目录（受保护目录、用户级 AGENTS.md）
	ad := &k9Adapter{system: map[string][]string{}}
	cat := modelhub.NewCatalog()
	if err := cat.Add(modelhub.LayerUser, "k9", modelhub.CatalogFile{
		Provider: map[string]modelhub.Provider{"k9p": {Protocol: "k9"}},
		Model:    map[string]modelhub.Model{"m": {Provider: "k9p", ContextWindow: 100000, MaxOutput: 8192}},
	}); err != nil {
		t.Fatal(err)
	}
	hub := modelhub.New(cat, func(string) (string, error) { return "", nil }, nil)
	if err := hub.RegisterAdapter(ad); err != nil {
		t.Fatal(err)
	}
	// 进程的工作目录与任何会话无关：故意给一个不相干的目录。
	app, err := tenon.New(std.Default(), tenon.WithStore(memstore.New()), tenon.WithWorkdir(t.TempDir()),
		tenon.WithModels(hub, "m"), tenon.WithProtocolUI())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close(context.Background()) })
	return &k9Rig{t: t, api: app.API(), ad: ad}
}

func (r *k9Rig) call(cmd string, args any) json.RawMessage {
	r.t.Helper()
	b, _ := json.Marshal(args)
	out, err := r.api.Call(context.Background(), cmd, b)
	if err != nil {
		r.t.Fatalf("%s %s：%v", cmd, b, err)
	}
	raw, _ := json.Marshal(out)
	return raw
}

func (r *k9Rig) create(id, workdir string) {
	r.t.Helper()
	args := map[string]any{"session": id}
	if workdir != "" {
		args["workdir"] = workdir
	}
	r.call("session.create", args)
}

// k9TurnHang 回合「卡死」的判定上限：只用来区分卡死与慢，不是对回合耗时的断言。
const k9TurnHang = 2 * time.Minute

// turn 发一条消息并跑完回合；回合中挂起的审批按 approve 回答。返回问过几次。
//
// 等的是回合结束的信号（turn.ended 事件）与已提交状态，不是墙钟：回合里真实执行一次 shell，负载高时
// 光是启动 powershell 就可能超过 20 秒（2026-12-11 全量并行复现：20 秒到点时 run_state 仍是 running、
// shell 工具调用还没返回，日志停在「用户消息 + 带工具调用的回答」）。原先的 20 秒上限把「机器慢」当成了
// 「回合没结束」。墙钟只留作卡死检测，到点时把会话卡在哪一步一并报出来。
func (r *k9Rig) turn(id, text string, approve bool) (asked int) {
	r.t.Helper()
	var before wire.SessionSnapshot
	_ = json.Unmarshal(r.call("session.get", map[string]any{"session": id}), &before)
	// 先订阅再发：turn.ended / turn.rejected / interaction.opened 都是易失事件，订阅之后的不漏。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub := r.api.Subscribe(ctx, id, wire.EvTurnEnded, wire.EvTurnRejected, wire.EvInteractionOpen)
	defer sub.Close()
	r.call("session.send", map[string]any{"session": id, "text": text, "client_id": fmt.Sprintf("c-%d", time.Now().UnixNano())})
	hang := time.NewTimer(k9TurnHang)
	defer hang.Stop()
	answered := map[string]bool{}
	events := sub.C()
	for {
		var snap wire.SessionSnapshot
		_ = json.Unmarshal(r.call("session.get", map[string]any{"session": id}), &snap)
		for _, it := range snap.Interactions {
			if answered[it.ID] {
				continue
			}
			answered[it.ID] = true
			asked++
			r.call("interaction.respond", map[string]any{"interaction": it.ID, "response": map[string]any{"approve": approve}})
		}
		if snap.RunState == wire.RunIdle && len(snap.Interactions) == 0 && snap.Log.Len >= before.Log.Len+2 && lastIsReply(r, id) {
			return asked
		}
		select {
		case ev, ok := <-events:
			if !ok { // 订阅断了（跟不上、应用关闭）：之后只靠兜底轮询
				events = nil
				continue
			}
			switch ev.Kind {
			case wire.EvTurnEnded: // 没正常结束的回合立刻报出原因，不等到上限
				if end, _ := ev.Data.(wire.TurnEnded); end.Kind != "done" {
					r.t.Fatalf("会话 %s 的回合 %q 没有正常结束：%s %s %s", id, text, end.Kind, end.Code, end.Message)
				}
			case wire.EvTurnRejected:
				rej, _ := ev.Data.(wire.TurnRejected)
				r.t.Fatalf("会话 %s 的回合 %q 被拒：%s", id, text, rej.Reason)
			}
		case <-time.After(20 * time.Millisecond): // 兜底轮询：turn.ended 在回合收尾提交之前发，收到时已提交状态可能还差一拍
		case <-hang.C:
			r.t.Fatalf("会话 %s 的回合 %q 在 %v 内没有结束（疑似卡死）：%s", id, text, k9TurnHang, k9Where(r, id, before))
		}
	}
}

// k9Where 会话现在卡在哪一步（回合没在上限内结束时用）：运行状态、日志长度、进行中的工具、最后几条条目。
func k9Where(r *k9Rig, id string, before wire.SessionSnapshot) string {
	var snap wire.SessionSnapshot
	_ = json.Unmarshal(r.call("session.get", map[string]any{"session": id}), &snap)
	var tools []string
	if snap.Live != nil {
		for _, tl := range snap.Live.Tools {
			tools = append(tools, tl.Name)
		}
	}
	var es wire.EntriesResult
	_ = json.Unmarshal(r.call("session.entries", map[string]any{"session": id, "tail": 4}), &es)
	kinds := make([]string, 0, len(es.Entries))
	for _, e := range es.Entries {
		kinds = append(kinds, e.Item.Kind)
	}
	return fmt.Sprintf("run_state=%s，日志 %d→%d，待答交互 %d，进行中的工具 %v，最后几条 %v",
		snap.RunState, before.Log.Len, snap.Log.Len, len(snap.Interactions), tools, kinds)
}

// lastIsReply 会话最后一条是模型的最终回答（不带工具调用）：回合确实跑完了。
func lastIsReply(r *k9Rig, id string) bool {
	var es wire.EntriesResult
	_ = json.Unmarshal(r.call("session.entries", map[string]any{"session": id, "tail": 1}), &es)
	if len(es.Entries) == 0 {
		return false
	}
	it := es.Entries[len(es.Entries)-1].Item
	return it.Kind == "assistant" && len(it.ToolCalls) == 0
}

func callArgs(tool string, a map[string]string) string {
	b, _ := json.Marshal(a)
	return "CALL " + tool + " " + string(b)
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读 %s：%v", p, err)
	}
	return string(b)
}

// fs 能经权限读写目录外的绝对路径；workspace 档位下目录内读写自动通过、目录外读写询问（批准后写成）、拒绝后不写。
func TestK9OutsideAbsPathGoesThroughPermission(t *testing.T) {
	r := newK9Rig(t)
	in, out := t.TempDir(), t.TempDir()
	r.create("s", in)

	if n := r.turn("s", callArgs("write_file", map[string]string{"path": "a.txt", "content": "in"}), true); n != 0 {
		t.Fatalf("目录内写应自动通过，问了 %d 次", n)
	}
	if mustRead(t, filepath.Join(in, "a.txt")) != "in" {
		t.Fatal("相对路径应按会话目录解析")
	}
	denied := filepath.Join(out, "denied.txt")
	if n := r.turn("s", callArgs("write_file", map[string]string{"path": denied, "content": "x"}), false); n != 1 {
		t.Fatalf("目录外写应询问一次，问了 %d 次", n)
	}
	if _, err := os.Stat(denied); err == nil {
		t.Fatal("拒绝后不应写入")
	}
	ok := filepath.Join(out, "b.txt")
	if n := r.turn("s", callArgs("write_file", map[string]string{"path": ok, "content": "out"}), true); n != 1 {
		t.Fatalf("目录外写应询问一次，问了 %d 次", n)
	}
	if mustRead(t, ok) != "out" {
		t.Fatal("批准后应写到目录外的绝对路径")
	}
	// 读目录外的绝对路径：workspace 档位下询问一次（Mortise docs/98 6.1 第 3 条），批准后读到。
	if n := r.turn("s", callArgs("read_file", map[string]string{"path": ok}), true); n != 1 {
		t.Fatalf("读目录外文件应询问一次，问了 %d 次", n)
	}
}

// 同一进程里两个不同目录的会话同时跑回合：fs 与 shell 各在自己目录执行，互不串。
func TestK9TwoSessionsDifferentDirs(t *testing.T) {
	r := newK9Rig(t)
	da, db := t.TempDir(), t.TempDir()
	r.create("a", da)
	r.create("b", db)
	var wg sync.WaitGroup
	for _, x := range []struct{ id, dir string }{{"a", da}, {"b", db}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.turn(x.id, callArgs("write_file", map[string]string{"path": "who.txt", "content": x.id}), false)
			r.turn(x.id, callArgs("shell", map[string]string{"command": "echo " + x.id + " > sh.txt"}), false)
		}()
	}
	wg.Wait()
	for _, x := range []struct{ id, dir, other string }{{"a", da, "b"}, {"b", db, "a"}} {
		var recent wire.EntriesResult
		if err := json.Unmarshal(r.call("session.entries", map[string]any{"session": x.id, "tail": 4}), &recent); err != nil {
			t.Fatal(err)
		}
		for _, entry := range recent.Entries {
			if entry.Item.Kind == wire.KindToolResult && entry.Item.Status != "ok" {
				t.Fatalf("%s 的 shell 未成功：%s %.512v", x.id, entry.Item.Status, entry.Item.Output)
			}
		}
		if got := mustRead(t, filepath.Join(x.dir, "who.txt")); got != x.id {
			t.Fatalf("%s 的 who.txt = %q", x.id, got)
		}
		if got := strings.TrimSpace(strings.Trim(mustRead(t, filepath.Join(x.dir, "sh.txt")), "\ufeff\x00")); !strings.Contains(strings.ReplaceAll(got, "\x00", ""), x.id) {
			t.Fatalf("%s 的 shell 输出写在 %s：%q", x.id, x.dir, got)
		}
	}
}

// 空目录会话：能建、能对话；写操作全部询问，批准后照常执行（不预设只读沙箱）。
func TestK9NoWorkdirSession(t *testing.T) {
	r := newK9Rig(t)
	r.create("n", "")
	if n := r.turn("n", "你好", true); n != 0 {
		t.Fatalf("普通对话不应询问：%d", n)
	}
	dir := t.TempDir()
	f := filepath.Join(dir, "w.txt")
	if n := r.turn("n", callArgs("write_file", map[string]string{"path": f, "content": "x"}), true); n != 1 {
		t.Fatalf("无目录会话写文件应询问一次，问了 %d 次", n)
	}
	if mustRead(t, f) != "x" {
		t.Fatal("批准后应写成")
	}
	sh := filepath.Join(dir, "sh.txt")
	if n := r.turn("n", callArgs("shell", map[string]string{"command": "echo hi > \"" + sh + "\""}), true); n != 1 {
		t.Fatalf("无目录会话 shell 应询问一次，问了 %d 次", n)
	}
	if _, err := os.Stat(sh); err != nil {
		t.Fatalf("批准后 shell 应能写文件（不套只读沙箱）：%v", err)
	}
}

// set_workdir 后下一回合工具与 AGENTS.md 都用新目录；空串清除目录也放开（K2 临时拒绝）。
func TestK9SetWorkdirNextTurn(t *testing.T) {
	r := newK9Rig(t)
	da, db := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(da, "AGENTS.md"), []byte("RULE-ALPHA"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(db, "AGENTS.md"), []byte("RULE-BETA"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.create("s", da)
	r.turn("s", callArgs("write_file", map[string]string{"path": "x.txt", "content": "1"}), false)
	sys := r.ad.systemOf("s")
	if len(sys) == 0 || !strings.Contains(sys[len(sys)-1], "RULE-ALPHA") || !strings.Contains(sys[len(sys)-1], da) {
		t.Fatalf("第一回合应带 A 的 AGENTS.md 与工作目录：%q", sys)
	}
	r.call("session.set_workdir", map[string]any{"session": "s", "workdir": db})
	r.turn("s", callArgs("write_file", map[string]string{"path": "x.txt", "content": "2"}), false)
	sys = r.ad.systemOf("s")
	last := sys[len(sys)-1]
	if !strings.Contains(last, "RULE-BETA") || strings.Contains(last, "RULE-ALPHA") || !strings.Contains(last, db) {
		t.Fatalf("换目录后应带 B 的 AGENTS.md：%q", last)
	}
	if mustRead(t, filepath.Join(db, "x.txt")) != "2" || mustRead(t, filepath.Join(da, "x.txt")) != "1" {
		t.Fatal("换目录后相对路径应落在新目录")
	}
	// 清除目录：之后写操作询问。
	r.call("session.set_workdir", map[string]any{"session": "s", "workdir": ""})
	f := filepath.Join(db, "y.txt")
	if n := r.turn("s", callArgs("write_file", map[string]string{"path": f, "content": "3"}), true); n != 1 {
		t.Fatalf("清除目录后写应询问，问了 %d 次", n)
	}
	sys = r.ad.systemOf("s")
	if strings.Contains(sys[len(sys)-1], "RULE-BETA") {
		t.Fatal("清除目录后不应再带项目 AGENTS.md")
	}
}

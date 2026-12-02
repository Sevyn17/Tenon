package appapi

// trace.list（Mortise docs/86 G12）：按回合过滤、父子关系、call_id → 条目、空会话、分页、viewer 权限、能力。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

func traceList(t *testing.T, app *App, args string) (wire.TraceListResult, *Error) {
	t.Helper()
	out, e := call2(t, app, "trace.list", args)
	if e != nil {
		return wire.TraceListResult{}, e
	}
	return out.(wire.TraceListResult), nil
}

// 真跑两轮（第一轮调工具，第二轮不调）：按回合过滤、父子链 turn → step → attempt / tool、tool span 对上条目。
func TestTraceListTurnsAndParents(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"s"}`); e != nil {
		t.Fatal(e)
	}
	sendWait(t, app, "s", "hello", "c1")
	sendWait(t, app, "s", "again", "c2")

	all, e := traceList(t, app, `{"session":"s"}`)
	if e != nil {
		t.Fatal(e)
	}
	if all.Cursor != "" {
		t.Fatalf("一页就够，不应有 cursor：%q", all.Cursor)
	}
	byTurn := map[uint32]int{}
	byID := map[string]wire.TraceSpan{}
	for i, sp := range all.Spans {
		byTurn[sp.Turn]++
		byID[sp.ID] = sp
		if i > 0 {
			p := all.Spans[i-1]
			if sp.Start < p.Start || (sp.Start == p.Start && sp.ID < p.ID) {
				t.Fatalf("没按 (start, id) 升序：%v 在 %v 之后", sp, p)
			}
		}
	}
	if byTurn[1] == 0 || byTurn[2] == 0 || byTurn[0] != 0 {
		t.Fatalf("每个 span 都应带回合：%v", byTurn)
	}
	want := map[string]string{"turn": "", "step": "turn", "attempt": "step"}
	for _, sp := range all.Spans {
		pk := ""
		if sp.Parent != "" {
			pk = byID[sp.Parent].Kind
		}
		if w, ok := want[sp.Kind]; ok && pk != w {
			t.Fatalf("%s 的父应为 %q，得 %q", sp.Kind, w, pk)
		}
		if sp.Parent != "" && byID[sp.Parent].Turn != sp.Turn {
			t.Fatalf("父子回合不同：%v / %v", sp, byID[sp.Parent])
		}
	}
	one, e := traceList(t, app, `{"session":"s","turn":2}`)
	if e != nil {
		t.Fatal(e)
	}
	if len(one.Spans) != byTurn[2] {
		t.Fatalf("回合 2 应有 %d 条，得 %d", byTurn[2], len(one.Spans))
	}
	for _, sp := range one.Spans {
		if sp.Turn != 2 {
			t.Fatalf("按回合过滤混进了 %v", sp)
		}
	}
	kinds, e := traceList(t, app, `{"session":"s","kinds":["turn"]}`)
	if e != nil || len(kinds.Spans) != 2 {
		t.Fatalf("只列 turn：%+v %v", kinds, e)
	}
}

// seedToolTurn 直接在存储里建会话 id：第 1 回合 assistant 发一次工具调用、tool_result 回它、再答一句；
// 写一条父调用 span 与一条子调用（<父>#1）span。返回调用 id。
func seedToolTurn(t *testing.T, db store.Store, id string) string {
	t.Helper()
	c := session.New(&session.Config{Model: "m", Policy: session.DefaultPolicy(),
		Tools: []session.ToolSpec{{Name: "run_code", Schema: json.RawMessage(`{"type":"object"}`)}}})
	n, err := c.Input(session.Content{session.NewTextPart("跑")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ModelDone(n.Model.RequestID, n.ID, session.AssistantItem{ToolCalls: []session.ToolCall{{Name: "run_code", Args: json.RawMessage(`{"code":"1"}`)}}},
		session.StopReason{V: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	var call string
	for _, e := range c.Snapshot().Entries {
		if e.Item.Assistant != nil && len(e.Item.Assistant.ToolCalls) > 0 {
			call = e.Item.Assistant.ToolCalls[0].ID
		}
	}
	n, err = c.SubmitResult(call, session.Content{session.NewTextPart("1")}, session.ToolOK)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ModelDone(n.Model.RequestID, n.ID, session.AssistantItem{Content: session.Content{session.NewTextPart("好")}}, session.StopReason{V: "stop"}); err != nil {
		t.Fatal(err)
	}
	s := c.Snapshot()
	if err := db.CreateSession(context.Background(), store.SessionMeta{Workdir: "w", ID: id}, s.Header, s.Entries); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.Commit(context.Background(), store.Checkpoint{SessionID: id, ExpectLogLen: s.Header.LogLen, AppendFrom: s.Header.LogLen,
		Header: s.Header, Spans: []store.Span{
			{ID: "tool-" + call, Kind: "tool", Name: "run_code", Turn: 1, Start: now, End: now.Add(time.Second), Status: "ok",
				Attrs: json.RawMessage(`{"call_id":"` + call + `"}`)},
			{ID: "tool-" + call + "#1", Parent: "tool-" + call, Kind: "tool", Name: "read", Turn: 1, Start: now.Add(time.Millisecond),
				End: now.Add(2 * time.Millisecond), Status: "ok", Attrs: json.RawMessage(`{"call_id":"` + call + `#1"}`)},
		}}); err != nil {
		t.Fatal(err)
	}
	return call
}

// 工具调用：tool span 带 entry（tool_result 条目）与 call_entry（发出调用的 assistant 条目）；
// 子调用（<父>#<n>）挂父调用，没有自己的条目时省略；回合被回退后 span 还在、条目对应省略。
func TestTraceListCallEntryMapping(t *testing.T) {
	app := newApp(t)
	db := app.o.DB
	call := seedToolTurn(t, db, "k")
	out, e := traceList(t, app, `{"session":"k","turn":1,"kinds":["tool"]}`)
	if e != nil {
		t.Fatal(e)
	}
	if len(out.Spans) != 2 {
		t.Fatalf("应有 2 条 tool span：%+v", out.Spans)
	}
	es, _ := db.Entries(context.Background(), "k", 0, -1)
	var callEntry, resultEntry string
	for _, x := range es {
		if x.Item.Assistant != nil && len(x.Item.Assistant.ToolCalls) > 0 {
			callEntry = x.ID
		}
		if x.Item.ToolResult != nil && x.Item.ToolResult.CallID == call {
			resultEntry = x.ID
		}
	}
	parent, child := out.Spans[0], out.Spans[1]
	if parent.Entry != resultEntry || parent.CallEntry != callEntry || resultEntry == "" || callEntry == "" {
		t.Fatalf("call_id → 条目不符：span %+v，期望 entry=%s call_entry=%s", parent, resultEntry, callEntry)
	}
	if child.Parent != parent.ID || child.Entry != "" || child.CallEntry != "" {
		t.Fatalf("子调用应挂父调用、没有自己的条目：%+v", child)
	}
	// 回退掉第 1 回合：span 还在（轨迹保留），条目对应没了
	l, err := db.Load(context.Background(), "k", nil)
	if err != nil {
		t.Fatal(err)
	}
	to := 0
	hdr := l.Snapshot.Header
	hdr.LogLen = 0
	if err := db.Commit(context.Background(), store.Checkpoint{SessionID: "k", ExpectLogLen: l.Snapshot.Header.LogLen, TruncateFrom: &to,
		Header: hdr}); err != nil {
		t.Fatal(err)
	}
	out, e = traceList(t, app, `{"session":"k","kinds":["tool"]}`)
	if e != nil || len(out.Spans) != 2 || out.Spans[0].Entry != "" {
		t.Fatalf("回退后：%+v %v", out.Spans, e)
	}
}

// 空会话：没有 span 时 spans 是空数组（不是 null）；不存在的会话 not_found；参数校验。
func TestTraceListEmptyAndErrors(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"s"}`); e != nil {
		t.Fatal(e)
	}
	out, e := traceList(t, app, `{"session":"s"}`)
	if e != nil {
		t.Fatal(e)
	}
	if out.Spans == nil || len(out.Spans) != 0 || out.Cursor != "" {
		t.Fatalf("空会话：%+v", out)
	}
	if b, _ := json.Marshal(out); string(b) != `{"spans":[]}` {
		t.Fatalf("空会话线上形状：%s", b)
	}
	_, e = traceList(t, app, `{"session":"nope"}`)
	wantCode(t, e, wire.CodeNotFound, "")
	_, e = traceList(t, app, `{}`)
	wantCode(t, e, wire.CodeBadRequest, "")
	_, e = traceList(t, app, `{"session":"s","turn":0}`)
	wantCode(t, e, wire.CodeInvalid, "")
	_, e = traceList(t, app, `{"session":"s","cursor":"!!"}`)
	wantCode(t, e, wire.CodeInvalid, "")
	_, e = traceList(t, app, `{"session":"s","limit":-1}`)
	wantCode(t, e, wire.CodeInvalid, "")
}

// 分页：一轮 1500 个 span，按 limit 翻页不重不漏；limit 超过上限按上限。
func TestTraceListPaging(t *testing.T) {
	app := newApp(t)
	db := app.o.DB
	if _, e := call2(t, app, "session.create", `{"session":"s"}`); e != nil {
		t.Fatal(e)
	}
	l, err := db.Load(context.Background(), "s", nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.UnixMilli(1_700_000_000_000)
	var spans []store.Span
	for i := 0; i < 1500; i++ {
		spans = append(spans, store.Span{ID: fmt.Sprintf("tool-p%04d", i), Kind: "tool", Name: "echo", Turn: 4, Start: base.Add(time.Duration(i/7) * time.Millisecond)})
	}
	spans = append(spans, store.Span{ID: "other", Kind: "turn", Turn: 5, Start: base})
	if err := db.Commit(context.Background(), store.Checkpoint{SessionID: "s", ExpectLogLen: l.Snapshot.Header.LogLen,
		AppendFrom: l.Snapshot.Header.LogLen, Header: l.Snapshot.Header, Spans: spans}); err != nil {
		t.Fatal(err)
	}
	var got []string
	cursor := ""
	pages := 0
	for {
		args := `{"session":"s","turn":4,"limit":400`
		if cursor != "" {
			args += `,"cursor":"` + cursor + `"`
		}
		out, e := traceList(t, app, args+`}`)
		if e != nil {
			t.Fatal(e)
		}
		pages++
		for _, sp := range out.Spans {
			got = append(got, sp.ID)
		}
		if out.Cursor == "" {
			break
		}
		if len(out.Spans) != 400 {
			t.Fatalf("有下一页时本页应满 400：%d", len(out.Spans))
		}
		cursor = out.Cursor
	}
	if pages != 4 || len(got) != 1500 || !slices.IsSorted(got) || slices.Contains(got, "other") {
		t.Fatalf("翻页：%d 页 %d 条，有序=%v", pages, len(got), slices.IsSorted(got))
	}
	// 共 1501 条，比上限少：limit 超上限时按上限取，一页取完
	big, e := traceList(t, app, `{"session":"s","limit":100000}`)
	if e != nil || len(big.Spans) != 1501 || big.Cursor != "" {
		t.Fatalf("超上限的 limit：%d %q %v", len(big.Spans), big.Cursor, e)
	}
	saved := traceListMax
	traceListMax = 1000
	capped, e := traceList(t, app, `{"session":"s","limit":100000}`)
	traceListMax = saved
	if e != nil || len(capped.Spans) != 1000 || capped.Cursor == "" {
		t.Fatalf("limit 应截到上限：%d %q %v", len(capped.Spans), capped.Cursor, e)
	}
	def, e := traceList(t, app, `{"session":"s"}`)
	if e != nil || len(def.Spans) != traceListDefault {
		t.Fatalf("缺省每页 %d：%d %v", traceListDefault, len(def.Spans), e)
	}
}

// viewer 能调 trace.list；hello 报能力 trace.list。
func TestTraceListViewerAndCapability(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"s"}`); e != nil {
		t.Fatal(e)
	}
	c := app.NewConn(context.Background(), wire.Principal{ID: "v", Role: wire.RoleViewer})
	defer c.Close()
	out, err := c.Call(context.Background(), "trace.list", json.RawMessage(`{"session":"s"}`))
	if err != nil {
		t.Fatalf("viewer 应能调 trace.list：%v", err)
	}
	if r, ok := out.(wire.TraceListResult); !ok || r.Spans == nil {
		t.Fatalf("viewer 结果：%#v", out)
	}
	h, err := c.Call(context.Background(), "hello", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(h.(wire.HelloResult).Capabilities, CapTraceList) {
		t.Fatalf("hello 应报 %s：%v", CapTraceList, h.(wire.HelloResult).Capabilities)
	}
	if !slices.Contains(ConnCommands(), "trace.list") {
		t.Fatal("ConnCommands 缺 trace.list")
	}
}

// 存储没实现 SpanReader：trace.list 返回 unsupported，hello 不报能力。
func TestTraceListUnsupportedStore(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"s"}`); e != nil {
		t.Fatal(e)
	}
	app.o.DB = noSpans{app.o.DB}
	_, e := traceList(t, app, `{"session":"s"}`)
	wantCode(t, e, wire.CodeUnsupported, "")
	if app.traceListOK() {
		t.Fatal("不应报 trace.list")
	}
}

// noSpans 包一层只暴露 store.Store 的方法（藏掉 SpanReader）。
type noSpans struct{ store.Store }

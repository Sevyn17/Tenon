package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/store"
)

// testSpans 可选的 SpanReader（Mortise docs/86 G12，trace.list）：按 (开始毫秒, id) 升序；
// 按回合、种类过滤；游标翻页不重不漏；同 id 再提交只更新结束时间、状态与属性（回合不变）；
// 未知会话、已删除会话为空；父子关系与属性原样读回。
func testSpans(t *testing.T, st store.Store) {
	sr, ok := st.(store.SpanReader)
	if !ok {
		t.Skip("存储未实现可选的 SpanReader")
	}
	ctx := context.Background()
	create(t, st, store.SessionMeta{ID: "sp", Workdir: "w"}, newCore())
	create(t, st, store.SessionMeta{ID: "other", Workdir: "w"}, newCore())
	commit := func(id string, spans ...store.Span) {
		t.Helper()
		l, err := st.Load(ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Commit(ctx, store.Checkpoint{SessionID: id, ExpectLogLen: l.Snapshot.Header.LogLen, AppendFrom: l.Snapshot.Header.LogLen,
			Header: l.Snapshot.Header, Spans: spans}); err != nil {
			t.Fatal(err)
		}
	}
	base := time.UnixMilli(1_700_000_000_000)
	at := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	// 两个回合：turn → step → attempt / tool → 子调用；第 2 回合里两个 span 同一毫秒开始（按 id 排）。
	spans := []store.Span{
		{ID: "t1", Kind: "turn", Turn: 1, Start: at(0), End: at(100), Status: "done"},
		{ID: "s1", Parent: "t1", Kind: "step", Turn: 1, Start: at(1), End: at(90), Status: "ok"},
		{ID: "a1", Parent: "s1", Kind: "attempt", Name: "m", Turn: 1, Start: at(2), End: at(40), Status: "ok", Attrs: json.RawMessage(`{"ttft_ms":5,"turn":1}`)},
		{ID: "tool-c1", Parent: "s1", Kind: "tool", Name: "run_code", Turn: 1, Start: at(41), End: at(80), Status: "ok", Attrs: json.RawMessage(`{"call_id":"c1"}`)},
		{ID: "tool-c1#1", Parent: "tool-c1", Kind: "tool", Name: "read", Turn: 1, Start: at(42), End: at(50), Status: "ok", Attrs: json.RawMessage(`{"call_id":"c1#1"}`)},
		{ID: "t2", Kind: "turn", Turn: 2, Start: at(200), Status: ""},
		{ID: "s2b", Parent: "t2", Kind: "step", Turn: 2, Start: at(201)},
		{ID: "s2a", Parent: "t2", Kind: "step", Turn: 2, Start: at(201)},
	}
	commit("sp", spans...)
	commit("other", store.Span{ID: "o1", Kind: "turn", Turn: 1, Start: at(0)})
	// 覆盖更新：结束时间、状态、属性变；回合不变。
	commit("sp", store.Span{ID: "t2", Kind: "turn", Turn: 9, Start: at(200), End: at(300), Status: "done", Attrs: json.RawMessage(`{"end":"done"}`)})

	ids := func(xs []store.Span) string {
		s := ""
		for i, x := range xs {
			if i > 0 {
				s += ","
			}
			s += x.ID
		}
		return s
	}
	get := func(q store.SpanQuery) []store.Span {
		t.Helper()
		q.Session = "sp"
		out, err := sr.Spans(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got, want := ids(get(store.SpanQuery{})), "t1,s1,a1,tool-c1,tool-c1#1,t2,s2a,s2b"; got != want {
		t.Fatalf("全部：%s，期望 %s", got, want)
	}
	if got, want := ids(get(store.SpanQuery{Turn: 2})), "t2,s2a,s2b"; got != want {
		t.Fatalf("回合 2：%s，期望 %s", got, want)
	}
	if got, want := ids(get(store.SpanQuery{Turn: 1, Kinds: []string{"tool"}})), "tool-c1,tool-c1#1"; got != want {
		t.Fatalf("回合 1 工具：%s，期望 %s", got, want)
	}
	if got := get(store.SpanQuery{Turn: 7}); len(got) != 0 {
		t.Fatalf("没有的回合应为空：%v", ids(got))
	}
	// 读回的字段
	all := get(store.SpanQuery{})
	by := map[string]store.Span{}
	for _, x := range all {
		by[x.ID] = x
	}
	if c := by["tool-c1#1"]; c.Parent != "tool-c1" || c.Name != "read" || c.Status != "ok" || c.Turn != 1 ||
		!c.Start.Equal(at(42)) || !c.End.Equal(at(50)) || string(c.Attrs) != `{"call_id":"c1#1"}` {
		t.Fatalf("子调用 span 读回不符：%+v", c)
	}
	if t2 := by["t2"]; t2.Turn != 2 || t2.Status != "done" || !t2.End.Equal(at(300)) || string(t2.Attrs) != `{"end":"done"}` {
		t.Fatalf("覆盖更新后 t2 不符：%+v", t2)
	}
	if s := by["s2a"]; !s.End.IsZero() || len(s.Attrs) != 0 {
		t.Fatalf("未结束、无属性的 span 应读回零值：%+v", s)
	}
	// 翻页：每页 3 条，游标取上一页最后一条，拼起来与一次读完相同。
	var paged []store.Span
	q := store.SpanQuery{Limit: 3}
	for i := 0; i < 10; i++ {
		page := get(q)
		paged = append(paged, page...)
		if len(page) < 3 {
			break
		}
		last := page[len(page)-1]
		q.AfterStart, q.AfterID = last.Start.UnixMilli(), last.ID
	}
	if ids(paged) != ids(all) {
		t.Fatalf("翻页结果 %s 与一次读完 %s 不同", ids(paged), ids(all))
	}
	// 游标停在同一毫秒的第一条上：下一页从同毫秒的下一条开始。
	if got := ids(get(store.SpanQuery{AfterStart: at(201).UnixMilli(), AfterID: "s2a"})); got != "s2b" {
		t.Fatalf("同毫秒游标：%s", got)
	}
	// 未知会话、已删除会话为空
	if out, err := sr.Spans(ctx, store.SpanQuery{Session: "nope"}); err != nil || len(out) != 0 {
		t.Fatalf("未知会话：%v %v", out, err)
	}
	if err := st.DeleteSession(ctx, "other", nil); err != nil {
		t.Fatal(err)
	}
	if out, err := sr.Spans(ctx, store.SpanQuery{Session: "other"}); err != nil || len(out) != 0 {
		t.Fatalf("已删除会话：%v %v", out, err)
	}
	// 上千条：按回合分页仍有序（同一毫秒很多条时也不重不漏）。
	many := make([]store.Span, 0, 1200)
	for i := 0; i < 1200; i++ {
		many = append(many, store.Span{ID: fmt.Sprintf("m%04d", i), Kind: "tool", Turn: 3, Start: at(1000 + i/10)})
	}
	commit("sp", many...)
	n := 0
	q = store.SpanQuery{Turn: 3, Limit: 500}
	prev := ""
	for {
		page := get(q)
		for _, x := range page {
			if x.ID <= prev {
				t.Fatalf("顺序错：%s 在 %s 之后", x.ID, prev)
			}
			prev = x.ID
		}
		n += len(page)
		if len(page) < q.Limit {
			break
		}
		last := page[len(page)-1]
		q.AfterStart, q.AfterID = last.Start.UnixMilli(), last.ID
	}
	if n != 1200 {
		t.Fatalf("回合 3 翻页共 %d 条，期望 1200", n)
	}
}

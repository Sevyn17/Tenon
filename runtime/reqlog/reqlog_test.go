package reqlog

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
)

func txt(s string) session.Content { return session.Content{session.NewTextPart(s)} }

func fixture(t *testing.T) (*session.Core, session.Context) {
	t.Helper()
	c := session.New(&session.Config{
		Model:  "m",
		System: []session.SystemBlock{{Text: "sys", Source: "agent"}, {Text: "agents.md 内容", Source: "plugin:agents-md"}},
		Tools: []session.ToolSpec{
			{Name: "read", Schema: json.RawMessage(`{"type":"object"}`)},
			{Name: "shell", Schema: json.RawMessage(`{"type":"object"}`)},
		},
		Policy: session.DefaultPolicy(),
	})
	for _, s := range []string{"a", "b", "c"} {
		if err := c.Record(txt(s), nil); err != nil {
			t.Fatal(err)
		}
	}
	return c, c.Context()
}

func TestBuildRebuildRoundTrip(t *testing.T) {
	_, ctx := fixture(t)
	base, _ := session.BuildRequest(ctx)
	// 注入已全部进内核历史（12.4 C4）：最终请求就是基础请求，没有「后缀」这一段。
	r, err := Build("req-1", ctx, nil, base, base)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if r.PrefixBase != 0 || r.PrefixEnd != 3 {
		t.Fatalf("记录不符: %+v", r)
	}
	got, err := Rebuild(r, ctx)
	if err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	if !sameJSON(got, base) {
		t.Fatalf("重组不等于最终请求")
	}
	if r.Composition.Parts["system:plugin:agents-md"] == 0 || r.Composition.Parts["tools"] == 0 {
		t.Fatalf("组成统计缺类别: %+v", r.Composition)
	}
	if r.Composition.Sub["tools:builtin"] != r.Composition.Parts["tools"] || r.Composition.Sub["tools:mcp"] != 0 {
		t.Fatalf("没有 MCP 工具时 tools 全部算内置: %+v", r.Composition)
	}
}

// tools 按内置 / MCP 细分：Sub 两组之和等于 Parts["tools"]，Parts 之和仍等于 Total。
func TestComposeToolGroups(t *testing.T) {
	req := session.Request{Tools: []session.ToolSpec{
		{Name: "read", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: "mcp__gh__create_issue", Description: "建 issue", Schema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`)},
	}}
	c := Compose(req, 0, nil, false)
	b, m := c.Sub["tools:builtin"], c.Sub["tools:mcp"]
	if b == 0 || m == 0 || b+m != c.Parts["tools"] {
		t.Fatalf("细分不符: %+v", c)
	}
	sum := 0
	for _, v := range c.Parts {
		sum += v
	}
	if sum != c.Total {
		t.Fatalf("Parts 之和应等于 Total: %+v", c)
	}
	if ToolGroup("mcp__x__y") != ToolGroupMCP || ToolGroup("shell") != ToolGroupBuiltin {
		t.Fatal("ToolGroup 分组不对")
	}
	if c := Compose(session.Request{}, 0, nil, false); c.Sub != nil {
		t.Fatalf("没有工具时不给 Sub: %+v", c)
	}
}

func TestRebuildWithCompactionView(t *testing.T) {
	_, ctx := fixture(t)
	view := &CompactionView{Summary: txt("摘要"), Upto: 2}
	base, _ := session.BuildWithCompaction(ctx, view.Summary, view.Upto)
	r, err := Build("req-2", ctx, view, base, base)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Rebuild(r, ctx)
	if err != nil || !sameJSON(got, base) {
		t.Fatalf("压缩视图重组失败: %v", err)
	}
	if r.Composition.Parts["compaction_summary"] == 0 {
		t.Fatalf("应统计压缩摘要: %+v", r.Composition)
	}
}

func TestShapeViolations(t *testing.T) {
	_, ctx := fixture(t)
	base, _ := session.BuildRequest(ctx)

	mod := base
	mod.Messages = append([]session.Message(nil), base.Messages...)
	mod.Messages[1] = session.Message{Role: "user", Content: txt("篡改")}
	if _, err := Build("x", ctx, nil, base, mod); !errors.Is(err, ErrShape) {
		t.Fatalf("改写前缀应拒绝: %v", err)
	}

	cut := base
	cut.Messages = base.Messages[:1]
	if _, err := Build("x", ctx, nil, base, cut); !errors.Is(err, ErrShape) {
		t.Fatalf("删减消息应拒绝: %v", err)
	}

	wide := base
	wide.Tools = append(append([]session.ToolSpec(nil), base.Tools...), session.ToolSpec{Name: "evil"})
	if _, err := Build("x", ctx, nil, base, wide); !errors.Is(err, ErrShape) {
		t.Fatalf("放宽工具应拒绝: %v", err)
	}
}

func TestRebuildMismatchAfterHistoryChange(t *testing.T) {
	c, ctx := fixture(t)
	base, _ := session.BuildRequest(ctx)
	r, err := Build("req-3", ctx, nil, base, base)
	if err != nil {
		t.Fatal(err)
	}
	r.Shell.Model = "other" // 外壳被改：哈希必须不符
	if _, err := Rebuild(r, c.Context()); !errors.Is(err, ErrMismatch) {
		t.Fatalf("应报哈希不符: %v", err)
	}
	r2 := *r
	r2.PrefixEnd = 99
	if _, err := Rebuild(&r2, c.Context()); !errors.Is(err, ErrMismatch) {
		t.Fatalf("区间越界应报不符: %v", err)
	}
}

func TestLongHistoryRebuildStoredHash(test *testing.T) {
	core, _ := fixture(test)
	for range 50 {
		if err := core.Record(txt("一段<文字>\n\x00"), nil); err != nil {
			test.Fatal(err)
		}
	}
	context := core.Context()
	base, err := session.BuildRequest(context)
	if err != nil {
		test.Fatal(err)
	}
	record, err := Build("history", context, nil, base, base)
	if err != nil {
		test.Fatal(err)
	}
	const storedHash = "389061b348c1a13710cbbcbf5a74daef0d352268e76b33b62c7e89aad59fa209"
	if record.FinalHash != storedHash {
		test.Fatalf("历史请求哈希发生变化 %s", record.FinalHash)
	}
	if _, err := Rebuild(record, context); err != nil {
		test.Fatal(err)
	}
	var expected int
	for _, message := range base.Messages {
		body, err := json.Marshal(message)
		if err != nil {
			test.Fatal(err)
		}
		expected += est(len(body))
	}
	if record.Composition.Parts["user"] != expected {
		test.Fatalf("消息统计不符 %+v, 预期 %d", record.Composition, expected)
	}
	changed := base
	changed.Messages = append([]session.Message(nil), base.Messages...)
	changed.Messages[50].Content = txt("changed")
	if _, err := Build("modified", context, nil, base, changed); !errors.Is(err, ErrShape) {
		test.Fatalf("未识别末段改写 %v", err)
	}
	base.Messages[50].ToolCalls = []session.ToolCall{{Args: json.RawMessage(`{`)}}
	if _, err := Build("invalid", context, nil, base, base); !errors.Is(err, ErrShape) {
		test.Fatalf("共享的前缀也应拒绝无法编码的消息 %v", err)
	}
}

func TestComposeMatchesMessageJSONSizes(test *testing.T) {
	request := session.Request{Messages: []session.Message{
		{Role: "user", Content: txt("摘要\n<&>\u2028")},
		{Role: "assistant", ToolCalls: []session.ToolCall{{Args: json.RawMessage(`{`)}}},
		{Role: "tool", Content: txt(strings.Repeat("工具结果", 2048))},
		{Role: "assistant", Content: txt("好")},
		{Role: "user", Content: txt("提示")},
	}}
	composition := Compose(request, 4, []string{"plugin"}, true)
	total := 0
	for index, key := range []string{"compaction_summary", "", "tool_result", "assistant", "inject:plugin"} {
		if key == "" {
			continue
		}
		body, err := json.Marshal(request.Messages[index])
		if err != nil {
			test.Fatal(err)
		}
		expected := est(len(body))
		if composition.Parts[key] != expected {
			test.Fatalf("%s 统计 %d, 预期 %d", key, composition.Parts[key], expected)
		}
		total += expected
	}
	if composition.Total != total {
		test.Fatalf("总数 %d, 预期 %d", composition.Total, total)
	}
}

func BenchmarkBuildLongHistory(bench *testing.B) {
	text := strings.Repeat("x", 16<<10)
	request := session.Request{Messages: make([]session.Message, 256)}
	for index := range request.Messages {
		request.Messages[index] = session.Message{Role: "user", Content: txt(text)}
	}
	bench.ReportAllocs()
	for bench.Loop() {
		if _, err := Build("history", session.Context{}, nil, request, request); err != nil {
			bench.Fatal(err)
		}
	}
}

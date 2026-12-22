package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// 假服务：处理 initialize / tools/list / tools/call。
func handle(m message) (any, *RPCError) {
	switch m.Method {
	case "initialize":
		return map[string]any{"protocolVersion": ProtocolVersion, "serverInfo": map[string]any{"name": "fake"}, "capabilities": map[string]any{}}, nil
	case "tools/list":
		var p struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if p.Cursor == "" {
			return map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "回显", "inputSchema": map[string]any{"type": "object"}}}, "nextCursor": "p2"}, nil
		}
		return map[string]any{"tools": []any{
			map[string]any{"name": "fail", "description": "总是报错"},
			map[string]any{"name": "env", "description": "读环境"},
			map[string]any{"name": "slow", "description": "很慢"},
		}}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(m.Params, &p)
		switch p.Name {
		case "echo":
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo:" + string(p.Arguments)}, map[string]any{"type": "image", "mimeType": "image/png", "data": "AA=="}}}, nil
		case "fail":
			return map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "坏了"}}}, nil
		case "env":
			return map[string]any{"content": []any{map[string]any{"type": "text", "text": "secret=" + os.Getenv("FAKE_SECRET") + ";keep=" + os.Getenv("FAKE_KEEP") + ";extra=" + os.Getenv("FAKE_EXTRA")}}}, nil
		case "slow":
			if path := os.Getenv("FAKE_SLOW_STARTED"); path != "" {
				if err := os.WriteFile(path, nil, 0o600); err != nil {
					return nil, &RPCError{Code: -32603, Message: err.Error()}
				}
			}
			return nil, nil
		}
		return nil, &RPCError{Code: -32602, Message: "unknown tool"}
	}
	return nil, &RPCError{Code: -32601, Message: "method not found"}
}

func reply(m message) []byte {
	if m.ID == nil {
		return nil
	}
	res, e := handle(m)
	if res == nil && e == nil {
		return nil
	}
	out := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if e != nil {
		out["error"] = e
	} else {
		out["result"] = res
	}
	b, _ := json.Marshal(out)
	return b
}

func TestMain(m *testing.M) {
	if os.Getenv("FAKE_MCP") == "1" { // 作为 stdio 服务运行
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			var msg message
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if msg.Method == "tools/call" && strings.Contains(string(msg.Params), `"exit"`) {
				if p := os.Getenv("FAKE_LOG"); p != "" { // 记下"已执行"：断线重发会多出一行
					f, _ := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
					f.WriteString("exit\n")
					f.Close()
				}
				os.Exit(3)
			}
			if b := reply(msg); b != nil {
				go func(b []byte) { os.Stdout.Write(append(b, '\n')) }(b) // 并发写入，测乱序响应
			}
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func stdioServer(t *testing.T) Server {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Server{Name: "fake", Command: exe, Env: map[string]string{"FAKE_MCP": "1", "FAKE_EXTRA": "x"}, Timeout: 30}
}

func openStdio(test *testing.T, server Server) *Source {
	test.Helper()
	source := Open(test.Context(), Config{Server: []Server{server}})
	test.Cleanup(source.Close)
	if len(source.Warnings) != 0 || len(source.Clients) != 1 || source.Clients[0] == nil {
		test.Fatalf("stdio 初始化失败：clients=%d warnings=%v", len(source.Clients), source.Warnings)
	}
	return source
}

func requireTool(test *testing.T, tools []*toolhub.Tool, name string) *toolhub.Tool {
	test.Helper()
	for _, tool := range tools {
		if tool != nil && tool.Spec.Name == name && tool.Call != nil {
			return tool
		}
	}
	test.Fatalf("没有可调用的工具 %s", name)
	return nil
}

func callTool(test *testing.T, tools []*toolhub.Tool, name, args string) toolhub.Output {
	test.Helper()
	tool := requireTool(test, tools, name)
	output, err := tool.Call(test.Context(), &toolhub.Cx{}, json.RawMessage(args))
	if err != nil {
		test.Fatal(err)
	}
	return output
}

func text(o toolhub.Output) string {
	var sb strings.Builder
	for _, p := range o.Content {
		sb.WriteString(p.Text)
	}
	return sb.String()
}

func checkSource(t *testing.T, s *Source) {
	t.Helper()
	if len(s.Warnings) > 0 {
		t.Fatal(s.Warnings)
	}
	if len(s.Tools) != 4 { // 分页拼接
		t.Fatalf("工具数 %d", len(s.Tools))
	}
	for _, tl := range s.Tools {
		if tl.Risk != toolhub.Write || !strings.HasPrefix(tl.Spec.Name, "mcp__fake__") || !strings.Contains(tl.Spec.Description, "MCP 服务 fake") {
			t.Fatalf("工具属性不对：%+v", tl.Spec)
		}
	}
	o := callTool(t, s.Tools, "mcp__fake__echo", `{"a":1}`)
	if o.Status != session.ToolOK || !strings.Contains(text(o), `echo:{"a":1}`) || !strings.Contains(text(o), "未显示") {
		t.Fatal(text(o))
	}
	if o := callTool(t, s.Tools, "mcp__fake__fail", `{}`); o.Status != session.ToolError || !strings.Contains(text(o), "坏了") {
		t.Fatal(text(o))
	}
}

func TestStdio(t *testing.T) {
	t.Setenv("FAKE_SECRET", "hunter22")
	t.Setenv("FAKE_KEEP", "ok")
	source := openStdio(t, stdioServer(t))
	checkSource(t, source)
	// 环境去密钥，保留普通变量，合并配置 env
	if got := text(callTool(t, source.Tools, "mcp__fake__env", `{}`)); got != "secret=;keep=ok;extra=x" {
		t.Fatal(got)
	}
	// 进程死掉 → 下次调用重连
	if output := callTool(t, source.Tools, "mcp__fake__echo", `{"exit":1}`); output.Status != session.ToolError || !strings.Contains(text(output), "结果未知") {
		t.Fatalf("断线未按结果未知处理：%q", text(output))
	}
	if output := callTool(t, source.Tools, "mcp__fake__echo", `{"b":2}`); output.Status != session.ToolOK || !strings.Contains(text(output), `echo:{"b":2}`) {
		t.Fatal("重连失败：" + text(output))
	}
	source.Clients[0].Server.Timeout = 1
	if output := callTool(t, source.Tools, "mcp__fake__slow", `{}`); output.Status != session.ToolError || !strings.Contains(text(output), "超时（1s）") {
		t.Fatal(text(output))
	}
}

func TestCancel(test *testing.T) {
	started := filepath.Join(test.TempDir(), "slow-started")
	server := stdioServer(test)
	server.Env["FAKE_SLOW_STARTED"] = started
	source := openStdio(test, server)
	slow := requireTool(test, source.Tools, "mcp__fake__slow")
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	type result struct {
		output toolhub.Output
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		output, err := slow.Call(ctx, &toolhub.Cx{}, json.RawMessage(`{}`))
		finished <- result{output, err}
	}()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	deadline := time.After(server.timeout())
	for {
		if _, err := os.Stat(started); err == nil {
			break
		} else if !os.IsNotExist(err) {
			test.Fatal(err)
		}
		select {
		case early := <-finished:
			test.Fatalf("取消前调用已返回：%v %q %v", early.output.Status, text(early.output), early.err)
		case <-deadline:
			test.Fatal("模拟服务未收到慢调用")
		case <-poll.C:
		}
	}
	cancel()
	select {
	case final := <-finished:
		if final.err != nil || final.output.Status != session.ToolTurnCancelled {
			test.Fatalf("取消结果：%v %q %v", final.output.Status, text(final.output), final.err)
		}
	case <-time.After(time.Second):
		test.Fatal("发出取消后一秒内未返回")
	}
}

func TestHTTP(t *testing.T) {
	sse := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m message
		if json.NewDecoder(r.Body).Decode(&m) != nil {
			w.WriteHeader(400)
			return
		}
		if m.Method != "initialize" && (r.Header.Get("Mcp-Session-Id") != "sid-1" || r.Header.Get("MCP-Protocol-Version") != ProtocolVersion) {
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sid-1")
		b := reply(m)
		if b == nil {
			w.WriteHeader(202)
			return
		}
		if sse {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", b)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	defer srv.Close()
	for _, mode := range []bool{false, true} {
		sse = mode
		s := Open(context.Background(), Config{Server: []Server{{Name: "fake", URL: srv.URL}}})
		checkSource(t, s)
		s.Close()
	}
}

func TestPublicName(t *testing.T) {
	if n := PublicName("gh", "create_issue"); n != "mcp__gh__create_issue" {
		t.Fatal(n)
	}
	a, b := PublicName("gh", "a.b"), PublicName("gh", "a/b")
	if a == b || !strings.HasPrefix(a, "mcp__gh__a_b_") {
		t.Fatal(a, b)
	}
	long := PublicName("gh", strings.Repeat("x", 100))
	if len(long) > 64 {
		t.Fatal(len(long))
	}
	h := toolhub.New(toolhub.Options{})
	for _, n := range []string{a, b, long} {
		if err := h.Register(&toolhub.Tool{Spec: session.ToolSpec{Name: n}, Call: func(context.Context, *toolhub.Cx, json.RawMessage) (toolhub.Output, error) {
			return toolhub.Output{}, nil
		}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLoadConfig(t *testing.T) {
	p := t.TempDir() + "/mcp.toml"
	os.WriteFile(p, []byte("[[server]]\nname=\"a\"\ncommand=\"x\"\nurl=\"y\"\n"), 0o644)
	if _, err := LoadConfig(p); err == nil {
		t.Fatal("command 与 url 同时配置应报错")
	}
	os.WriteFile(p, []byte("[[server]]\nname=\"a b\"\ncommand=\"x\"\n"), 0o644)
	if _, err := LoadConfig(p); err == nil {
		t.Fatal("非法服务名应报错")
	}
	if c, err := LoadConfig(t.TempDir() + "/none.toml"); err != nil || len(c.Server) != 0 {
		t.Fatal(err)
	}
}

// 调用途中服务端断开：有副作用的工具不重连重发，按结果未知报给模型（2026-11-04 审查 P1-8：
// 原先断线后一律重发，服务端可能已经执行过，写操作会做两次）。
func TestCallNotResentAfterDisconnect(t *testing.T) {
	log := filepath.Join(t.TempDir(), "calls.log")
	sv := stdioServer(t)
	sv.Env["FAKE_LOG"] = log
	source := openStdio(t, sv)
	o := callTool(t, source.Tools, "mcp__fake__echo", `{"exit":1}`)
	if o.Status != session.ToolError || !strings.Contains(text(o), "结果未知") {
		t.Fatalf("断线应报结果未知: %q", text(o))
	}
	b, _ := os.ReadFile(log)
	if n := strings.Count(string(b), "exit"); n != 1 {
		t.Fatalf("服务端执行了 %d 次，应只 1 次（不重发）", n)
	}
	if output := callTool(t, source.Tools, "mcp__fake__echo", `{"b":2}`); output.Status != session.ToolOK {
		t.Fatalf("下一次调用应重连成功: %q", text(output))
	}
}

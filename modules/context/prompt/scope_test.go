package prompt_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/modules/context/prompt"
	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/std"
	"github.com/Sevyn17/tenon/tenontest"
)

type observedModel struct {
	agent.Model
	seen chan session.Request
}

func (model observedModel) StreamRequest(ctx context.Context, id string, request session.Request, text func(string), reset func()) (session.AssistantItem, session.StopReason, error) {
	model.seen <- request
	return model.Model.(agent.RequestModel).StreamRequest(ctx, id, request, text, reset)
}

func TestPromptScope(test *testing.T) {
	const role = "你是翻译助手"
	translator := tenon.WithAgent(tenon.Agent{Name: "translator", Prompt: role})
	for _, check := range []struct {
		name         string
		options      []tenon.Option
		role         string
		fileTools    bool
		instructions bool
		execute      bool
	}{
		{"default", []tenon.Option{std.Default()}, "", true, true, false},
		{"without-fs", []tenon.Option{std.Default(), tenon.Without("fs")}, "", false, true, true},
		{"without-instructions", []tenon.Option{std.Default(), tenon.Without("instructions")}, "", true, false, true},
		{"minimal", []tenon.Option{std.Minimal()}, "", false, true, false},
		{"minimal-tool", []tenon.Option{std.Minimal()}, "", false, true, true},
		{"minimal-role", []tenon.Option{std.Minimal(), translator}, role, false, true, false},
		{"without-prompt", []tenon.Option{std.Minimal(), tenon.Without("prompt"), translator}, role, false, true, false},
		{"neutral", []tenon.Option{std.Minimal(), tenon.WithConfig("prompt", map[string]any{"text": "按用户需求回答。", "workdir": false}), translator}, role, false, true, false},
		{"coding", []tenon.Option{std.Default(), tenon.WithConfig("prompt", map[string]any{"text": prompt.Coding})}, "编程助手", true, true, false},
	} {
		test.Run(check.name, func(test *testing.T) {
			test.Setenv("TENON_HOME", test.TempDir())
			dir := test.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("project-marker"), 0600); err != nil {
				test.Fatal(err)
			}
			captured := make(chan session.Request, 4)
			options := []tenon.Option{tenon.WithWorkdir(dir), tenon.WithStore(memstore.New()), tenon.WithSessionHooks(func(bindings *assemble.SessionCx) agent.Hooks {
				bindings.Agent.Model = observedModel{Model: bindings.Agent.Model, seen: captured}
				return agent.Hooks{}
			})}
			var calls atomic.Int32
			if check.execute {
				options = append(options, tenon.WithTools(tenon.Func("check", "check result", func(context.Context, struct{}) (any, error) {
					calls.Add(1)
					return "complete", nil
				})), tenontest.Model(tenontest.Reply("").CallTool("check", "{}"), tenontest.Reply("ok")))
			} else {
				options = append(options, tenontest.Model(tenontest.Reply("ok")))
			}
			app, err := tenon.New(append(options, check.options...)...)
			if err != nil {
				test.Fatal(err)
			}
			if err := app.Start(test.Context()); err != nil {
				test.Fatal(err)
			}
			defer app.Close(context.Background())
			reply, err := app.Ask(test.Context(), "", "请翻译 hello", nil)
			if err != nil || reply.Text != "ok" {
				test.Fatalf("reply=%v err=%v", reply, err)
			}
			if len(captured) == 0 || (check.execute && (calls.Load() != 1 || len(captured) != 2)) {
				test.Fatalf("模型请求 %d，工具执行 %d", len(captured), calls.Load())
			}
			for len(captured) > 0 {
				request := <-captured
				var system strings.Builder
				for _, block := range request.System {
					system.WriteString(block.Text)
				}
				var names []string
				for _, spec := range request.Tools {
					names = append(names, spec.Name)
				}
				body := system.String()
				if strings.Contains(body, "编程助手") != (check.role == "编程助手") || strings.Contains(body, role) != (check.role == role) ||
					strings.Contains(body, "project-marker") != check.instructions || slices.Contains(names, "read_file") != check.fileTools ||
					slices.Contains(names, "check") != check.execute {
					test.Fatalf("系统提示与工具不符：%q %v", body, names)
				}
				for _, name := range []string{"read_file", "shell", "write_file", "grep", "edit"} {
					if !slices.Contains(names, name) && strings.Contains(body, name) {
						test.Fatalf("提示中出现不可用的工具 %s：%q", name, body)
					}
				}
			}
		})
	}
}

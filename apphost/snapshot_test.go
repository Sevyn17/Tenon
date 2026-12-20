package apphost

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/tenontest/cfgtest"
)

type snapshotModel struct {
	requests []session.Request
}

func (model *snapshotModel) Stream(_ context.Context, request session.Request, _ func(string)) (session.AssistantItem, session.StopReason, error) {
	model.requests = append(model.requests, request)
	return session.AssistantItem{Content: session.Content{session.NewTextPart("固定回复")}}, session.StopReason{V: "stop"}, nil
}

func TestAssembledSnapshot(test *testing.T) {
	test.Setenv("TENON_HOME", test.TempDir())
	test.Setenv("TENON_BASE_URL", "")
	test.Setenv("TENON_MODEL", "")
	definitions := cfgtest.NewMem()
	if err := definitions.Put("reader", "format = \"tenon/v1\"\nid = \"reader\"\ndescription = \"只读\"\ntools = [\"read_file\"]\n"); err != nil {
		test.Fatal(err)
	}
	model := &snapshotModel{}
	runtime, err := Start(StartOptions{
		Flags: Flags{Workdir: test.TempDir(), MaxSteps: -1},
		App: AppOptions{
			MaxSteps: -1, DefaultAgent: "reader", Agents: []sessioncfg.Resolver{definitions},
			Hooks: func(scope *assemble.SessionCx) agent.Hooks {
				scope.Agent.Model = model
				return agent.Hooks{}
			},
		},
	})
	if err != nil {
		test.Fatal(err)
	}
	defer runtime.Close()
	built, err := runtime.BuildApp()
	if err != nil {
		test.Fatal(err)
	}
	if failures := built.Ready(test.Context()); len(failures) != 0 {
		test.Fatal(failures)
	}
	handle, err := runtime.Host.Open(test.Context(), "snapshot")
	if err != nil {
		test.Fatal(err)
	}
	for _, text := range []string{"第一轮", "第二轮"} {
		if err := handle.Do(host.Command{Kind: host.Send, ItemID: host.NewItemID(), Text: text}); err != nil {
			test.Fatal(err)
		}
		if err := handle.Wait(); err != nil {
			test.Fatal(err)
		}
	}
	if len(model.requests) != 2 {
		test.Fatalf("模型请求次数 = %d，期望 2", len(model.requests))
	}
	actual, err := json.MarshalIndent(model.requests, "", "  ")
	if err != nil {
		test.Fatal(err)
	}
	want, err := os.ReadFile("testdata/snapshot_assembled.json")
	if err != nil || strings.ReplaceAll(string(want), "\r\n", "\n") != string(actual)+"\n" {
		test.Fatalf("装配回归快照不一致（读取：%v）\n%s", err, actual)
	}
}

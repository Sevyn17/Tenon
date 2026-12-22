package tenon_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
	compactbasic "github.com/Sevyn17/tenon/modules/context/compact-basic"
	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/modelhub"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/tenontest"
)

func TestHistoryKeepsEntriesBeforeCompaction(test *testing.T) {
	ctx := test.Context()
	app := tenontest.New(test, tenontest.Model(tenontest.Reply(strings.Repeat("first", 500)), tenontest.Reply("second"), tenontest.Reply("summary")))
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	for _, input := range []string{"one", "two"} {
		if _, err := conversation.Send(ctx, input); err != nil {
			test.Fatal(err)
		}
	}
	before, err := conversation.History(ctx)
	if err != nil || len(before) != 4 {
		test.Fatalf("before: %d entries, %v", len(before), err)
	}
	cut := 2
	result, err := app.API().Compact(ctx, wire.CompactArgs{Session: conversation.ID(), Upto: &cut})
	if err != nil || result.Upto != cut {
		test.Fatalf("compaction: %+v, %v", result, err)
	}
	after, err := conversation.History(ctx)
	if err != nil || len(after) != len(before)+1 || after[len(before)].Item.Compaction == nil {
		test.Fatalf("after: %d entries, %v", len(after), err)
	}
	for index, entry := range before {
		if after[index].ID != entry.ID {
			test.Fatalf("history changed at %d", index)
		}
	}
}

func TestDeleteResetsCompactionForReusedSessionID(test *testing.T) {
	ctx := test.Context()
	app := tenontest.New(test)
	value, found := app.Internals().Assembly.Value(assemble.ServiceCompactor)
	compactor, typed := value.(*compactbasic.Compactor)
	if !found || !typed {
		test.Fatal("missing compact-basic service")
	}
	compactor.Auto, compactor.Window, compactor.MaxOutput = true, 4_000_000, 390_000
	catalog := app.Internals().Models.Hub.Catalog()
	model := modelhub.Model{Provider: "scripted", ContextWindow: compactor.Window, MaxOutput: compactor.MaxOutput}
	if err := catalog.Add(modelhub.LayerUser, "compactor test", modelhub.CatalogFile{Model: map[string]modelhub.Model{"test": model}}); err != nil {
		test.Fatal(err)
	}
	calls := 0
	compactor.Summarize = func(context.Context, session.Request) (string, error) {
		calls++
		return "summary", nil
	}
	core := session.New(&session.Config{Model: "test", Policy: session.DefaultPolicy()})
	content := session.Content{session.NewTextPart(strings.Repeat("sample", 100))}
	for count := 0; count < 2500; count++ {
		need, err := core.Input(content, nil)
		if err != nil {
			test.Fatal(err)
		}
		_, err = core.ModelDone(need.Model.RequestID, need.ID, session.AssistantItem{Content: content}, session.StopReason{V: "EndTurn"})
		if err != nil {
			test.Fatal(err)
		}
	}
	if _, err := core.Input(content, nil); err != nil {
		test.Fatal(err)
	}
	const id = "reused-session"
	create := func() {
		test.Helper()
		if _, err := app.Internals().Host.Create(ctx, id, "", nil); err != nil {
			test.Fatal(err)
		}
	}
	plan := func() bool {
		test.Helper()
		view, _, err := compactor.Plan(ctx, id, core, false)
		if err != nil {
			test.Fatal(err)
		}
		return view != nil
	}
	create()
	if !plan() || plan() || calls != 1 {
		test.Fatalf("invalid initial state, calls=%d", calls)
	}
	if _, err := app.API().Delete(ctx, wire.SessionArgs{Session: id}); err != nil {
		test.Fatal(err)
	}
	create()
	again := plan()
	test.Logf("after App.Delete + recreate: new plan=%v calls=%d", again, calls)
	if !again || calls != 2 {
		test.Fatal("deletion did not reset secondary threshold")
	}
}

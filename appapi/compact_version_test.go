package appapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/reqlog"
	"github.com/Sevyn17/tenon/runtime/session"
)

type compactDuring func()

func (run compactDuring) Plan(ctx context.Context, id string, core *session.Core, force bool) (*reqlog.CompactionView, map[string]any, error) {
	return run.At(ctx, id, core, core.Snapshot().Header.LogLen)
}

func (run compactDuring) At(_ context.Context, _ string, _ *session.Core, upto int) (*reqlog.CompactionView, map[string]any, error) {
	run()
	return &reqlog.CompactionView{Summary: session.Content{session.NewTextPart("old summary")}, Upto: upto},
		map[string]any{"turn_range": []uint32{1, 1}, "summary_recall": map[string]int{"first": 1}}, nil
}

func TestCompactUsesSourceCursor(test *testing.T) {
	ctx := test.Context()
	var during func()
	calls := 0
	app := newAppOpts(test, func(options *Options) {
		options.Compactor = compactDuring(func() {
			calls++
			if during != nil {
				during()
			}
		})
	})
	handle, err := app.Host().Open(ctx, "room")
	if err != nil {
		test.Fatal(err)
	}
	record := func(input string) {
		test.Helper()
		if err := handle.Do(host.Command{Kind: host.Record, Text: input}); err != nil {
			test.Fatal(err)
		}
	}
	record("withdrawn")
	_, failure := call2(test, app, "session.compact", `{"session":"room","if_cursor":0}`)
	wantCode(test, failure, wire.CodeConflict, wire.ConflictStale)
	if calls != 0 {
		test.Fatal("stale client paid for a summary")
	}
	during = func() {
		if _, err := app.Rewind(ctx, wire.RewindArgs{Session: "room", ToTurn: 1}); err != nil {
			test.Fatal(err)
		}
		record("replacement")
	}
	_, failure = call2(test, app, "session.compact", `{"session":"room"}`)
	wantCode(test, failure, wire.CodeConflict, wire.ConflictStale)
	request, err := session.BuildRequest(handle.Agent().Core.Context())
	if err != nil {
		test.Fatal(err)
	}
	messages, err := json.Marshal(request.Messages)
	if err != nil || calls != 1 || !strings.Contains(string(messages), "replacement") || strings.Contains(string(messages), "old summary") {
		test.Fatalf("calls=%d context=%s error=%v", calls, messages, err)
	}
	during = nil
	if _, failure := call2(test, app, "session.compact", `{"session":"room","upto":1}`); failure != nil {
		test.Fatal(failure)
	}
	loaded, err := app.DB().Load(ctx, "room", nil)
	if err != nil || len(loaded.Snapshot.Entries) != 1 {
		test.Fatalf("load: %+v %v", loaded, err)
	}
	entry := loaded.Snapshot.Entries[0]
	if calls != 2 || entry.Item.Compaction == nil || entry.Meta[session.MetaSource] != "user" || entry.Meta["summary_recall"] == nil || entry.Meta["turn_range"] == nil {
		test.Fatalf("calls=%d entry=%+v", calls, entry)
	}
}

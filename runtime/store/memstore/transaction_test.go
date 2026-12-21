package memstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

func TestTransactionClaimAndConcurrentWrite(test *testing.T) {
	rollback := errors.New("rollback")
	for _, outcome := range []error{nil, rollback} {
		ctx := test.Context()
		database := memstore.New()
		if err := database.IssueCorr(ctx, store.Pending{Corr: "late", SessionID: "room", IssuedIdx: 2}); err != nil {
			test.Fatal(err)
		}
		started := make(chan struct{})
		claimed := make(chan error, 1)
		written := make(chan error, 1)
		err := database.Tx(ctx, func(view store.Store) error {
			count, err := view.VoidCorrAfter(ctx, "room", 2)
			if err != nil || count != 1 {
				test.Fatalf("void: %d %v", count, err)
			}
			go func() {
				close(started)
				_, err := database.ClaimCorr(ctx, "late", "room", "")
				claimed <- err
			}()
			go func() {
				written <- database.IssueCorr(ctx, store.Pending{Corr: "independent", SessionID: "other"})
			}()
			<-started
			select {
			case err := <-claimed:
				test.Fatalf("读取到未提交的作废状态：%v", err)
			case <-time.After(25 * time.Millisecond):
			}
			return outcome
		})
		if !errors.Is(err, outcome) {
			test.Fatal(err)
		}
		select {
		case err := <-claimed:
			if outcome == nil && !errors.Is(err, store.ErrCorrRejected) || outcome == rollback && err != nil {
				test.Fatalf("事务结果 %v，领取结果 %v", outcome, err)
			}
		case <-time.After(5 * time.Second):
			test.Fatal("事务返回后领取仍在等待")
		}
		if err := <-written; err != nil {
			test.Fatal(err)
		}
		if _, err := database.ClaimCorr(ctx, "independent", "other", ""); err != nil {
			test.Fatalf("丢失并发写入：%v", err)
		}
	}
}

func TestTransactionPublishesCommittedStateOnly(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	header := session.New(&session.Config{}).Snapshot().Header
	if err := database.CreateSession(ctx, store.SessionMeta{ID: "room", AgentID: "main"}, header, nil); err != nil {
		test.Fatal(err)
	}
	now := time.Now()
	checkpoint := store.Checkpoint{SessionID: "room", Header: header, Preview: "before",
		Spans: []store.Span{{ID: "base", Kind: "turn", Start: now, End: now, Status: "done"}}}
	if err := database.Commit(ctx, checkpoint); err != nil {
		test.Fatal(err)
	}
	checkpoint.Preview = "after"
	checkpoint.Spans[0].ID = "new"
	checkpoint.Events = []store.Event{{Kind: store.EventMeta, Data: []byte(`{"title":"changed"}`)}}
	var delivered int
	database.OnCommit(func(event bus.Envelope) {
		if event.Kind != store.EventMeta {
			return
		}
		loaded, err := database.Load(ctx, "room", nil)
		if err != nil || loaded.Preview != "after" {
			test.Fatalf("通知早于提交：%+v %v", loaded, err)
		}
		delivered++
	})
	rollback := errors.New("rollback")
	for _, outcome := range []error{rollback, context.Canceled, nil} {
		txCtx, cancel := context.WithCancel(ctx)
		var retained store.Store
		err := database.Tx(txCtx, func(view store.Store) error {
			retained = view
			if err := view.Tx(txCtx, func(nested store.Store) error { return nested.Commit(txCtx, checkpoint) }); err != nil {
				return err
			}
			if delivered != 0 {
				test.Fatal("事务提交前已经通知")
			}
			if outcome == context.Canceled {
				cancel()
				return nil
			}
			return outcome
		})
		cancel()
		if !errors.Is(err, outcome) {
			test.Fatalf("期望 %v，实际 %v", outcome, err)
		}
		if _, err := retained.Exists(ctx, "room"); !errors.Is(err, memstore.ErrClosed) {
			test.Fatalf("事务结束后仍能使用视图：%v", err)
		}
		want := 0
		if outcome == nil {
			want = 1
		}
		rows, err := database.UsageSummary(ctx, "", nil)
		if err != nil || len(rows) != 1 || int(rows[0].Turns) != 1+want || delivered != want {
			test.Fatalf("事务 %v，用量 %+v，通知 %d，错误 %v", outcome, rows, delivered, err)
		}
	}
}

func TestEmptyPreviewClearedOnlyOnTruncate(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	header := session.New(&session.Config{}).Snapshot().Header
	if err := database.CreateSession(ctx, store.SessionMeta{ID: "room"}, header, nil); err != nil {
		test.Fatal(err)
	}
	zero := 0
	for _, step := range []struct {
		preview string
		from    *int
		want    string
	}{{"old", nil, "old"}, {"", nil, "old"}, {"", &zero, ""}} {
		if err := database.Commit(ctx, store.Checkpoint{SessionID: "room", Header: header, Preview: step.preview, TruncateFrom: step.from}); err != nil {
			test.Fatal(err)
		}
		loaded, err := database.Load(ctx, "room", nil)
		if err != nil || loaded.Preview != step.want {
			test.Fatalf("期望预览 %q，实际 %+v，错误 %v", step.want, loaded, err)
		}
	}
}

func TestTransactionDetachedSessions(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	core := session.New(&session.Config{})
	if err := core.Record(session.Content{session.NewTextPart("keep")}, nil); err != nil {
		test.Fatal(err)
	}
	state := core.Snapshot()
	empty := session.New(&session.Config{}).Snapshot().Header
	for _, id := range []string{"target", "owner"} {
		if err := database.CreateSession(ctx, store.SessionMeta{ID: id}, state.Header, state.Entries); err != nil {
			test.Fatal(err)
		}
	}
	span := store.Span{ID: "original", Status: "running", Attrs: []byte(`{"old":true}`)}
	if err := database.Commit(ctx, store.Checkpoint{SessionID: "owner", Header: state.Header, ExpectLogLen: 1, Spans: []store.Span{span}}); err != nil {
		test.Fatal(err)
	}
	epoch, err := database.AcquireLease(ctx, "owner", "before")
	if err != nil {
		test.Fatal(err)
	}
	before, err := database.Load(ctx, "owner", nil)
	if err != nil {
		test.Fatal(err)
	}
	rollback := errors.New("rollback")
	for _, change := range []struct {
		name  string
		apply func(store.Store) error
	}{
		{"title", func(view store.Store) error {
			title := "other"
			return view.(store.SessionMetaStore).UpdateSessionMeta(ctx, "owner", &title, map[string]any{"key": true})
		}},
		{"workdir", func(view store.Store) error {
			return view.(store.SessionMetaStore).SetWorkdir(ctx, "owner", "/other")
		}},
		{"sleep", func(view store.Store) error { return view.SetSessionStatus(ctx, "owner", "active", "sleeping", epoch) }},
		{"acquire", func(view store.Store) error {
			_, err := view.AcquireLease(ctx, "owner", "after")
			return err
		}},
		{"release", func(view store.Store) error { return view.ReleaseLease(ctx, "owner", "before", epoch) }},
		{"delete", func(view store.Store) error { return view.DeleteSession(ctx, "owner", nil) }},
		{"prune", func(view store.Store) error {
			_, err := view.(store.PruneStore).Prune(ctx, time.Now().Add(time.Hour))
			return err
		}},
		{"foreign-span", func(view store.Store) error {
			return view.Commit(ctx, store.Checkpoint{SessionID: "target", Header: state.Header, ExpectLogLen: 1,
				Spans: []store.Span{{ID: span.ID, Status: "done"}}})
		}},
		{"rewind", func(view store.Store) error {
			zero := 0
			return view.Commit(ctx, store.Checkpoint{SessionID: "owner", Header: empty, ExpectLogLen: 1, TruncateFrom: &zero})
		}},
	} {
		test.Run(change.name, func(test *testing.T) {
			err := database.Tx(ctx, func(view store.Store) error {
				if err := change.apply(view); err != nil {
					return err
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				test.Fatal(err)
			}
			if after, err := database.Load(ctx, "owner", nil); err != nil || !reflect.DeepEqual(after, before) {
				test.Fatalf("会话已改变：%+v %v", after, err)
			}
			if status, err := database.SessionStatus(ctx, "owner"); err != nil || status != "active" {
				test.Fatalf("状态：%q %v", status, err)
			}
			if err := database.RenewLease(ctx, "owner", "before", epoch); err != nil {
				test.Fatal(err)
			}
			if events, cursor, err := database.Replay(ctx, "owner", 0); err != nil || len(events) != 1 || cursor != before.Cursor {
				test.Fatalf("回放：%+v %d %v", events, cursor, err)
			}
			if spans := database.SpansForTest("owner"); !reflect.DeepEqual(spans, []store.Span{span}) {
				test.Fatalf("跨会话 span：%+v", spans)
			}
		})
	}
}

func TestTransactionPanicClosesViewAndEventDataIsDetached(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	core := session.New(&session.Config{})
	if err := database.CreateSession(ctx, store.SessionMeta{ID: "room"}, core.Snapshot().Header, nil); err != nil {
		test.Fatal(err)
	}
	if err := core.Record(session.Content{session.NewTextPart("keep")}, nil); err != nil {
		test.Fatal(err)
	}
	state := core.Snapshot()
	checkpoint := store.Checkpoint{SessionID: "room", Header: state.Header, Append: state.Entries}
	delivered := 0
	database.OnCommit(func(event bus.Envelope) {
		delivered++
		event.Data.(map[string]any)["entry"].(json.RawMessage)[0] = '!'
	})
	var retained store.Store
	func() {
		defer func() {
			if recover() != "stop" {
				test.Error("事务没有传出预期的 panic")
			}
		}()
		_ = database.Tx(ctx, func(view store.Store) error {
			retained = view
			if err := view.Commit(ctx, checkpoint); err != nil {
				test.Fatal(err)
			}
			panic("stop")
		})
	}()
	if err := retained.Tx(ctx, func(store.Store) error { return nil }); !errors.Is(err, memstore.ErrClosed) || delivered != 0 {
		test.Fatalf("视图可用或已通知：%v %d", err, delivered)
	}
	if err := database.Tx(ctx, func(view store.Store) error { return view.Commit(ctx, checkpoint) }); err != nil {
		test.Fatal(err)
	}
	if entries, err := database.Entries(ctx, "room", 0, 1); err != nil || len(entries) != 1 || delivered != 1 {
		test.Fatalf("通知污染存储：%v %d %v", entries, delivered, err)
	}
}

func BenchmarkTransactionSnapshot(bench *testing.B) {
	benchmarkSessionWrite(bench, 0)
}

func BenchmarkTransactionOtherSessions(bench *testing.B) {
	for _, other := range []int{10, 100, 500} {
		bench.Run(fmt.Sprintf("extra_%d", other), func(bench *testing.B) { benchmarkSessionWrite(bench, other) })
	}
}

func benchmarkSessionWrite(bench *testing.B, other int) {
	ctx := bench.Context()
	database := memstore.New()
	defer database.Close()
	header := session.New(&session.Config{}).Snapshot().Header
	if err := database.CreateSession(ctx, store.SessionMeta{ID: "room"}, header, nil); err != nil {
		bench.Fatal(err)
	}
	for index := range other {
		core := session.New(&session.Config{})
		for range 100 {
			if err := core.Record(session.Content{session.NewTextPart("synthetic")}, nil); err != nil {
				bench.Fatal(err)
			}
		}
		state := core.Snapshot()
		if err := database.CreateSession(ctx, store.SessionMeta{ID: fmt.Sprint(index)}, state.Header, state.Entries); err != nil {
			bench.Fatal(err)
		}
	}
	bench.ReportAllocs()
	for bench.Loop() {
		if err := database.Tx(ctx, func(view store.Store) error {
			return view.Commit(ctx, store.Checkpoint{SessionID: "room", Header: header})
		}); err != nil {
			bench.Fatal(err)
		}
	}
}

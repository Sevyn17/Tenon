package host

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

var errRewindFault = errors.New("injected rewind failure")

func TestRewindCommandReplyOnExit(test *testing.T) {
	exit := make(chan struct{})
	close(exit)
	for _, expected := range []error{nil, errRewindFault} {
		for range 64 {
			result := make(chan error, 1)
			result <- expected
			if err := awaitCommand(result, exit); err != expected {
				test.Fatalf("expected %v, got %v", expected, err)
			}
		}
	}
	if err := awaitCommand(make(chan error, 1), exit); !errors.Is(err, ErrClosed) {
		test.Fatalf("unprocessed command got %v", err)
	}
}

type rewindFaultStore struct {
	store.Store
	fault      string
	seen       atomic.Bool
	beforeTx   func() error
	afterWrite func()
	replay     func(*bus.Envelope)
}

func (database *rewindFaultStore) Replay(ctx context.Context, id string, cursor int64) ([]bus.Envelope, int64, error) {
	events, watermark, err := database.Store.Replay(ctx, id, cursor)
	if database.replay != nil && len(events) > 0 && events[0].Kind == store.EventRewind {
		database.replay(&events[0])
	}
	return events, watermark, err
}

func (database *rewindFaultStore) Tx(ctx context.Context, action func(store.Store) error) error {
	if database.beforeTx != nil {
		if err := database.beforeTx(); err != nil {
			return err
		}
	}
	err := database.Store.Tx(ctx, func(view store.Store) error {
		if database.fault == "lost" {
			return action(view)
		}
		wrapped := &rewindFaultStore{Store: view, fault: database.fault}
		err := action(wrapped)
		if err == nil && database.fault == "rollback" {
			database.seen.Store(true)
			return errRewindFault
		}
		if wrapped.seen.Load() {
			database.seen.Store(true)
		}
		return err
	})
	if err == nil && database.fault == "lost" && !database.seen.Swap(true) {
		if database.afterWrite != nil {
			database.afterWrite()
		}
		return errRewindFault
	}
	return err
}

func (database *rewindFaultStore) Commit(ctx context.Context, checkpoint store.Checkpoint) error {
	if checkpoint.TruncateFrom != nil && database.fault == "reject" && !database.seen.Swap(true) {
		return errRewindFault
	}
	return database.Store.Commit(ctx, checkpoint)
}

func (database *rewindFaultStore) VoidCorrAfter(ctx context.Context, sessionID string, index int) (int, error) {
	if database.fault == "void" && !database.seen.Swap(true) {
		return 0, errRewindFault
	}
	return database.Store.VoidCorrAfter(ctx, sessionID, index)
}

func TestRewindZeroCursorIsNotOmitted(test *testing.T) {
	rig := newRig(test, nil, &fakeModel{})
	defer rig.h.Close()
	handle := mustOpen(test, rig.h, "room")
	var zero int64
	request := Command{Kind: Rewind, ToTurn: 1, IfCursor: &zero}
	if err := handle.Do(request); err != nil {
		test.Fatalf("空会话的游标 0 应有效：%v", err)
	}
	ask(test, handle, "new input")
	if err := handle.Do(request); !errors.Is(err, ErrStale) {
		test.Fatalf("新输入后游标 0 应过期：%v", err)
	}
	if head(test, rig, "room").LogLen != 2 {
		test.Fatal("旧游标截掉了新输入")
	}
	request.IfCursor = nil
	if err := handle.Do(request); err != nil || head(test, rig, "room").LogLen != 0 {
		test.Fatalf("省略游标仍应兼容原回退行为：%v", err)
	}
}

func TestRewindRechecksCursorInsideTransaction(test *testing.T) {
	ctx := test.Context()
	memory := memstore.New()
	database := &rewindFaultStore{Store: memory}
	rig := newRig(test, database, &fakeModel{})
	defer rig.h.Close()
	handle := mustOpen(test, rig.h, "room")
	ask(test, handle, "keep")
	ask(test, handle, "also keep")
	before, err := LoadHead(ctx, database, "room")
	if err != nil {
		test.Fatal(err)
	}
	database.beforeTx = func() error { return memory.SetWorkdir(ctx, "room", "changed") }
	if err := handle.Do(Command{Kind: Rewind, ToTurn: 2, IfCursor: &before.Cursor}); !errors.Is(err, ErrStale) {
		test.Fatalf("预检后只改目录也必须拒绝旧游标：%v", err)
	}
	after, err := LoadHead(ctx, database, "room")
	if err != nil {
		test.Fatal(err)
	}
	if after.Meta.Workdir != "changed" || after.Cursor != before.Cursor+1 {
		test.Fatalf("只应提交目录变更：%q，游标 %d → %d", after.Meta.Workdir, before.Cursor, after.Cursor)
	}
	if after.Snapshot.Header.LogLen != before.Snapshot.Header.LogLen || after.Snapshot.Header.LastEntryID != before.Snapshot.Header.LastEntryID {
		test.Fatal("事务内发现过期后不应截断日志")
	}
}

func TestRewindAcceptance(test *testing.T) {
	for _, fault := range []string{"success", "reject", "lost", "void", "rollback"} {
		test.Run(fault, func(test *testing.T) {
			ctx := context.Background()
			database := &rewindFaultStore{Store: memstore.New(), fault: fault}
			hostRig := newRig(test, database, &fakeModel{})
			var committed atomic.Int32
			database.OnCommit(func(event bus.Envelope) {
				if event.Kind == store.EventRewind {
					committed.Add(1)
				}
			})
			hostRig.h.Bus = bus.New(0)
			defer hostRig.h.Bus.Close()
			events := hostRig.h.Bus.Subscribe(ctx, bus.Filter{Kinds: []string{EventRewound}})
			defer events.Close()
			handle := mustOpen(test, hostRig.h, "s")
			defer func() { _ = handle.Post(Command{Kind: Close}) }()
			for _, input := range []string{"one", "two", "three"} {
				ask(test, handle, input)
			}
			read := func() *store.Loaded {
				test.Helper()
				loaded, err := database.Load(ctx, "s", nil)
				if err != nil {
					test.Fatal(err)
				}
				return loaded
			}
			history := func(loaded *store.Loaded) string {
				test.Helper()
				encoded, err := json.Marshal(loaded.Snapshot.Entries)
				if err != nil {
					test.Fatal(err)
				}
				return string(encoded)
			}
			before := read()
			original := history(before)
			if before.Snapshot.Header.LogLen != 6 || len(before.Snapshot.Entries) != 6 {
				test.Fatal("expected three completed turns")
			}
			pending := []store.Pending{
				{Corr: "before", SessionID: "s", ReplyTo: "agent:a", IssuedIdx: 1},
				{Corr: "boundary", SessionID: "s", ReplyTo: "agent:a", IssuedIdx: 2},
				{Corr: "after", SessionID: "s", ReplyTo: "agent:a", IssuedIdx: 6},
				{Corr: "other", SessionID: "other", ReplyTo: "agent:a", IssuedIdx: 6},
			}
			for _, reply := range pending {
				if err := database.IssueCorr(ctx, reply); err != nil {
					test.Fatal(err)
				}
			}
			commandErr := handle.Do(Command{Kind: Rewind, ToTurn: 2})
			if fault != "success" && !database.seen.Load() {
				test.Fatal("fault injection point was not reached")
			}
			after := read()
			durable, _, err := database.Replay(ctx, "s", before.Cursor)
			if err != nil {
				test.Fatal(err)
			}
			count := 0
			for _, event := range durable {
				if event.Kind == store.EventRewind {
					count++
				}
			}
			notified := false
			select {
			case event := <-events.C():
				notified = true
				if payload, ok := event.Data.(map[string]any); !ok || payload["corr_voided"] != 2 || payload["to"] != 2 {
					test.Fatalf("wrong notification: %+v", event.Data)
				}
			default:
			}
			if int(committed.Load()) != count {
				test.Fatalf("notified %d durable events, replay has %d", committed.Load(), count)
			}
			rolledBack := fault == "reject" || fault == "void" || fault == "rollback"
			test.Logf("injected=%v command=%v log=%d durable=%d notified=%v", database.seen.Load(), commandErr, after.Snapshot.Header.LogLen, count, notified)
			for _, reply := range pending {
				_, claimErr := database.ClaimCorr(ctx, reply.Corr, reply.SessionID, reply.ReplyTo)
				if rolledBack || reply.IssuedIdx < 2 || reply.SessionID != "s" {
					if claimErr != nil {
						test.Errorf("valid correlation at index %d was rejected: %v", reply.IssuedIdx, claimErr)
					}
				} else if !errors.Is(claimErr, store.ErrCorrRejected) {
					test.Errorf("expected correlation rejection at index %d, got %v", reply.IssuedIdx, claimErr)
				}
			}
			if !rolledBack {
				if after.Snapshot.Header.LogLen != 2 || count != 1 {
					test.Error("expected one durable rewind to two entries")
				}
				if commandErr != nil || !notified {
					test.Errorf("confirmed rewind not acknowledged: %v", commandErr)
				}
				if err := handle.Do(Command{Kind: Rewind, ToTurn: 2}); err != nil || committed.Load() != 1 {
					test.Fatalf("repeat rewind changed the session: %v", err)
				}
				select {
				case <-events.C():
					test.Error("duplicate notification")
				default:
				}
				ask(test, handle, "new input")
				updated := history(read())
				if err := handle.Do(Command{Kind: Rewind, ToTurn: 2, IfCursor: &after.Cursor}); !errors.Is(err, ErrStale) || history(read()) != updated {
					test.Fatalf("stale rewind affected new input: %v", err)
				}
				return
			}
			if !errors.Is(commandErr, errRewindFault) || errors.Is(commandErr, ErrRewindUnknown) || history(after) != original || count != 0 || notified {
				test.Fatal("rejected rewind did not preserve the committed state and original error")
			}
			theme := Command{Kind: SetExt, Key: "plugin.theme", Value: "dark"}
			err = handle.Do(theme)
			if errors.Is(err, ErrClosed) {
				select {
				case <-handle.Done():
				case <-time.After(3 * time.Second):
					test.Fatal("old handle did not terminate")
				}
				handle, err = hostRig.h.OpenExisting(ctx, "s")
				if err != nil {
					test.Fatal(err)
				}
				err = handle.Do(theme)
			}
			if err != nil {
				test.Fatal(err)
			}
			saved := read()
			if history(saved) != original || saved.Snapshot.Header.LogLen != 6 || saved.Snapshot.Header.Ext[theme.Key] != theme.Value {
				test.Fatalf("SetExt must only change the theme, log length %d -> %d", before.Snapshot.Header.LogLen, saved.Snapshot.Header.LogLen)
			}
			handle = reopen(test, hostRig, handle, "s")
			if history(read()) != original || handle.Agent().Committed().Header.Ext[theme.Key] != theme.Value {
				test.Fatal("reopened session lost the original history or theme")
			}
		})
	}
}

func TestRewindReceiptEvidence(test *testing.T) {
	for _, sample := range []struct {
		name     string
		target   any
		toTurn   uint32
		accepted bool
	}{
		{"int64", int64(2), 2, true},
		{"json-number", json.Number("2"), 2, true},
		{"json-float", float64(2), 2, true},
		{"json-zero", float64(0), 1, true},
		{"different-session", 2, 2, false},
		{"fraction", 2.5, 2, false},
		{"wrong-index", 3, 2, false},
		{"string", "2", 2, false},
		{"missing", nil, 1, false},
		{"overflow", json.Number("18446744073709551616"), 1, false},
	} {
		test.Run(sample.name, func(test *testing.T) {
			database := &rewindFaultStore{Store: memstore.New(), fault: "lost"}
			database.replay = func(event *bus.Envelope) {
				if sample.name == "different-session" {
					event.Session = "other"
				}
				data := map[string]any{}
				if sample.target != nil {
					data["to"] = sample.target
				}
				event.Data = data
			}
			rig := newRig(test, database, &fakeModel{})
			handle := mustOpen(test, rig.h, "s")
			defer func() { _ = handle.Post(Command{Kind: Close}) }()
			ask(test, handle, "one")
			ask(test, handle, "two")
			err := handle.Do(Command{Kind: Rewind, ToTurn: sample.toTurn})
			if !database.seen.Load() || head(test, rig, "s").LogLen != int(sample.toTurn-1)*2 {
				test.Fatal("expected a committed rewind with a lost receipt")
			}
			if sample.accepted {
				if err != nil {
					test.Fatalf("valid receipt: %v", err)
				}
			} else if !errors.Is(err, ErrRewindUnknown) || !errors.Is(err, errRewindFault) {
				test.Fatalf("invalid evidence must remain unknown: %v", err)
			}
		})
	}
}

func TestRewindUnknownOnTakeover(test *testing.T) {
	ctx := context.Background()
	database := &rewindFaultStore{Store: memstore.New(), fault: "lost"}
	hostRig := newRig(test, database, &fakeModel{})
	handle := mustOpen(test, hostRig.h, "s")
	ask(test, handle, "first")
	ask(test, handle, "second")
	database.afterWrite = func() {
		if _, err := database.AcquireLease(ctx, "s", "another"); err != nil {
			test.Error(err)
		}
	}
	err := handle.Do(Command{Kind: Rewind, ToTurn: 2})
	if !errors.Is(err, ErrRewindUnknown) || !errors.Is(err, errRewindFault) {
		test.Fatalf("expected uncertain rewind, got %v", err)
	}
	<-handle.Done()
	if head(test, hostRig, "s").LogLen != 2 {
		test.Fatal("committed rewind was lost")
	}
}

func TestRewindUnknownWhenEvidenceChanges(test *testing.T) {
	for _, change := range []string{"expired", "new-event"} {
		test.Run(change, func(test *testing.T) {
			ctx := test.Context()
			memory := memstore.New()
			database := &rewindFaultStore{Store: memory, fault: "lost"}
			hostRig := newRig(test, database, &fakeModel{})
			handle := mustOpen(test, hostRig.h, "s")
			ask(test, handle, "first")
			ask(test, handle, "second")
			database.afterWrite = func() {
				if change == "expired" {
					if _, err := memory.Prune(ctx, time.Now().Add(time.Hour)); err != nil {
						test.Error(err)
					}
					return
				}
				if err := memory.SetWorkdir(ctx, "s", "other"); err != nil {
					test.Error(err)
				}
			}
			if err := handle.Do(Command{Kind: Rewind, ToTurn: 2}); !errors.Is(err, ErrRewindUnknown) {
				test.Fatalf("insufficient evidence: %v", err)
			}
			<-handle.Done()
			if head(test, hostRig, "s").LogLen != 2 {
				test.Fatal("committed rewind was lost")
			}
		})
	}
}

func TestRewindAcceptancePublishedSnapshot(test *testing.T) {
	ctx := context.Background()
	database := &rewindFaultStore{Store: memstore.New(), fault: "reject"}
	hostRig := newRig(test, database, &fakeModel{})
	handle := mustOpen(test, hostRig.h, "s")
	for _, boundary := range []int{2, 4} {
		ask(test, handle, "first")
		ask(test, handle, "second")
		if err := handle.Do(Command{Kind: Compact, Text: "summary", Upto: boundary}); err != nil {
			test.Fatal(err)
		}
	}
	ask(test, handle, "last")
	handle = reopen(test, hostRig, handle, "s")
	defer func() { _ = handle.Post(Command{Kind: Close}) }()
	before := handle.Agent().Committed()
	if before.Base != 4 || before.Header.LogLen != 12 {
		test.Fatalf("expected initial window [4,12), got [%d,%d)", before.Base, before.Header.LogLen)
	}
	if err := handle.Do(Command{Kind: Rewind, ToTurn: 3}); !errors.Is(err, errRewindFault) {
		test.Fatalf("expected rejected commit, got %v", err)
	}
	stored, err := database.Load(ctx, "s", nil)
	if err != nil {
		test.Fatal(err)
	}
	published := handle.Agent().Committed()
	if stored.Snapshot.Header.LogLen != before.Header.LogLen || stored.Snapshot.Header.CompactionBase != before.Header.CompactionBase ||
		published.Header.LogLen != before.Header.LogLen || published.Header.CompactionBase != before.Header.CompactionBase || published.Base != before.Base {
		test.Fatalf("after rejection: stored [%d,%d), published [%d,%d)", stored.Snapshot.Header.CompactionBase, stored.Snapshot.Header.LogLen, published.Base, published.Header.LogLen)
	}
}

func TestRewindRejectedWindow(test *testing.T) {
	for _, target := range []uint32{2, 4} {
		database := &rewindFaultStore{Store: memstore.New(), fault: "reject"}
		hostRig := newRig(test, database, &fakeModel{})
		handle := compactedOne(test, hostRig)
		before := handle.Agent().Committed()
		if err := handle.Do(Command{Kind: Rewind, ToTurn: target}); !errors.Is(err, errRewindFault) {
			test.Fatalf("turn %d: %v", target, err)
		}
		select {
		case <-handle.Done():
		case <-time.After(3 * time.Second):
			test.Fatal("failed actor is still running")
		}
		if err := handle.Do(Command{Kind: SetExt, Key: "theme", Value: "stale"}); !errors.Is(err, ErrClosed) {
			test.Fatalf("old actor accepted a write: %v", err)
		}
		if current := handle.Agent().Core.Snapshot(); current.Header.LogLen != before.Header.LogLen || current.Base != before.Base {
			test.Fatalf("turn %d: failed rewind leaked into the old core", target)
		}
		fresh, err := hostRig.h.OpenExisting(context.Background(), "s")
		if err != nil {
			test.Fatal(err)
		}
		if err := fresh.Do(Command{Kind: SetExt, Key: "theme", Value: "dark"}); err != nil {
			test.Fatal(err)
		}
		after := fresh.Agent().Committed()
		if before.Base != after.Base || before.Header.LogLen != after.Header.LogLen || after.Header.Ext["theme"] != "dark" {
			test.Fatalf("turn %d: changed window or missing theme", target)
		}
		for index, entry := range before.Entries {
			if entry.ID != after.Entries[index].ID {
				test.Fatalf("turn %d: changed entry %d", target, index)
			}
		}
		if err := fresh.Do(Command{Kind: Close}); err != nil {
			test.Fatal(err)
		}
		<-fresh.Done()
	}
}

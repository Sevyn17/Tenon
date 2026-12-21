package host

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

var errRejectIdleWrite = errors.New("rejected the requested idle write")

type rejectIdleStore struct {
	*memstore.Store
	fail atomic.Bool
}

type rejectIdleView struct {
	store.Store
	store.SessionMetaStore
	fail *atomic.Bool
}

func (view rejectIdleView) Commit(ctx context.Context, checkpoint store.Checkpoint) error {
	if view.fail.Swap(false) {
		return errRejectIdleWrite
	}
	return view.Store.Commit(ctx, checkpoint)
}

func (database *rejectIdleStore) Tx(ctx context.Context, action func(store.Store) error) error {
	return database.Store.Tx(ctx, func(view store.Store) error {
		return action(rejectIdleView{view, view.(store.SessionMetaStore), &database.fail})
	})
}

func (database *rejectIdleStore) Commit(ctx context.Context, checkpoint store.Checkpoint) error {
	if database.fail.Swap(false) {
		return errRejectIdleWrite
	}
	return database.Store.Commit(ctx, checkpoint)
}

func idleProbeFixture(test *testing.T) (*rejectIdleStore, *Host, Handle, func() *store.Loaded) {
	test.Helper()
	database := &rejectIdleStore{Store: memstore.New()}
	host := newRig(test, database, &fakeModel{}).h
	original := host.New
	host.New = func(id, definition string) (*agent.Agent, *session.Config, error) {
		runtime, config, err := original(id, definition)
		if err == nil {
			runtime.Ctx = callctx.New(callctx.Options{SessionID: id, Tenant: store.Tenant})
		}
		return runtime, config, err
	}
	handle := mustOpen(test, host, "s")
	for _, input := range []string{"one", "two", "three"} {
		ask(test, handle, input)
	}
	read := func() *store.Loaded {
		test.Helper()
		zero := 0
		loaded, err := database.Load(test.Context(), "s", &zero)
		if err != nil {
			test.Fatal(err)
		}
		return loaded
	}
	if current := read(); current.Snapshot.Header.LogLen != 6 {
		test.Fatal("fixture should start with six entries")
	}
	return database, host, handle, read
}

func TestReviewIdleWriteIsolation(test *testing.T) {
	limit := uint32(43)
	for _, sample := range []struct {
		name    string
		command Command
	}{
		{"record", Command{Kind: Record, Text: "rejected record"}},
		{"extension", Command{Kind: SetExt, Key: "test.rejected", Value: "rejected"}},
		{"config", Command{Kind: SetConfig, MaxSteps: &limit}},
		{"compact", Command{Kind: Compact, Text: "rejected summary", Upto: 2}},
		{"directory", Command{Kind: SetWorkdir, Text: test.TempDir()}},
	} {
		test.Run(sample.name, func(test *testing.T) {
			database, host, handle, read := idleProbeFixture(test)
			defer func() { _ = handle.Do(Command{Kind: Close}) }()
			state := func() string {
				current := read()
				header := current.Snapshot.Header
				return fmt.Sprintf("len=%d ext=%v steps=%d compact=%d dirSet=%v", header.LogLen, header.Ext["test.rejected"], header.Config.Policy.MaxSteps, header.CompactionBase, current.Meta.Workdir != "")
			}
			before := state()
			database.fail.Store(true)
			if err := handle.Do(sample.command); !errors.Is(err, errRejectIdleWrite) {
				test.Fatalf("commit fault was not observed: %v", err)
			}
			afterError := state()
			if handle.Agent().Ctx.Workdir() != "" || handle.Agent().Committed().Header.LogLen != 6 {
				test.Fatal("failed command changed live context or published snapshot")
			}
			unrelated := Command{Kind: SetExt, Key: "test.theme", Value: "dark"}
			err := handle.Do(unrelated)
			if errors.Is(err, ErrClosed) {
				select {
				case <-handle.Done():
				case <-time.After(3 * time.Second):
					test.Fatal("old actor did not close")
				}
				handle, err = host.OpenExisting(test.Context(), "s")
				if err == nil {
					err = handle.Do(unrelated)
				}
			}
			if err != nil || read().Snapshot.Header.Ext["test.theme"] != "dark" {
				test.Fatalf("unrelated command failed: %v", err)
			}
			afterTheme := state()
			if before != afterError || before != afterTheme {
				test.Errorf("before [%s], rejected [%s], theme only [%s]", before, afterError, afterTheme)
			}
			if err := handle.Do(Command{Kind: Close}); err != nil {
				test.Fatal(err)
			}
			<-handle.Done()
			handle = mustOpen(test, host, "s")
			if current := handle.Agent().Committed(); current.Header.LogLen != 6 || current.Header.Ext["test.theme"] != "dark" || state() != before {
				test.Fatal("unexpected state after restart")
			}
		})
	}
}

func TestReviewRewindProjection(test *testing.T) {
	_, _, handle, read := idleProbeFixture(test)
	defer func() { _ = handle.Do(Command{Kind: Close}) }()
	for _, turn := range []uint32{2, 1} {
		if err := handle.Do(Command{Kind: Rewind, ToTurn: turn}); err != nil {
			test.Fatal(err)
		}
		current := read()
		entries := current.Snapshot.Entries
		if len(entries) != int(turn-1)*2 {
			test.Fatalf("unexpected history length: %d", len(entries))
		}
		if len(entries) > 0 && current.Snapshot.Header.LastEntryID != entries[len(entries)-1].ID {
			test.Errorf("after keeping %d entries, LastEntryID differs from the retained tail", len(entries))
		}
		if expected := store.Preview(entries); expected != current.Preview {
			test.Errorf("after keeping %d entries, stored preview=%q expected=%q", len(entries), current.Preview, expected)
		}
	}
	ask(test, handle, "again")
	if current := read(); current.Preview != "re:again" || current.Snapshot.Header.LastEntryID != current.Snapshot.Entries[1].ID {
		test.Fatal("continued conversation did not refresh projection")
	}
}

func TestWorkdirPreparationAndCommit(test *testing.T) {
	database, _, handle, read := idleProbeFixture(test)
	defer func() { _ = handle.Do(Command{Kind: Close}) }()
	runtime := handle.Agent()
	dir := test.TempDir()
	refreshErr := errors.New("cannot render")
	runtime.SystemForWorkdir = func(requested string) ([]session.SystemBlock, error) {
		if runtime.Ctx.Workdir() != "" || requested != dir {
			return nil, errors.New("workdir leaked before commit")
		}
		return []session.SystemBlock{{Text: requested}}, refreshErr
	}
	before := read()
	if err := handle.Do(Command{Kind: SetWorkdir, Text: dir}); !errors.Is(err, refreshErr) {
		test.Fatal(err)
	}
	if current := read(); current.Cursor != before.Cursor || current.Meta.Workdir != "" || runtime.Ctx.Workdir() != "" {
		test.Fatal("render error changed directory or emitted an event")
	}
	refreshErr = nil
	if err := handle.Do(Command{Kind: SetWorkdir, Text: dir}); err != nil {
		test.Fatal(err)
	}
	current := read()
	if current.Meta.Workdir != dir || runtime.Ctx.Workdir() != dir || current.Snapshot.Header.Config.System[0].Text != dir || current.Snapshot.Header.LogLen != 7 {
		test.Fatal("metadata, tools and model must use the same committed workdir")
	}
	events, _, err := database.Replay(test.Context(), "s", before.Cursor)
	if err != nil || len(events) < 2 || events[0].Kind != store.EventMeta {
		test.Fatal(events, err)
	}
}

func TestIdleWritesPreserveSuspension(test *testing.T) {
	_, _, handle, read := idleProbeFixture(test)
	defer func() { _ = handle.Do(Command{Kind: Close}) }()
	for _, command := range []Command{{Kind: Suspend, Text: "limit"}, {Kind: SetExt, Key: "theme", Value: "dark"}, {Kind: Rewind, ToTurn: 2}} {
		if err := handle.Do(command); err != nil {
			test.Fatal(err)
		}
		if saved := read(); saved.RunState != "suspended" || saved.Snapshot.Header.Ext["rt.suspended"] != "limit" {
			test.Fatalf("%s changed suspension to %s", command.Kind, saved.RunState)
		}
	}
	if err := handle.Do(Command{Kind: Resume}); err != nil || read().RunState != "idle" {
		test.Fatal("resume", err)
	}
}

func TestCompactionReleasesResidentHistory(test *testing.T) {
	_, _, handle, read := idleProbeFixture(test)
	defer func() { _ = handle.Do(Command{Kind: Close}) }()
	for _, cut := range []int{2, 4} {
		if err := handle.Do(Command{Kind: Compact, Upto: cut, Text: "summary"}); err != nil {
			test.Fatal(err)
		}
		snapshot := handle.Agent().Committed()
		if snapshot.Base != cut || len(snapshot.Entries)+cut != snapshot.Header.LogLen || len(read().Snapshot.Entries) != snapshot.Header.LogLen {
			test.Fatalf("window [%d,%d), cut %d", snapshot.Base, snapshot.Header.LogLen, cut)
		}
	}
}

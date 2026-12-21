package appapi

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/store"
)

func TestForkReplayAfterSourceRewind(test *testing.T) {
	for _, target := range []string{"", "explicit"} {
		test.Run("target="+target, func(test *testing.T) {
			ctx := test.Context()
			app := newApp(test)
			source, err := app.Host().Create(ctx, "src", "", nil)
			if err != nil {
				test.Fatal(err)
			}
			if err := source.Do(host.Command{Kind: host.Record, Text: "first"}); err != nil {
				test.Fatal(err)
			}
			before, err := app.Get(ctx, wire.SessionArgs{Session: "src"})
			if err != nil {
				test.Fatal(err)
			}
			turn := uint32(2)
			args := wire.ForkArgs{Session: "src", To: target, ClientID: "retry", UptoTurn: &turn, IfCursor: &before.Cursor}
			first, err := app.Fork(ctx, args)
			if err != nil || first.Log.Len != 1 {
				test.Fatalf("fork: %+v, %v", first, err)
			}
			child, ok := app.Host().Get(first.ID)
			if !ok {
				test.Fatal("missing child")
			}
			if err := child.Do(host.Command{Kind: host.SetExt, Key: host.ExtForkRequest, Value: "replacement"}); err == nil {
				test.Fatal("request marker must be reserved")
			}
			if err := child.Do(host.Command{Kind: host.Drain}); err != nil {
				test.Fatal(err)
			}
			<-child.Done()
			if _, err := app.Rewind(ctx, wire.RewindArgs{Session: "src", ToTurn: 1}); err != nil {
				test.Fatal(err)
			}
			args.Origin = "fork"
			second, err := app.Fork(ctx, args)
			if err != nil || second.ID != first.ID || second.Log.Len != 1 {
				test.Fatalf("replay after rewind: %+v, %v", second, err)
			}
			if _, ok := app.Host().Get(first.ID); ok {
				test.Fatal("replay should not wake the destination")
			}
			args.To = first.ID
			for _, mutate := range []func(*wire.ForkArgs){
				func(request *wire.ForkArgs) { request.UptoTurn = nil },
				func(request *wire.ForkArgs) { request.IfCursor = nil },
				func(request *wire.ForkArgs) { request.Origin = "side" },
				func(request *wire.ForkArgs) { request.ClientID = "other" },
				func(request *wire.ForkArgs) { request.Session = "other" },
			} {
				changed := args
				mutate(&changed)
				_, err := app.Fork(ctx, changed)
				wantCode(test, AsError(err), wire.CodeConflict, wire.ConflictExists)
			}
		})
	}
}

func TestForkDoesNotMistakeCreationConflictForReplay(test *testing.T) {
	ctx := test.Context()
	app := newApp(test)
	if _, err := app.Create(ctx, wire.CreateArgs{Session: "src", ClientID: "parent"}); err != nil {
		test.Fatal(err)
	}
	app.Host().Hooks.OnRestore = func(string) error {
		test.Fatal("new forks must not invoke restore")
		return store.ErrConflict
	}
	app.Host().Hooks.OnCreate = func(string, host.Origin) error { return store.ErrConflict }
	args := wire.ForkArgs{Session: "src", To: "dst", ClientID: "resend"}
	if snapshot, err := app.Fork(ctx, args); !errors.Is(err, store.ErrConflict) || errors.Is(err, host.ErrSessionExists) || snapshot.ID != "" {
		test.Fatalf("fork failure must propagate: %q, %v", snapshot.ID, err)
	}
	if exists, err := app.o.DB.Exists(ctx, "dst"); err != nil || exists {
		test.Fatalf("incomplete fork still exists: %t, %v", exists, err)
	}
	if _, err := app.Create(ctx, wire.CreateArgs{Session: "dst", ClientID: "create"}); !errors.Is(err, store.ErrConflict) || errors.Is(err, host.ErrSessionExists) {
		test.Fatalf("create failure must propagate: %v", err)
	}
	app.Host().Hooks.OnCreate = nil
	if snapshot, err := app.Fork(ctx, args); err != nil || snapshot.ID != "dst" {
		test.Fatalf("fork retry: %q, %v", snapshot.ID, err)
	}
	if _, ok := app.Host().Get("dst"); !ok {
		test.Fatal("destination was not activated")
	}
	_, err := app.Create(ctx, wire.CreateArgs{Session: "dst", ClientID: "parent"})
	wantCode(test, AsError(err), wire.CodeConflict, wire.ConflictExists)
	legacy := derivedID("fork-", "src\x00legacy")
	if _, err := app.Host().Fork(ctx, "src", legacy, -1, "fork"); err != nil {
		test.Fatal(err)
	}
	_, err = app.Fork(ctx, wire.ForkArgs{Session: "src", ClientID: "legacy"})
	wantCode(test, AsError(err), wire.CodeConflict, wire.ConflictExists)
}

func TestForkReplayWaitsForActivation(test *testing.T) {
	ctx := test.Context()
	app := newApp(test)
	if _, err := app.Host().Create(ctx, "src", "", nil); err != nil {
		test.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	defer resume()
	var attempts atomic.Int32
	app.Host().Hooks.OnCreate = func(string, host.Origin) error {
		if attempts.Add(1) == 1 {
			close(entered)
			<-release
		}
		return nil
	}
	args := wire.ForkArgs{Session: "src", ClientID: "repeat"}
	first := make(chan error, 1)
	go func() {
		_, err := app.Fork(ctx, args)
		first <- err
	}()
	select {
	case <-entered:
	case err := <-first:
		test.Fatalf("creation did not reach hook: %v", err)
	}
	limited, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := app.Fork(limited, args); !errors.Is(err, context.DeadlineExceeded) {
		test.Fatalf("incomplete target was treated as complete: %v", err)
	}
	resume()
	if err := <-first; err != nil {
		test.Fatal(err)
	}
	if _, err := app.Fork(ctx, args); err != nil || attempts.Load() != 1 {
		test.Fatalf("completed replay: attempts=%d err=%v", attempts.Load(), err)
	}
}

package appapi

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/store"
)

func syncedConn(t *testing.T, reconnect bool) (*App, *Conn) {
	t.Helper()
	a := newApp(t)
	if _, err := call2(t, a, "session.create", `{"session":"s"}`); err != nil {
		t.Fatal(err)
	}
	sendWait(t, a, "s", "first", "single-turn")
	c := a.NewConn(t.Context(), LocalPrincipal)
	t.Cleanup(c.Close)
	if reconnect {
		c.AddCapabilities(CapReconnectEvent)
	}
	if err := c.Subscribe(t.Context(), wire.SubscribeArgs{Session: "s", SubscriptionID: "gen-1"}); err != nil {
		t.Fatal(err)
	}
	batch := waitKind(t, c, wire.EvSynced)
	synctest.Wait()
	if len(batch) != 1 || len(c.queue) != 0 || len(c.subs) != 1 {
		t.Fatal("expected idle synced subscription")
	}
	return a, c
}

func TestT12ReloadClosure(test *testing.T) {
	synctest.Test(test, func(t *testing.T) {
		a, c := syncedConn(t, true)
		finish := a.BeginRebuild()
		a.o.Bus.Close()
		synctest.Wait()
		finish(true)
		if c.ctx.Err() != nil || len(c.subs) != 0 || len(c.queue) != 0 {
			t.Fatalf("ctx=%v, subs=%d, unexpected events: %v", c.ctx.Err(), len(c.subs), kindsOf(c.queue))
		}
	})
}

func TestT12Disconnect(test *testing.T) {
	for _, action := range []string{"unexpected", "no-capability", "slow", "unsubscribe", "close"} {
		test.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, c := syncedConn(t, action != "no-capability")
				cursor := c.delivered["s"]
				switch action {
				case "no-capability":
					a.BeginRebuild()(true)
				case "slow":
					// 阻塞事件入队，确实填满总线缓冲区，再与换代竞争。
					c.mu.Lock()
					live := c.subs["s"].live
					for range cap(live.C()) + 2 {
						a.o.Bus.Publish(bus.Envelope{Session: "s", Kind: EventTurnStart})
					}
					c.mu.Unlock()
					var slow *bus.ErrSlow
					if !errors.As(live.Err(), &slow) {
						t.Fatal(live.Err())
					}
					a.BeginRebuild()(true)
				case "unsubscribe":
					c.Unsubscribe("s")
				case "close":
					c.Close()
				}
				a.o.Bus.Close()
				synctest.Wait()
				if action == "unsubscribe" || action == "close" {
					if len(c.queue) != 0 {
						t.Fatal(kindsOf(c.queue))
					}
					return
				}
				want := wire.CursorRef{Cursor: cursor, SubscriptionID: "gen-1"}
				if len(c.queue) != 1 || c.queue[0].Kind != wire.EvLagged || c.queue[0].Data != want {
					t.Fatalf("missing lagged %+v: %+v", want, c.queue)
				}
			})
		})
	}
}

type rebuildStore struct {
	store.Store
	started, release chan struct{}
}

func (db *rebuildStore) Load(ctx context.Context, id string, base *int) (*store.Loaded, error) {
	l, err := db.Store.Load(ctx, id, base)
	if db.started != nil {
		close(db.started)
		<-db.release
	}
	return l, err
}

func TestT12PendingReplay(test *testing.T) {
	synctest.Test(test, func(t *testing.T) {
		db := &delayedReplay{started: make(chan struct{}), release: make(chan struct{})}
		a := newAppOpts(t, func(o *Options) { db.Store, o.DB = o.DB, db })
		if _, err := call2(t, a, "session.create", `{"session":"s"}`); err != nil {
			t.Fatal(err)
		}
		c := a.NewConn(t.Context(), LocalPrincipal)
		defer c.Close()
		c.AddCapabilities(CapReconnectEvent)
		result := make(chan error, 1)
		go func() {
			_, err := c.Call(t.Context(), "session.subscribe", []byte(`{"session":"s","subscription_id":"old"}`))
			result <- err
		}()
		<-db.started
		finish := a.BeginRebuild()
		a.o.Bus.Close()
		close(db.release)
		finish(true)
		wantCode(t, AsError(<-result), wire.CodeConflict, "runtime_rebuilding")
		synctest.Wait()
		if len(c.queue)+len(c.subs)+len(c.pending) != 0 {
			t.Fatal("late replay restored a subscription", kindsOf(c.queue))
		}
	})
}

func TestT12InflightRead(test *testing.T) {
	synctest.Test(test, func(t *testing.T) {
		db := &rebuildStore{}
		a := newAppOpts(t, func(o *Options) { db.Store, o.DB = o.DB, db })
		args := []byte(`{"session":"s"}`)
		if _, err := a.Call(t.Context(), "session.create", args); err != nil {
			t.Fatal(err)
		}
		c := a.NewConn(t.Context(), LocalPrincipal)
		defer c.Close()
		c.AddCapabilities(CapReconnectEvent)
		synctest.Wait()
		db.started, db.release = make(chan struct{}), make(chan struct{})
		result := make(chan error, 1)
		go func() {
			out, err := c.Call(t.Context(), "session.get", args)
			if out != nil {
				t.Error("stale snapshot")
			}
			result <- err
		}()
		<-db.started
		finish := a.BeginRebuild()
		close(db.release)
		wantCode(t, AsError(<-result), wire.CodeConflict, "runtime_rebuilding")
		// 新旧连接都不能再次进入 Load（否则重复关闭 started）。
		late := a.NewConn(t.Context(), LocalPrincipal)
		defer late.Close()
		late.AddCapabilities(CapReconnectEvent)
		for _, cmd := range []string{"session.get", "session.entries", "session.subscribe"} {
			_, err := late.Call(t.Context(), cmd, args)
			wantCode(t, AsError(err), wire.CodeConflict, "runtime_rebuilding")
		}
		finish(false)
		_, err := c.Call(t.Context(), "session.get", args)
		wantCode(t, AsError(err), wire.CodeConflict, "runtime_unavailable")
		for _, conn := range []*Conn{c, late} {
			if len(conn.queue) != 1 || conn.queue[0].Kind != wire.EvNotice || conn.queue[0].Data.(wire.Notice).Level != wire.NoticeError {
				t.Fatal(conn.queue)
			}
		}
	})
}

package memstore_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

func TestPendingAndOutboxIsolation(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	header := session.New(&session.Config{}).Snapshot().Header
	if err := database.CreateSession(ctx, store.SessionMeta{ID: "room"}, header, nil); err != nil {
		test.Fatal(err)
	}
	const original = `{"value":1}`
	input := json.RawMessage(original)
	if err := database.IssueCorr(ctx, store.Pending{Corr: "reply", SessionID: "room", Payload: input}); err != nil {
		test.Fatal(err)
	}
	if err := database.Commit(ctx, store.Checkpoint{SessionID: "room", Header: header, Outbox: []store.OutboxItem{{ID: "out", Envelope: input}}}); err != nil {
		test.Fatal(err)
	}
	mutate := func(payload json.RawMessage) {
		test.Helper()
		if string(payload) != original {
			test.Fatalf("载荷被外部改写：%s", payload)
		}
		payload[len(payload)-2] = '2'
	}
	mutate(input)
	rollback := errors.New("rollback")
	for _, outcome := range []error{rollback, nil} {
		err := database.Tx(ctx, func(view store.Store) error {
			pending, err := view.PendingCorr(ctx, "reply")
			if err != nil {
				return err
			}
			mutate(pending.Payload)
			claimed, err := view.ClaimCorr(ctx, "reply", "room", "")
			if err != nil {
				return err
			}
			mutate(claimed.Payload)
			items, err := view.Outbox(ctx, 1)
			if err != nil || len(items) != 1 {
				test.Fatalf("读取发件箱：%+v %v", items, err)
			}
			mutate(items[0].Envelope)
			items, err = view.ClaimOutbox(ctx, "worker", time.Minute, 1)
			if err != nil || len(items) != 1 {
				test.Fatalf("领取发件箱：%+v %v", items, err)
			}
			mutate(items[0].Envelope)
			return outcome
		})
		if !errors.Is(err, outcome) {
			test.Fatal(err)
		}
		pending, err := database.PendingCorr(ctx, "reply")
		if err != nil || pending.Used != (outcome == nil) || string(pending.Payload) != original {
			test.Fatalf("事务 %v，待回复 %+v %v", outcome, pending, err)
		}
		items, err := database.Outbox(ctx, 1)
		if err != nil || len(items) != 1 || (items[0].Attempts == 1) != (outcome == nil) || string(items[0].Envelope) != original {
			test.Fatalf("事务 %v，发件箱 %+v %v", outcome, items, err)
		}
	}
}

func TestInteractionTreeIsolation(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	header := session.New(&session.Config{}).Snapshot().Header
	sessions := []string{"root", "root/child"}
	for _, id := range sessions {
		if err := database.CreateSession(ctx, store.SessionMeta{ID: id}, header, nil); err != nil {
			test.Fatal(err)
		}
	}
	const original = `{"id":"question"}`
	input := store.Pending{Corr: "reply", SessionID: sessions[1], Root: sessions[0], InteractionID: "question", Payload: []byte(original)}
	if err := database.OpenInteraction(ctx, input, 0); err != nil {
		test.Fatal(err)
	}
	input.Payload[0] = 'x'
	var delivered []bus.Envelope
	database.OnCommit(func(event bus.Envelope) { delivered = append(delivered, event) })
	rollback := errors.New("rollback")
	for _, outcome := range []error{rollback, nil} {
		err := database.Tx(ctx, func(view store.Store) error {
			opened, err := view.OpenInteractions(ctx, sessions[0])
			if err != nil || len(opened) != 1 || string(opened[0].Payload) != original {
				test.Fatalf("根会话未读到子交互：%+v %v", opened, err)
			}
			opened[0].Payload[0] = 'x'
			for _, first := range []bool{true, false} {
				resolved, won, err := view.ResolveInteraction(ctx, "question", store.Resolution{Outcome: "answered"})
				if err != nil || won != first || string(resolved.Payload) != original {
					test.Fatalf("结束交互：%+v %v %v", resolved, won, err)
				}
				resolved.Payload[0] = 'x'
			}
			return outcome
		})
		if !errors.Is(err, outcome) {
			test.Fatal(err)
		}
		pending, err := database.Interaction(ctx, "question")
		if err != nil || pending.Used != (outcome == nil) || string(pending.Payload) != original {
			test.Fatalf("事务 %v，交互 %+v %v", outcome, pending, err)
		}
		pending.Payload[0] = 'x'
		want := 0
		if outcome == nil {
			want = 1
		}
		if len(delivered) != len(sessions)*want {
			test.Fatalf("事务 %v，收到 %d 条通知", outcome, len(delivered))
		}
		for _, id := range sessions {
			events, cursor, err := database.Replay(ctx, id, 1)
			if err != nil || len(events) != want || cursor != 1+int64(want) {
				test.Fatalf("事务 %v，%s 回放 %+v 水位 %d %v", outcome, id, events, cursor, err)
			}
		}
	}
}

func TestCollectionIndexesIsolation(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	if err := database.SetCollectionVersion(ctx, "tenant", "owner", "docs", 1); err != nil {
		test.Fatal(err)
	}
	for _, open := range []func(string, store.CollectionSpec) (store.Collection, error){
		func(name string, spec store.CollectionSpec) (store.Collection, error) {
			return database.Open(ctx, "tenant", "owner", name, spec)
		},
		func(name string, spec store.CollectionSpec) (store.Collection, error) {
			return database.BindCollection(ctx, "tenant", "owner", name, spec)
		},
	} {
		spec := store.CollectionSpec{Indexes: []string{"original"}}
		handle, err := open("docs", spec)
		if err != nil {
			test.Fatal(err)
		}
		spec.Indexes[0] = "changed"
		if _, _, err := handle.Query(ctx, "part", "original", "value", store.Page{}); err != nil {
			test.Fatal(err)
		}
	}
	if _, err := database.Open(ctx, "tenant", "owner", "docs", store.CollectionSpec{Indexes: []string{"original"}}); err != nil {
		test.Fatalf("登记的索引不应被外部修改：%v", err)
	}
}

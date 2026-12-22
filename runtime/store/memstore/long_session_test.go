package memstore_test

import (
	"errors"
	"math"
	"strconv"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

func TestIndexedSpanOwnership(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	header := session.New(&session.Config{}).Snapshot().Header
	for _, name := range []string{"owner", "other"} {
		if err := database.CreateSession(ctx, store.SessionMeta{ID: name}, header, nil); err != nil {
			test.Fatal(err)
		}
	}
	commit := func(view store.Store, name, id, status string) error {
		return view.Commit(ctx, store.Checkpoint{SessionID: name, Header: header, Spans: []store.Span{{ID: id, Name: name, Status: status}}})
	}
	if err := commit(database, "owner", "shared", "started"); err != nil {
		test.Fatal(err)
	}
	rollback := errors.New("rollback")
	if err := database.Tx(ctx, func(view store.Store) error {
		if err := commit(view, "owner", "aborted", "started"); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		test.Fatal(err)
	}
	if err := database.Tx(ctx, func(view store.Store) error {
		if err := commit(view, "other", "aborted", "fresh"); err != nil {
			return err
		}
		return commit(view, "other", "shared", "finished")
	}); err != nil {
		test.Fatal(err)
	}
	if spans := database.SpansForTest("owner"); len(spans) != 1 || spans[0].Name != "owner" || spans[0].Status != "finished" {
		test.Fatalf("original owner: %+v", spans)
	}
	if err := database.DeleteSession(ctx, "owner", nil); err != nil {
		test.Fatal(err)
	}
	if err := commit(database, "other", "shared", "reused"); err != nil {
		test.Fatal(err)
	}
	if spans := database.SpansForTest("other"); len(spans) != 2 || spans[0].ID != "aborted" || spans[1].Status != "reused" {
		test.Fatalf("new owner: %+v", spans)
	}
}

func TestInboxOrderAndDedupAfterConsumption(test *testing.T) {
	ctx := test.Context()
	database := memstore.New()
	defer database.Close()
	header := session.New(&session.Config{}).Snapshot().Header
	if err := database.CreateSession(ctx, store.SessionMeta{ID: "room"}, header, nil); err != nil {
		test.Fatal(err)
	}
	admit := func(view store.Store, id string, want bool) {
		test.Helper()
		ok, err := view.Admit(ctx, "room", store.InboxItem{ItemID: id, Kind: store.InboxQueued, Input: id})
		if err != nil || ok != want {
			test.Fatalf("admit %s: %t, %v", id, ok, err)
		}
	}
	for _, id := range []string{"one", "two", "three", "four"} {
		admit(database, id, true)
	}
	consume := store.Checkpoint{SessionID: "room", Header: header, ConsumeInbox: []string{"three", "missing", "one", "one"}}
	rollback := errors.New("rollback")
	if err := database.Tx(ctx, func(view store.Store) error {
		admit(view, "later", true)
		if err := view.Commit(ctx, consume); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		test.Fatal(err)
	}
	if items, err := database.Inbox(ctx, "room"); err != nil || len(items) != 4 || items[0].ItemID != "one" {
		test.Fatalf("rollback: %+v, %v", items, err)
	}
	if err := database.Commit(ctx, consume); err != nil {
		test.Fatal(err)
	}
	admit(database, "one", false)
	admit(database, "two", false)
	admit(database, "missing", true)
	admit(database, "later", true)
	if ok, err := database.Unqueue(ctx, "room", "four"); err != nil || !ok {
		test.Fatalf("unqueue: %t, %v", ok, err)
	}
	admit(database, "four", false)
	items, err := database.Inbox(ctx, "room")
	if err != nil || len(items) != 3 || items[0].ItemID != "two" || items[1].ItemID != "missing" || items[2].ItemID != "later" {
		test.Fatalf("remaining: %+v, %v", items, err)
	}
	items[0].ItemID = "changed"
	if ok, err := database.InInbox(ctx, "room", "two"); err != nil || !ok {
		test.Fatalf("inbox alias: %t, %v", ok, err)
	}
	if err := database.DeleteSession(ctx, "room", nil); err != nil {
		test.Fatal(err)
	}
	admit(database, "one", true)
}

func BenchmarkLongSessionIndex(bench *testing.B) {
	for _, count := range []int{100, 10000} {
		bench.Run(strconv.Itoa(count), func(bench *testing.B) {
			ctx := bench.Context()
			database := memstore.New()
			defer database.Close()
			header := session.New(&session.Config{}).Snapshot().Header
			entries := make([]*session.Entry, count)
			spans := make([]store.Span, count)
			for index := range entries {
				id := strconv.Itoa(index)
				entries[index] = &session.Entry{ID: id, Item: session.Item{Kind: session.KindUser, User: &session.UserItem{Content: session.Content{session.NewTextPart(id)}}}}
				spans[index] = store.Span{ID: id}
			}
			header.LogLen = count
			header.LastEntryID = entries[count-1].ID
			if err := database.CreateSession(ctx, store.SessionMeta{ID: "room"}, header, entries); err != nil {
				bench.Fatal(err)
			}
			update := store.Checkpoint{SessionID: "room", Header: header, ExpectLogLen: count, Spans: spans}
			if err := database.Commit(ctx, update); err != nil {
				bench.Fatal(err)
			}
			update.Spans = spans[count-1:]
			bench.Run("head", func(bench *testing.B) {
				base := math.MaxInt
				for bench.Loop() {
					if loaded, err := database.Load(ctx, "room", &base); err != nil || len(loaded.Snapshot.Entries) != 0 {
						bench.Fatal(err)
					}
				}
			})
			bench.Run("tail", func(bench *testing.B) {
				for bench.Loop() {
					if page, err := database.Entries(ctx, "room", count-8, -1); err != nil || len(page) != 8 || page[7].ID != header.LastEntryID {
						bench.Fatal(err)
					}
				}
			})
			bench.Run("span", func(bench *testing.B) {
				for bench.Loop() {
					if err := database.Commit(ctx, update); err != nil {
						bench.Fatal(err)
					}
				}
			})
		})
	}
}

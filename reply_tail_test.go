package tenon

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/Sevyn17/tenon/runtime/assemble"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

type replyTailStore struct {
	Store
	assemble.DBHandle
	log       []*Entry
	reads     [][2]int
	afterRead func()
}

func (database *replyTailStore) DB() Store { return database }

func (database *replyTailStore) Load(ctx context.Context, id string, base *int) (*store.Loaded, error) {
	size := len(database.log)
	loaded := &store.Loaded{Cursor: int64(size)}
	loaded.Snapshot.Header.LogLen = size
	if size > 0 {
		loaded.Snapshot.Header.LastEntryID = database.log[size-1].ID
	}
	if base != nil {
		loaded.Snapshot.Base = *base
	}
	if loaded.Snapshot.Base < size {
		loaded.Snapshot.Entries, _ = database.Entries(ctx, id, loaded.Snapshot.Base, size)
	}
	return loaded, nil
}

func (database *replyTailStore) Entries(_ context.Context, _ string, from, to int) ([]*Entry, error) {
	database.reads = append(database.reads, [2]int{from, to})
	entries := slices.Clone(database.log[min(from, len(database.log)):min(to, len(database.log))])
	if database.afterRead != nil {
		database.afterRead()
		database.afterRead = nil
	}
	return entries, nil
}

func replyTurn(turn uint32) []*Entry {
	name := strconv.Itoa(int(turn))
	return []*Entry{
		{ID: "user-" + name, Turn: turn, Meta: Meta{session.MetaClientIDs: []any{name}},
			Item: session.Item{Kind: session.KindUser, User: &session.UserItem{}}},
		{ID: "answer-" + name, Turn: turn,
			Item: session.Item{Kind: session.KindAssistant, Assistant: &session.AssistantItem{Content: session.Content{session.NewTextPart("answer " + name)}}}},
	}
}

func replyLog(turns int) []*Entry {
	var entries []*Entry
	for turn := 1; turn <= turns; turn++ {
		entries = append(entries, replyTurn(uint32(turn))...)
	}
	return entries
}

func TestReplyTailReadsOnlyRecentEntries(test *testing.T) {
	database := &replyTailStore{log: replyLog(1000)}
	answer, err := lastAssistant(test.Context(), database, "conversation", "1000")
	if err != nil || answer != "answer 1000" || !slices.Equal(database.reads, [][2]int{{1992, 2000}}) {
		test.Fatalf("answer=%q err=%v ranges=%v", answer, err, database.reads)
	}
}

func TestReplyTailAcrossPages(test *testing.T) {
	for _, scenario := range []string{"final", "empty", "tool only", "rewind", "short page", "append", "later turn"} {
		test.Run(scenario, func(test *testing.T) {
			database := &replyTailStore{log: replyLog(100)}
			for index := range 140 {
				database.log = append(database.log, &Entry{ID: "status-" + strconv.Itoa(index), Turn: 100, Item: session.Item{Kind: session.KindStatus}})
			}
			final := replyTurn(100)[1]
			final.ID = "final"
			final.Item.Assistant.Content = session.Content{session.NewTextPart("final"), session.NewTextPart(" answer")}
			database.log = append(database.log, final)
			want := "final answer"
			switch scenario {
			case "empty":
				final.Item.Assistant.Content = nil
				want = ""
			case "tool only":
				final.Item.Assistant = &session.AssistantItem{ToolCalls: []session.ToolCall{{ID: "tool", Name: "echo"}}}
				database.log = append(database.log, &Entry{ID: "result", Turn: 100, Item: session.Item{Kind: session.KindToolResult, ToolResult: &session.ToolResultItem{CallID: "tool"}}})
				want = ""
			case "rewind":
				database.afterRead = func() {
					replayed := replyTurn(100)
					replayed[0].ID = "replayed-user"
					replayed[1].ID = "replayed-answer"
					database.log[198] = replayed[0]
					database.log[len(database.log)-1] = replayed[1]
				}
			case "short page":
				database.afterRead = func() { database.log = database.log[:202] }
			case "append":
				database.afterRead = func() { database.log = append(database.log, replyTurn(101)...) }
			case "later turn":
				database.log = append(database.log, replyTurn(101)...)
			}
			answer, err := lastAssistant(test.Context(), database, "conversation", "100")
			if scenario == "rewind" || scenario == "short page" {
				if !errors.Is(err, ErrConflict) || answer != "" {
					test.Fatalf("mixed log generations: answer=%q err=%v", answer, err)
				}
				return
			}
			if err != nil || answer != want {
				test.Fatalf("answer=%q err=%v", answer, err)
			}
			if scenario == "final" && !slices.Equal(database.reads, [][2]int{{333, 341}, {205, 333}, {77, 205}, {340, 341}}) {
				test.Fatalf("unexpected page ranges: %v", database.reads)
			}
		})
	}
}

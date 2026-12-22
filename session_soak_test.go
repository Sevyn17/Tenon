package tenon_test

import (
	"context"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/std"
	"github.com/Sevyn17/tenon/tenontest"
)

func TestLongSessionSoak(test *testing.T) {
	value := os.Getenv("TENON_SOAK_TURNS")
	if value == "" {
		test.Skip("set TENON_SOAK_TURNS to run the offline session soak")
	}
	turns, err := strconv.Atoi(value)
	if err != nil || turns < 1 || turns > 10000 {
		test.Fatal("TENON_SOAK_TURNS must be between 1 and 10000")
	}
	steps := make([]tenontest.Step, turns*2)
	for index := range steps {
		steps[index] = tenontest.Reply("ack")
	}
	database := memstore.New()
	options := []tenon.Option{std.Minimal(), tenon.WithStore(database), tenon.WithWorkdir(test.TempDir()), tenontest.Model(steps...)}
	frequent := os.Getenv("TENON_SOAK_COMPACT") == "1"
	if frequent {
		options = append(options, tenon.WithConfig("compact-basic", map[string]any{"headroom": 90000, "keep_ratio": 0.001}))
	}
	app, err := tenon.New(options...)
	if err != nil {
		test.Fatal(err)
	}
	ctx := test.Context()
	if err := app.Start(ctx); err != nil {
		test.Fatal(err)
	}
	defer func() {
		if err := app.Close(context.Background()); err != nil {
			test.Error(err)
		}
	}()
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	var memory runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&memory)
	allocated := memory.TotalAlloc
	started := time.Now()
	var latency []time.Duration
	for turn := 1; turn <= turns; turn++ {
		before := time.Now()
		reply, err := conversation.Send(ctx, strconv.Itoa(turn))
		if err != nil || reply.Text != "ack" || reply.SessionID != conversation.ID() {
			test.Fatalf("turn %d: reply=%+v error=%v", turn, reply, err)
		}
		latency = append(latency, time.Since(before))
		if turn != 100 && turn%1000 != 0 && turn != turns {
			continue
		}
		slices.Sort(latency)
		runtime.GC()
		runtime.ReadMemStats(&memory)
		test.Logf("turns=%d elapsed=%s batch=%d p50=%s p95=%s alloc/turn=%d heap=%d goroutines=%d", turn, time.Since(started), len(latency), latency[(len(latency)-1)/2], latency[(95*len(latency)-1)/100], (memory.TotalAlloc-allocated)/uint64(len(latency)), memory.HeapAlloc, runtime.NumGoroutine())
		allocated = memory.TotalAlloc
		latency = latency[:0]
	}
	users, answers, compactions := 0, 0, 0
	for offset := 0; ; offset += 128 {
		entries, err := database.Entries(ctx, conversation.ID(), offset, offset+128)
		if err != nil {
			test.Fatal(err)
		}
		for _, entry := range entries {
			switch {
			case entry.Item.User != nil:
				users++
				if content := entry.Item.User.Content; users != answers+1 || len(content) != 1 || !strings.HasSuffix(content[0].Text, ">"+strconv.Itoa(users)+"</msg>") {
					test.Fatalf("unexpected user entry %d: %+v", users, content)
				}
			case entry.Item.Assistant != nil:
				answers++
				if content := entry.Item.Assistant.Content; users != answers || len(content) != 1 || content[0].Text != "ack" {
					test.Fatalf("unexpected answer %d: %+v", answers, entry)
				}
			case entry.Item.Compaction != nil:
				compactions++
			}
		}
		if len(entries) < 128 {
			break
		}
	}
	test.Logf("users=%d answers=%d compactions=%d", users, answers, compactions)
	if frequent && turns >= 1000 && compactions == 0 {
		test.Fatal("expected at least one compaction")
	}
	if users != turns || answers != turns {
		test.Fatalf("expected %d complete turns", turns)
	}
}

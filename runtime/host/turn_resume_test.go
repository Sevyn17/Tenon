package host

// 04 4.3「Turn 不跨挂起」：一轮挂起后恢复时，Turn 链重新跑一次且 Resumed=true。

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/component"
)

func TestRejectedRecoveryAllowsIdleWrites(test *testing.T) {
	fixture := newRig(test, nil, &fakeModel{})
	defer fixture.h.Close()
	original, config, err := fixture.h.New("waiting", "")
	if err != nil {
		test.Fatal(err)
	}
	if _, err := original.Open(test.Context(), config); err != nil {
		test.Fatal(err)
	}
	if _, err := original.Core.Input(text("previous"), nil); err != nil {
		test.Fatal(err)
	}
	if err := original.Commit(test.Context()); err != nil {
		test.Fatal(err)
	}
	rejected := errors.New("recovery rejected")
	fixture.h.TurnChain = func(kernel func(context.Context, component.TurnReq) (component.TurnResp, error)) func(context.Context, component.TurnReq) (component.TurnResp, error) {
		return func(ctx context.Context, request component.TurnReq) (component.TurnResp, error) {
			if request.Resumed {
				return component.TurnResp{}, rejected
			}
			return kernel(ctx, request)
		}
	}
	handle := mustOpen(test, fixture.h, "waiting")
	if err := handle.Wait(); !errors.Is(err, rejected) {
		test.Fatalf("expected recovery rejection, got %v", err)
	}
	if err := handle.Do(Command{Kind: SetExt, Key: "theme", Value: "new"}); err != nil {
		test.Fatalf("idle write after rejected recovery: %v", err)
	}
	if err := sendWait(test, handle, "next"); err != nil {
		test.Fatal(err)
	}
}

// 崩溃恢复：换宿主打开同一会话，未完成回合的 Turn 链重跑且 Resumed=true。
func TestTurnMWRerunOnResume(t *testing.T) {
	r := newRig(t, nil, &fakeModel{})
	var mu sync.Mutex
	var reqs []component.TurnReq
	r.h.TurnChain = func(kernel func(context.Context, component.TurnReq) (component.TurnResp, error)) func(context.Context, component.TurnReq) (component.TurnResp, error) {
		return func(ctx context.Context, req component.TurnReq) (component.TurnResp, error) {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			return kernel(ctx, req)
		}
	}
	hd, err := r.h.Open(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	// 发一条要调工具的消息，让它停在「等确认」（= 未完成回合）。
	_ = hd.Do(Command{Kind: Send, Text: "用 tool"})
	callID := waitConfirm(t, r.db, "s1")

	mu.Lock()
	before := len(reqs)
	mu.Unlock()
	if before == 0 {
		t.Fatal("第一轮应跑过链")
	}

	// 模拟进程被杀：换一个宿主打开同一份存储。文件级关库重开由存储实现方验证。
	r2 := newRig(t, r.db, &fakeModel{})
	r2.h.TurnChain = func(kernel func(context.Context, component.TurnReq) (component.TurnResp, error)) func(context.Context, component.TurnReq) (component.TurnResp, error) {
		return func(ctx context.Context, req component.TurnReq) (component.TurnResp, error) {
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			return kernel(ctx, req)
		}
	}
	hd2, err := r2.h.Open(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if id2 := waitConfirm(t, r2.db, "s1"); id2 != callID {
		t.Fatalf("恢复后应仍在等同一调用：%s vs %s", id2, callID)
	}
	// 恢复是异步的（actor 在后台跑）：等链被重跑，不要立刻读。
	// 4.3 硬约束：恢复时 Turn 链重跑一次，且 Resumed=true。
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		after := len(reqs)
		mu.Unlock()
		if after > before {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("恢复时链应重跑：before=%d after=%d", before, after)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, req := range reqs[before:] {
		if req.Resumed {
			found = true
		}
	}
	if !found {
		t.Fatalf("恢复那一轮 Resumed 应为 true：%+v", reqs[before:])
	}
	_ = hd2
}

package host

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

// 空闲事件发出时会话已按空闲受理命令（docs/89 §12.3 第 4 条，appapi TestSetWorkdir 偶发）：
// 回合结束的检查点一提交就发 run_state = idle 持久事件，原先 inTurn 要等 turn 的 defer 才清，
// 客户端收到空闲事件后立即 set_workdir / rewind / compact / delete 会被 not_idle 拒绝。
//
// 存储的提交回调在 actor 协程里、提交之后同步调用，正好落在「事件已发、turn 还没返回」的窗口里，
// 在这里读 InTurn / TurnEnding 不依赖调度，去掉修复（OnTurnDone 置 ending）必红。
// 再在窗口里投 SetWorkdir：命令排在队列里，回合收尾完由 actor 执行，返回 nil、目录已改。
func TestIdleEventMeansNotInTurn(t *testing.T) {
	db := memstore.New()
	r := newT2Rig(t, db, &scriptedModel{}, 0, nil)
	hd := mustOpen(t, r.h, "s1")

	var mu sync.Mutex
	var seen []bool
	done := make(chan error, 1)
	fired := false
	db.OnCommit(func(e bus.Envelope) {
		if e.Kind != store.EventRunState {
			return
		}
		var d struct {
			RunState string `json:"run_state"`
		}
		raw, _ := e.Data.(json.RawMessage)
		_ = json.Unmarshal(raw, &d)
		if d.RunState != "idle" {
			return
		}
		mu.Lock()
		seen = append(seen, hd.InTurn() && !hd.TurnEnding()) // 需空闲命令的「忙」判断（appapi idleHandle）
		first := !fired
		fired = true
		mu.Unlock()
		if first {
			// 不能在 actor 协程里同步等它（会自锁）：另起协程投递，看它在回合收尾后被执行。
			go func() { done <- hd.Do(Command{Kind: SetWorkdir, Text: "/after-idle"}) }()
		}
	})
	t.Cleanup(func() { db.OnCommit(nil) })

	if err := hd.Do(Command{Kind: Send, Text: "一"}); err != nil {
		t.Fatal(err)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("空闲事件之后投的 set_workdir 应成功：%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("没收到 run_state = idle 事件")
	}
	for i, in := range seen {
		if in {
			t.Fatalf("第 %d 个 run_state = idle 事件发出时会话仍按回合中算（InTurn && !TurnEnding）：%v", i+1, seen)
		}
	}
	if wd, err := r.h.SessionWorkdir(context.Background(), "s1"); err != nil || wd != "/after-idle" {
		t.Fatalf("工作目录应已改：%q %v", wd, err)
	}
}

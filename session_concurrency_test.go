package tenon_test

// 门面并发（v0.7.2）：Session.ID() 不再与回合共用锁——回合进行中 ID() / History() / Cancel() 都要及时返回，
// Cancel 在回合中要真的取消这一轮。
//
// 两个用例都用「gate 工具」把回合卡住：工具进入后先报信，再等测试放行才返回；放行只发生在被测调用
// （ID / History / Cancel）返回之后。旧实现下 ID() 拿 s.mu、turn() 整轮持同一把锁，被测调用永远等不到回合
// 结束，只能等满上限后失败——失败是确定的，不靠墙钟碰运气。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/appapi/wire"
	"github.com/Sevyn17/tenon/tenontest"
)

const (
	// gateEntered 回合进入 gate 工具的等待上限：只用来区分卡死与慢，不是对回合耗时的断言。
	gateEntered = 2 * time.Minute
	// gateUnblocked 被测调用（ID / History / Cancel）必须在这个上限内返回（回合还卡在 gate 里）。
	gateUnblocked = 30 * time.Second
	// gateTurnOver 放行之后回合收尾的等待上限。
	gateTurnOver = 2 * time.Minute
)

// 回合进行中 ID() 必须立即返回；History 经 ID() 取 id，同样不能阻塞。
func TestSessionIDReturnsDuringTurn(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	gate := tenon.Func("turn_gate", "把回合卡住直到测试放行", func(ctx context.Context, _ struct{}) (any, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return "ok", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	app := tenontest.New(t, tenon.WithTools(gate),
		tenontest.Model(tenontest.Reply("查一下").CallTool("turn_gate", `{}`), tenontest.Reply("完")))
	ctx := context.Background()
	s, err := app.NewSession(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := s.ID()
	turnDone := make(chan error, 1)
	go func() { _, err := s.Send(ctx, "开始"); turnDone <- err }()
	reaped := false
	open := func() { releaseOnce.Do(func() { close(release) }) }
	finish := func() error { // 放行后等回合收尾
		reaped = true
		select {
		case err := <-turnDone:
			return err
		case <-time.After(gateTurnOver):
			t.Errorf("放行后回合没有收尾（疑似卡死）")
			return nil
		}
	}
	defer func() { // 任何出口都先放行并等回合收尾，不把还在跑的协程留给 t.Cleanup
		open()
		if !reaped {
			finish()
		}
	}()
	select {
	case <-entered:
	case <-time.After(gateEntered):
		t.Fatalf("回合没有进入 gate 工具")
	}

	// 回合进行中：ID() 必须立即返回。gate 等它返回后才放行，旧实现下只能等满上限。
	idCh := make(chan string, 1)
	go func() { idCh <- s.ID() }()
	select {
	case got := <-idCh:
		if got != want {
			t.Fatalf("ID() = %q，应为 %q", got, want)
		}
	case <-time.After(gateUnblocked):
		t.Fatalf("回合进行中 ID() 应立即返回，%v 内没有返回", gateUnblocked)
	}

	// History 也经 ID() 取 id：回合中同样不能阻塞。
	histCh := make(chan error, 1)
	go func() { _, err := s.History(ctx); histCh <- err }()
	select {
	case err := <-histCh:
		if err != nil {
			t.Fatalf("回合中 History: %v", err)
		}
	case <-time.After(gateUnblocked):
		t.Fatalf("回合进行中 History() 应及时返回，%v 内没有返回", gateUnblocked)
	}

	open()
	if err := finish(); err != nil {
		t.Fatalf("放行后回合应正常结束: %v", err)
	}
}

// 回合进行中 Cancel() 必须及时返回，并且这一轮真的被取消（工具的 ctx 被取消、回合以 cancelled 结束）。
// 旧实现下 Cancel 阻塞到回合结束、然后什么也不做。
func TestSessionCancelDuringTurn(t *testing.T) {
	entered, cancelSeen, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enteredOnce, seenOnce, releaseOnce sync.Once
	gate := tenon.Func("turn_gate", "把回合卡住直到测试放行", func(ctx context.Context, _ struct{}) (any, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-ctx.Done(): // 工具的 ctx 被取消：这一轮真的被取消
			seenOnce.Do(func() { close(cancelSeen) })
		case <-release:
			return "ok", nil
		}
		<-release // 取消之后仍卡住回合：Cancel 返回时回合一定还在进行
		return nil, ctx.Err()
	})
	app := tenontest.New(t, tenon.WithTools(gate),
		tenontest.Model(tenontest.Reply("查一下").CallTool("turn_gate", `{}`), tenontest.Reply("不该走到这一步")))
	ctx := context.Background()
	s, err := app.NewSession(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	sub := app.API().Subscribe(ctx, s.ID(), wire.EvTurnEnded)
	defer sub.Close()
	endKind := func() string { // 本轮 turn.ended 的结束原因
		t.Helper()
		select {
		case ev, ok := <-sub.C():
			if !ok {
				t.Fatalf("事件订阅已断开：%v", sub.Err())
			}
			end, _ := ev.Data.(wire.TurnEnded)
			return end.Kind
		case <-time.After(gateTurnOver):
			t.Fatalf("回合结束后没有收到 turn.ended")
			return ""
		}
	}
	turnDone := make(chan error, 1)
	go func() { _, err := s.Send(ctx, "开始"); turnDone <- err }()
	reaped := false
	open := func() { releaseOnce.Do(func() { close(release) }) }
	finish := func() { // 放行后等回合收尾
		reaped = true
		select {
		case <-turnDone:
		case <-time.After(gateTurnOver):
			t.Errorf("放行后回合没有收尾（疑似卡死）")
		}
	}
	defer func() { // 任何出口都先放行并等回合收尾，不把还在跑的协程留给 t.Cleanup
		open()
		if !reaped {
			finish()
		}
	}()
	select {
	case <-entered:
	case <-time.After(gateEntered):
		t.Fatalf("回合没有进入 gate 工具")
	}

	// 回合进行中：Cancel() 必须及时返回。gate 等它返回后才放行，旧实现下只能等满上限。
	cancelDone := make(chan error, 1)
	go func() { cancelDone <- s.Cancel(ctx) }()
	select {
	case err := <-cancelDone:
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
	case <-time.After(gateUnblocked):
		open()
		finish()
		t.Fatalf("回合进行中 Cancel() 应及时返回，%v 内没有返回（阻塞到回合结束；回合以 %s 结束）", gateUnblocked, endKind())
	}
	// Cancel 返回时回合仍在进行（gate 还没放行）。
	select {
	case <-turnDone:
		t.Fatal("Cancel 返回时回合已经结束：没有取消到进行中的这一轮")
	default:
	}
	// 这一轮真的被取消：工具的 ctx 被取消。
	select {
	case <-cancelSeen:
	case <-time.After(gateUnblocked):
		t.Fatalf("Cancel 之后工具的 ctx 应被取消，%v 内没有取消", gateUnblocked)
	}

	open()
	finish()
	if kind := endKind(); kind != "cancelled" {
		t.Fatalf("这一轮应以 cancelled 结束，实际是 %s", kind)
	}
}

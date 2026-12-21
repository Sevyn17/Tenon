package tenon_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/tenontest"
)

func TestReplyBelongsToCurrentInput(test *testing.T) {
	ctx := test.Context()
	var calls []string
	app := tenontest.New(test, tenon.WithTools(orderTool(&calls)), tenontest.Model(
		tenontest.Reply("first answer"), tenontest.Reply(""),
		tenontest.Reply("intermediate").CallTool("order_query", `{"id":"A2"}`), tenontest.Reply("")))
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	first, err := conversation.Send(ctx, "first")
	if err != nil || first.Text != "first answer" {
		test.Fatalf("第一轮：%+v %v", first, err)
	}
	for _, input := range []string{"empty", "tool"} {
		reply, err := conversation.Send(ctx, input)
		if err != nil || reply.Text != "" {
			test.Fatalf("%s：不得返回历史或中间文本：%+v %v", input, reply, err)
		}
	}
	if len(calls) != 1 {
		test.Fatalf("工具执行次数：%d", len(calls))
	}
	if reply, err := conversation.Send(ctx, "no more scripted replies"); err == nil || reply != nil {
		test.Fatalf("失败回合应只返回错误：%+v %v", reply, err)
	}
}

func TestSessionAliasesQueueAndCancelIndependently(test *testing.T) {
	ctx := test.Context()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	gate := tenon.Func("reply_gate", "wait", func(ctx context.Context, _ struct{}) (any, error) {
		close(entered)
		select {
		case <-release:
			return "ok", nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	app := tenontest.New(test, tenon.WithTools(gate), tenontest.Model(
		tenontest.Reply("").CallTool("reply_gate", `{}`), tenontest.Reply("first"), tenontest.Reply("second")))
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	type result struct {
		reply *tenon.Reply
		err   error
	}
	send := func(ctx context.Context, handle *tenon.Session, text string) <-chan result {
		done := make(chan result, 1)
		go func() {
			reply, err := handle.Send(ctx, text)
			done <- result{reply, err}
		}()
		return done
	}
	first := send(ctx, conversation, "one")
	select {
	case <-entered:
	case <-time.After(gateEntered):
		test.Fatal("第一轮没有进入工具")
	}
	alias, err := app.Session(ctx, conversation.ID())
	if err != nil {
		test.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	canceled := send(limited, alias, "discard")
	select {
	case got := <-canceled:
		if !errors.Is(got.err, context.DeadlineExceeded) || got.reply != nil {
			test.Fatalf("排队取消：%+v", got)
		}
	case <-time.After(gateUnblocked):
		test.Fatal("排队取消被上一轮阻塞")
	}
	second := send(ctx, alias, "two")
	unblock()
	for channel, want := range map[<-chan result]string{first: "first", second: "second"} {
		got := <-channel
		if got.err != nil || got.reply.Text != want {
			test.Fatalf("期望 %s，实际 %+v %v", want, got.reply, got.err)
		}
	}
	entries, err := conversation.History(ctx)
	if err != nil {
		test.Fatal(err)
	}
	users := 0
	for _, entry := range entries {
		if entry.Item.User != nil {
			users++
		}
	}
	if users != 2 {
		test.Fatalf("已取消的排队输入不应入库：%d", users)
	}
}

func TestSendContextCancelledBeforeTurn(test *testing.T) {
	ctx := test.Context()
	entered, release := make(chan struct{}), make(chan struct{})
	var block, unblock sync.Once
	resume := func() { unblock.Do(func() { close(release) }) }
	defer resume()
	app := tenontest.New(test, tenontest.Model(tenontest.Reply("only reply")))
	runtime := app.Internals().Host
	runtime.Queue = 1
	runtime.Hooks.BeforeTurn = func(_ string, content session.Content, _ bool) (session.Content, host.Decision, error) {
		block.Do(func() {
			close(entered)
			<-release
		})
		return content, host.Allow, nil
	}
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	full := make(chan error, 1)
	deliver := runtime.DeliverChain
	if deliver == nil {
		deliver = runtime.DeliverKernel()
	}
	var fill sync.Once
	runtime.DeliverChain = func(ctx context.Context, req component.DeliverReq) (component.DeliverResp, error) {
		response, err := deliver(ctx, req)
		if err == nil {
			fill.Do(func() {
				select {
				case <-entered:
				case <-ctx.Done():
					return
				}
				handle, _ := runtime.Get(conversation.ID())
				command := host.Command{Kind: host.SetExt, Key: "filled", Value: true}
				_ = handle.Post(command)
				full <- handle.Post(command)
			})
		}
		return response, err
	}
	limited, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := conversation.Send(limited, "discard")
		finished <- err
	}()
	select {
	case err := <-full:
		if !errors.Is(err, host.ErrBusy) {
			test.Fatalf("普通命令应受队列长度限制：%v", err)
		}
	case err := <-finished:
		test.Fatalf("守卫运行前已返回：%v", err)
	case <-time.After(gateEntered):
		test.Fatal("未进入守卫")
	}
	select {
	case err := <-finished:
		test.Fatalf("队满时不应提前结束等待：%v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			test.Fatalf("取消结果：%v", err)
		}
	case <-time.After(gateUnblocked):
		test.Fatal("取消被守卫阻塞")
	}
	resume()
	handle, ok := runtime.Get(conversation.ID())
	if !ok {
		test.Fatal("会话不应退出")
	}
	if err := handle.Wait(); err != nil {
		test.Fatal(err)
	}
	if entries, err := conversation.History(ctx); err != nil || len(entries) != 0 {
		test.Fatalf("开轮前已取消，不应写入历史：%v %v", entries, err)
	}
	if reply, err := conversation.Send(ctx, "keep"); err != nil || reply.Text != "only reply" {
		test.Fatalf("只应为下一次输入调用模型：%+v %v", reply, err)
	}
}

func TestExplicitCancelBeforeTurn(test *testing.T) {
	ctx := test.Context()
	entered, blocked := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := sync.OnceFunc(func() { close(blocked) })
	defer unblock()
	app := tenontest.New(test, tenontest.Model(tenontest.Reply("next")))
	app.Internals().Host.Hooks.BeforeTurn = func(_ string, content session.Content, _ bool) (session.Content, host.Decision, error) {
		once.Do(func() {
			close(entered)
			<-blocked
		})
		return content, host.Allow, nil
	}
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	finished := make(chan tenon.Event, 1)
	go func() {
		var last tenon.Event
		for event := range conversation.Stream(ctx, "discard") {
			last = event
		}
		finished <- last
	}()
	select {
	case <-entered:
	case <-time.After(gateEntered):
		test.Fatal("未进入守卫")
	}
	if err := conversation.Cancel(ctx); err != nil {
		test.Fatal(err)
	}
	unblock()
	select {
	case event := <-finished:
		if event.Kind != tenon.EventError || !errors.Is(event.Err, context.Canceled) || event.Reply != nil {
			test.Fatalf("启动前显式取消：%+v", event)
		}
	case <-time.After(gateUnblocked):
		test.Fatal("取消后流未结束")
	}
	if entries, err := conversation.History(ctx); err != nil || len(entries) != 0 {
		test.Fatalf("尚未启动的回合不应留下历史：%v %v", entries, err)
	}
	if reply, err := conversation.Send(ctx, "keep"); err != nil || reply.Text != "next" {
		test.Fatalf("取消只应影响当前输入：%+v %v", reply, err)
	}
}

func TestBeforeTurnDenialBelongsToInput(test *testing.T) {
	ctx := test.Context()
	app := tenontest.New(test, tenontest.Model(tenontest.Reply("accepted")))
	guardErr := errors.New("policy unavailable")
	var requests atomic.Int32
	app.Internals().Host.Hooks.BeforeTurn = func(_ string, content session.Content, _ bool) (session.Content, host.Decision, error) {
		switch requests.Add(1) {
		case 1:
			return content, host.Deny, nil
		case 2:
			return content, host.Allow, guardErr
		case 3:
			return content, host.RecordOnly, nil
		default:
			return content, host.Allow, nil
		}
	}
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	if reply, err := conversation.Send(ctx, "denied"); reply != nil || !errors.Is(err, tenon.ErrDenied) {
		test.Fatalf("被拒绝的输入不能当作空答：%+v %v", reply, err)
	}
	var last tenon.Event
	for event := range conversation.Stream(ctx, "guard failure") {
		last = event
	}
	if last.Kind != tenon.EventError || !errors.Is(last.Err, tenon.ErrDenied) || !errors.Is(last.Err, guardErr) {
		test.Fatalf("守卫故障应保留拒绝和原始原因：%+v", last)
	}
	if reply, err := conversation.Send(ctx, "record"); err != nil || reply.Text != "" {
		test.Fatalf("只记录不是拒绝：%+v %v", reply, err)
	}
	if entries, err := conversation.History(ctx); err != nil || len(entries) != 1 || entries[0].Item.User == nil {
		test.Fatalf("只应有记录的输入：%v %v", entries, err)
	}
	if reply, err := conversation.Send(ctx, "keep"); err != nil || reply.Text != "accepted" {
		test.Fatalf("拒绝不影响下一轮：%+v %v", reply, err)
	}
}

func TestStreamCancelKeepsOwnOutcome(test *testing.T) {
	ctx := test.Context()
	entered := make(chan struct{})
	gate := tenon.Func("wait_cancel", "wait", func(ctx context.Context, _ struct{}) (any, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	app := tenontest.New(test, tenon.WithTools(gate), tenontest.Model(
		tenontest.Reply("intermediate").CallTool("wait_cancel", `{}`), tenontest.Reply("followup")))
	runtime := app.Internals().Host
	next := make(chan error, 1)
	runtime.Hooks.AfterTurn = func(id string, end session.EndReason) {
		if end.Kind == session.EndCancelled {
			handle, _ := runtime.Get(id)
			next <- handle.Do(host.Command{Kind: host.Send, Text: "another", Queue: true})
		}
	}
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	finished := make(chan tenon.Event, 1)
	go func() {
		var last tenon.Event
		for event := range conversation.Stream(ctx, "start") {
			last = event
		}
		finished <- last
	}()
	select {
	case <-entered:
	case event := <-finished:
		test.Fatalf("工具开始前流已结束：%+v", event)
	case <-time.After(gateEntered):
		test.Fatal("没有进入工具")
	}
	if err := conversation.Cancel(ctx); err != nil {
		test.Fatal(err)
	}
	select {
	case err := <-next:
		if err != nil {
			test.Fatal(err)
		}
	case <-time.After(gateUnblocked):
		test.Fatal("没有正常取消并排队后续输入")
	}
	select {
	case event := <-finished:
		if event.Kind != tenon.EventError || !errors.Is(event.Err, context.Canceled) || event.Reply != nil {
			test.Fatalf("中间稿和后续成功都不应覆盖取消：%+v", event)
		}
	case <-time.After(gateUnblocked):
		test.Fatal("取消后流未结束")
	}
	handle, _ := runtime.Get(conversation.ID())
	if err := handle.Wait(); err != nil {
		test.Fatal(err)
	}
	entries, err := conversation.History(ctx)
	if err != nil || len(entries) == 0 {
		test.Fatalf("读取后续回合：%v %v", entries, err)
	}
	last := entries[len(entries)-1].Item.Assistant
	if last == nil || len(last.Content) == 0 || last.Content[0].Text != "followup" {
		test.Fatalf("后续回合未正常完成：%+v", last)
	}
}

type shutdownStore struct {
	store.Store
	entered  chan struct{}
	resume   chan struct{}
	closed   atomic.Int32
	released atomic.Bool
}

func (database *shutdownStore) ReleaseLease(ctx context.Context, id, holder string, epoch int64) error {
	close(database.entered)
	<-database.resume
	err := database.Store.ReleaseLease(ctx, id, holder, epoch)
	database.released.Store(true)
	return err
}

func (database *shutdownStore) Close() error {
	database.closed.Add(1)
	if !database.released.Load() {
		return errors.New("store closed before release")
	}
	return database.Store.Close()
}

func TestAppCloseTimeoutAndRetryWaitForLease(test *testing.T) {
	ctx := test.Context()
	database := &shutdownStore{Store: memstore.New(), entered: make(chan struct{}), resume: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(database.resume) }) }
	defer unblock()
	app := tenontest.NewOn(test, database)
	runtime := app.Internals().Host
	handle, err := runtime.Open(ctx, "idle")
	if err != nil {
		test.Fatal(err)
	}
	if err := handle.Wait(); err != nil {
		test.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if err := app.Close(limited); !errors.Is(err, context.DeadlineExceeded) {
		test.Fatalf("第一次关闭应超时：%v", err)
	}
	select {
	case <-database.entered:
	case <-time.After(gateUnblocked):
		test.Fatal("没有尝试释放租约")
	}
	if database.closed.Load() != 0 {
		test.Fatal("租约未释放就关了存储")
	}
	if _, err := app.History(ctx, "idle"); !errors.Is(err, tenon.ErrNotStarted) {
		test.Fatalf("关闭中仍接受读取：%v", err)
	}
	if _, err := runtime.Open(ctx, "new"); !errors.Is(err, host.ErrClosed) {
		test.Fatalf("关闭中仍接受新会话：%v", err)
	}
	unblock()
	for range 2 {
		if err := app.Close(ctx); err != nil {
			test.Fatal(err)
		}
	}
	select {
	case <-handle.Done():
	default:
		test.Fatal("关闭返回时空闲会话尚未退出")
	}
	if _, ok := runtime.Get("idle"); ok || database.closed.Load() != 1 {
		test.Fatalf("会话残留 %v，存储关闭次数 %d", ok, database.closed.Load())
	}
}

func TestAppCloseInterruptsActiveStream(test *testing.T) {
	ctx := test.Context()
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	gate := tenon.Func("stream_gate", "wait", func(ctx context.Context, _ struct{}) (any, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	})
	app := tenontest.New(test, tenon.WithTools(gate), tenontest.Model(tenontest.Reply("running").CallTool("stream_gate", `{}`)))
	conversation, err := app.NewSession(ctx, "", nil)
	if err != nil {
		test.Fatal(err)
	}
	finished := make(chan tenon.EventKind, 1)
	go func() {
		var last tenon.EventKind
		for event := range conversation.Stream(ctx, "start") {
			last = event.Kind
		}
		finished <- last
	}()
	select {
	case <-entered:
	case last := <-finished:
		test.Fatalf("工具执行前流已结束：%s", last)
	case <-time.After(gateEntered):
		test.Fatal("没有进入工具")
	}
	limited, cancel := context.WithTimeout(ctx, gateUnblocked)
	defer cancel()
	if err := app.Close(limited); err != nil {
		test.Fatal(err)
	}
	select {
	case <-cancelled:
	default:
		test.Fatal("关闭返回前应取消正在执行的工具")
	}
	select {
	case last := <-finished:
		if last != tenon.EventError {
			test.Fatalf("中断的流错误地报告成功：%s", last)
		}
	case <-limited.Done():
		test.Fatal("关闭后流式响应未结束")
	}
}

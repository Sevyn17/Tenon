package host

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/bus"
	"github.com/Sevyn17/tenon/runtime/component"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

type pausedExistsStore struct {
	store.Store
	paused  atomic.Bool
	entered chan struct{}
	resume  chan struct{}
}

func (database *pausedExistsStore) Exists(ctx context.Context, id string) (bool, error) {
	found, err := database.Store.Exists(ctx, id)
	if !database.paused.Swap(true) {
		close(database.entered)
		<-database.resume
	}
	return found, err
}

func TestCreateConflictKeepsWinningMeta(test *testing.T) {
	ctx := test.Context()
	database := &pausedExistsStore{Store: memstore.New(), entered: make(chan struct{}), resume: make(chan struct{})}
	rig := newT2Rig(test, database, &scriptedModel{}, 0, nil)
	defer rig.h.Close()
	var created atomic.Int32
	rig.h.Hooks.OnCreate = func(string, Origin) error { created.Add(1); return nil }
	first := make(chan error, 1)
	go func() {
		_, err := rig.h.CreateIn(ctx, "same", "", "first", nil)
		first <- err
	}()
	<-database.entered
	_, err := rig.h.CreateWith(ctx, CreateOptions{ID: "same", Workdir: "second", Creator: "author"})
	close(database.resume)
	if err != nil {
		test.Fatal(err)
	}
	if err := <-first; !errors.Is(err, store.ErrConflict) {
		test.Fatalf("并发创建应冲突：%v", err)
	}
	header, err := LoadHead(ctx, database, "same")
	if err != nil || header.Meta.Workdir != "second" || header.Meta.Creator != "author" || created.Load() != 1 {
		test.Fatalf("并发创建状态错误：%+v %v，钩子次数 %d", header, err, created.Load())
	}
}

type observeAdmission struct {
	*memstore.Store
	count atomic.Int32
}

func (database *observeAdmission) Admit(ctx context.Context, id string, item store.InboxItem) (bool, error) {
	database.count.Add(1)
	return database.Store.Admit(ctx, id, item)
}

func TestDeliverWaitsForCreation(test *testing.T) {
	for _, scenario := range []string{"accepted", "rejected"} {
		test.Run(scenario, func(test *testing.T) {
			ctx := test.Context()
			database := &observeAdmission{Store: memstore.New()}
			model := &scriptedModel{}
			rig := newT2Rig(test, database, model, 0, nil)
			defer rig.h.Close()
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			resume := func() { unblock.Do(func() { close(release) }) }
			defer resume()
			refused := errors.New("create refused")
			var calls atomic.Int32
			rig.h.Hooks.OnCreate = func(id string, origin Origin) error {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
					if scenario == "rejected" {
						return refused
					}
				}
				return nil
			}
			creation := make(chan error, 1)
			go func() {
				_, err := rig.h.CreateWith(ctx, CreateOptions{ID: "same", Creator: "owner", Workdir: "original"})
				creation <- err
			}()
			<-entered
			limited, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			if err := rig.h.DeliverText(limited, "same", "owner", "discard"); !errors.Is(err, context.DeadlineExceeded) {
				test.Fatalf("等待创建期间取消投递：%v", err)
			}
			if database.count.Load() != 0 {
				test.Fatal("尚未完成创建就接纳了输入")
			}
			delivery := make(chan error, 1)
			go func() { delivery <- rig.h.DeliverText(ctx, "same", "owner", "deliver") }()
			resume()
			createErr, deliveryErr := <-creation, <-delivery
			if calls.Load() != 1 {
				test.Fatalf("创建钩子调用了 %d 次", calls.Load())
			}
			if scenario == "rejected" {
				if !errors.Is(createErr, refused) || !errors.Is(deliveryErr, ErrSessionNotFound) || database.count.Load() != 0 {
					test.Fatalf("创建被拒后仍投递：%v %v %d", createErr, deliveryErr, database.count.Load())
				}
				if exists, err := database.Exists(ctx, "same"); err != nil || exists {
					test.Fatalf("投递隐式重建了会话：%v %v", exists, err)
				}
				return
			}
			if createErr != nil || deliveryErr != nil {
				test.Fatalf("创建或投递失败：%v %v", createErr, deliveryErr)
			}
			handle, ok := rig.h.Get("same")
			if !ok || handle.Wait() != nil {
				test.Fatal("等待消息处理失败")
			}
			loaded, err := database.Load(ctx, "same", nil)
			if err != nil || loaded.Meta.Creator != "owner" || loaded.Meta.Workdir != "original" || database.count.Load() != 1 || model.getCalls() != 1 {
				test.Fatalf("创建信息或投递次数异常：%+v %v %d %d", loaded, err, database.count.Load(), model.getCalls())
			}
		})
	}
}

func TestTakeoverLoadsStateAfterLease(test *testing.T) {
	for _, kind := range []Kind{Rewind, Record} {
		test.Run(string(kind), func(test *testing.T) {
			ctx := test.Context()
			first := newT2Rig(test, nil, &scriptedModel{}, 0, nil)
			defer first.h.Close()
			old := mustOpen(test, first.h, "same")
			for _, value := range []string{"first", "second"} {
				if err := old.Do(Command{Kind: Record, Text: value}); err != nil {
					test.Fatal(err)
				}
			}
			second := newT2Rig(test, first.db, &scriptedModel{}, 0, nil)
			defer second.h.Close()
			calls := 0
			second.h.Hooks.OnRestore = func(id string) error {
				calls++
				return old.Do(Command{Kind: SetExt, Key: "theme", Value: "dark"})
			}
			fresh, err := second.h.OpenExisting(ctx, "same")
			if err != nil || calls != 1 {
				test.Fatalf("接管失败或重复恢复：%v %d", err, calls)
			}
			before, err := LoadHead(ctx, first.db, "same")
			if err != nil {
				test.Fatal(err)
			}
			if err := fresh.Do(Command{Kind: kind, ToTurn: 2, Text: "third", IfCursor: &before.Cursor}); err != nil {
				test.Fatal(err)
			}
			after, err := LoadHead(ctx, first.db, "same")
			if err != nil || after.Snapshot.Header.Ext["theme"] != "dark" {
				test.Fatalf("接管后丢失已确认的配置：%+v %v", after, err)
			}
		})
	}
}

func TestSessionOpenCoversCreateAndFork(test *testing.T) {
	ctx := test.Context()
	rig := newDefRig(test, &fakeModel{})
	defer rig.h.Close()
	mustOpen(test, rig.h, "source")
	failed := errors.New("middleware failed")
	for _, method := range []string{"open", "create", "createWith", "fork", "forkAs"} {
		test.Run(method, func(test *testing.T) {
			calls := 0
			rig.h.SessionOpenChain = func(_ context.Context, request component.SessionOpenReq) (component.SessionOpenResp, error) {
				calls++
				if request.SessionID != method {
					test.Fatalf("错误的目标 %q", request.SessionID)
				}
				if method == "fork" && request.Origin != "fork" || method == "forkAs" && request.Origin != "side" {
					test.Fatalf("错误的来源 %q", request.Origin)
				}
				if calls == 1 {
					return component.SessionOpenResp{Denied: true}, nil
				}
				return component.SessionOpenResp{}, failed
			}
			for index, want := range []error{ErrNotAllowed, failed} {
				var err error
				switch method {
				case "open":
					_, err = rig.h.Open(ctx, method)
				case "create":
					_, err = rig.h.CreateIn(ctx, method, "main", "", nil)
				case "createWith":
					_, err = rig.h.CreateWith(ctx, CreateOptions{ID: method, Def: "main"})
				case "fork":
					_, err = rig.h.ForkIf(ctx, "source", method, -1, "fork", nil)
				case "forkAs":
					_, err = rig.h.ForkAs(ctx, "source", method, "reviewer", -1, "side")
				}
				if !errors.Is(err, want) || calls != index+1 {
					test.Fatalf("钩子 %d 次，错误 %v，期望 %v", calls, err, want)
				}
				if found, err := rig.db.Exists(ctx, method); err != nil || found {
					test.Fatalf("被拒绝后不应留会话：%v %v", found, err)
				}
			}
		})
	}
}

func TestSessionOpenMiddlewareAppliesMetaOnce(test *testing.T) {
	ctx := test.Context()
	rig := newT2Rig(test, nil, &scriptedModel{}, 0, nil)
	defer rig.h.Close()
	calls := 0
	rig.h.SessionOpenMiddleware = func(next func(context.Context, component.SessionOpenReq) (component.SessionOpenResp, error)) func(context.Context, component.SessionOpenReq) (component.SessionOpenResp, error) {
		return func(ctx context.Context, req component.SessionOpenReq) (component.SessionOpenResp, error) {
			calls++
			var err error
			req.Meta, err = store.MergeMeta(req.Meta, map[string]any{"processed": true})
			if err != nil {
				return component.SessionOpenResp{}, err
			}
			return next(ctx, req)
		}
	}
	handle, err := rig.h.Create(ctx, "meta", "", []byte(`{"original":true}`))
	if err != nil {
		test.Fatal(err)
	}
	if err := handle.Do(Command{Kind: Drain}); err != nil {
		test.Fatal(err)
	}
	<-handle.Done()
	if _, err := rig.h.OpenExisting(ctx, "meta"); err != nil {
		test.Fatal(err)
	}
	loaded, err := rig.db.Load(ctx, "meta", nil)
	if err != nil {
		test.Fatal(err)
	}
	var meta map[string]bool
	if err := json.Unmarshal(loaded.Meta.Meta, &meta); err != nil || !meta["processed"] || !meta["original"] || calls != 1 {
		test.Fatalf("改写未持久化或恢复时被再次执行：%v %v %d", meta, err, calls)
	}
}

type wakeFailureStore struct {
	store.Store
	entered  chan struct{}
	resume   chan struct{}
	failure  error
	released atomic.Int32
}

func (database *wakeFailureStore) SessionStatus(context.Context, string) (string, error) {
	return store.StatusSleeping, nil
}

func (database *wakeFailureStore) SetSessionStatus(context.Context, string, string, string, int64) error {
	close(database.entered)
	<-database.resume
	return database.failure
}

func (database *wakeFailureStore) ReleaseLease(ctx context.Context, id, holder string, epoch int64) error {
	database.released.Add(1)
	return database.Store.ReleaseLease(ctx, id, holder, epoch)
}

func TestWakeFailureNeverPublishesHandle(test *testing.T) {
	database := &wakeFailureStore{Store: memstore.New(), entered: make(chan struct{}), resume: make(chan struct{}), failure: errors.New("wake failed")}
	rig := newT2Rig(test, database, &scriptedModel{}, 0, nil)
	defer rig.h.Close()
	opened := make(chan error, 1)
	go func() {
		_, err := rig.h.Open(test.Context(), "wake")
		opened <- err
	}()
	<-database.entered
	_, published := rig.h.Get("wake")
	close(database.resume)
	if err := <-opened; !errors.Is(err, database.failure) || published || database.released.Load() != 1 {
		test.Fatalf("唤醒失败：%v，提前发布 %t，释放租约次数 %d", err, published, database.released.Load())
	}
	if _, ok := rig.h.Get("wake"); ok {
		test.Fatal("唤醒失败后不应保留句柄")
	}
	if found, err := database.Exists(test.Context(), "wake"); err != nil || found {
		test.Fatalf("首次激活失败应回滚新建会话：%v %v", found, err)
	}
}

func TestForkFailureCleansOnlyNewSession(test *testing.T) {
	ctx := test.Context()
	failure := errors.New("failed during fork")
	for _, stage := range []string{"factory", "refresh", "activate", "takeover"} {
		test.Run(stage, func(test *testing.T) {
			rig := newDefRig(test, &fakeModel{})
			defer rig.h.Close()
			if stage == "activate" {
				rig.h.DB = &hostFaultStore{Store: rig.db, acquireLeaseFn: func(ctx context.Context, id, holder string) (int64, error) {
					if id == "child" {
						return 0, failure
					}
					return rig.db.AcquireLease(ctx, id, holder)
				}}
			}
			mustOpen(test, rig.h, "parent")
			factory := rig.h.New
			var epoch int64
			rig.h.New = func(id, def string) (*agent.Agent, *session.Config, error) {
				if stage == "factory" {
					return nil, nil, failure
				}
				if stage == "takeover" {
					var err error
					epoch, err = rig.db.AcquireLease(ctx, id, "other")
					if err != nil {
						test.Fatal(err)
					}
					return nil, nil, failure
				}
				runtime, config, err := factory(id, def)
				if stage == "refresh" && err == nil {
					runtime.RefreshSystem = func() ([]session.SystemBlock, error) { return nil, failure }
				}
				return runtime, config, err
			}
			var err error
			if stage == "refresh" {
				_, err = rig.h.ForkAs(ctx, "parent", "child", "reviewer", -1, "side")
			} else {
				_, err = rig.h.Fork(ctx, "parent", "child", -1, "fork")
			}
			if !errors.Is(err, failure) {
				test.Fatalf("分叉应报告原始错误：%v", err)
			}
			if found, err := rig.db.Exists(ctx, "parent"); err != nil || !found {
				test.Fatalf("来源不应被清理：%v %v", found, err)
			}
			if stage == "takeover" {
				if !errors.Is(err, store.ErrLeaseLost) || rig.db.RenewLease(ctx, "child", "other", epoch) != nil {
					test.Fatalf("不应清理或抢占已由其他宿主接管的分叉：%v", err)
				}
			} else if found, err := rig.db.Exists(ctx, "child"); err != nil || found {
				test.Fatalf("分叉失败应清理新建会话：%v %v", found, err)
			}
		})
	}
}

func TestHostCloseCancelsActiveSessions(test *testing.T) {
	for _, stage := range []string{"model", "tool", "confirm"} {
		test.Run(stage, func(test *testing.T) {
			model := &scriptedModel{firstTool: stage != "model", start: make(chan int, 4)}
			var runtime *Host
			var database store.Store
			var sub *bus.Sub
			entered := make(chan struct{})
			var once sync.Once
			if stage == "confirm" {
				runtime, database = newHumanRig(test, model)
				sub = runtime.Bus.Subscribe(test.Context(), bus.Filter{Kinds: []string{"human_requested"}})
				defer sub.Close()
			} else {
				if stage == "model" {
					model.gate = make(chan struct{})
					defer close(model.gate)
				}
				rig := newT2Rig(test, nil, model, 0, func(ctx context.Context, _ json.RawMessage) (toolhub.Output, error) {
					once.Do(func() { close(entered) })
					<-ctx.Done()
					return toolhub.Output{}, ctx.Err()
				})
				runtime, database = rig.h, rig.db
			}
			handle := mustOpen(test, runtime, "active")
			if err := handle.Do(Command{Kind: Send, Text: "start"}); err != nil {
				test.Fatal(err)
			}
			waitStarted(test, model.start, "等待模型")
			switch stage {
			case "confirm":
				select {
				case <-sub.C():
				case <-time.After(10 * time.Second):
					test.Fatal("未进入确认")
				}
			case "tool":
				select {
				case <-entered:
				case <-time.After(10 * time.Second):
					test.Fatal("未进入工具")
				}
			}
			done := make(chan struct{})
			go func() { runtime.Close(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				test.Fatal("关闭未完成")
			}
			select {
			case <-handle.Done():
			default:
				test.Fatal("关闭返回时会话仍未退出")
			}
			if _, err := runtime.Open(test.Context(), "active"); !errors.Is(err, ErrClosed) {
				test.Fatalf("关闭后重新打开：%v", err)
			}
			if err := handle.Do(Command{Kind: Send, Text: "late"}); !errors.Is(err, ErrClosed) {
				test.Fatalf("关闭后仍接收输入：%v", err)
			}
			if _, err := database.Load(test.Context(), "active", nil); err != nil {
				test.Fatalf("宿主停止不能删除持久会话：%v", err)
			}
		})
	}
}

func TestHostCloseRejectsWorkAfterReopenElsewhere(test *testing.T) {
	ctx := test.Context()
	original := newRig(test, nil, &fakeModel{})
	ask(test, mustOpen(test, original.h, "saved"), "first")
	original.h.Close()

	successor := newRig(test, original.db, &fakeModel{})
	defer successor.h.Close()
	current, err := successor.h.OpenExisting(ctx, "saved")
	if err != nil {
		test.Fatal(err)
	}
	if _, err := original.h.OpenExisting(ctx, "saved"); !errors.Is(err, ErrClosed) {
		test.Fatalf("已关闭的宿主不应恢复会话：%v", err)
	}
	if _, err := original.h.CreateWith(ctx, CreateOptions{ID: "saved"}); !errors.Is(err, ErrClosed) {
		test.Fatalf("关闭后应在检查重名前拒绝创建：%v", err)
	}
	if _, err := original.h.CreateIn(ctx, "new", "", "work", nil); !errors.Is(err, ErrClosed) {
		test.Fatalf("关闭后不应创建会话：%v", err)
	}
	if _, err := original.h.Fork(ctx, "saved", "fork", -1, "fork"); !errors.Is(err, ErrClosed) {
		test.Fatalf("关闭后不应分叉：%v", err)
	}
	if err := original.h.DeliverText(ctx, "saved", "owner", "late"); !errors.Is(err, ErrClosed) {
		test.Fatalf("关闭后不应投递：%v", err)
	}
	if sent, err := original.h.FlushOutbox(ctx); sent != 0 || !errors.Is(err, ErrClosed) {
		test.Fatalf("关闭后不应手动派发：%d %v", sent, err)
	}
	for _, id := range []string{"new", "fork"} {
		if exists, err := original.db.Exists(ctx, id); err != nil || exists {
			test.Fatalf("被拒的操作留下了会话 %s：%v %v", id, exists, err)
		}
	}
	if _, ok := original.h.Get("saved"); ok {
		test.Fatal("旧宿主仍有活动句柄")
	}
	if inbox, err := original.db.Inbox(ctx, "saved"); err != nil || len(inbox) != 0 {
		test.Fatalf("拒绝的投递进入信箱：%v %v", inbox, err)
	}
	ask(test, current, "second")
	if history := messages(test, current); len(history) != 4 {
		test.Fatalf("新宿主应保留原历史且能继续写入：%v", history)
	}
}

func TestHostCloseWaitsForIndependentInteraction(test *testing.T) {
	ctx := test.Context()
	runtime, database := newHumanRig(test, &scriptedModel{})
	handle := mustOpen(test, runtime, "question")
	if err := handle.Wait(); err != nil {
		test.Fatal(err)
	}
	opened := make(chan string, 1)
	finished := make(chan error, 1)
	go func() {
		_, err := runtime.interact(ctx, "question", Request{Kind: "question", Title: "continue?"}, func(id string) { opened <- id })
		finished <- err
	}()
	var id string
	select {
	case id = <-opened:
	case err := <-finished:
		test.Fatalf("交互没有登记：%v", err)
	case <-time.After(10 * time.Second):
		test.Fatal("等待交互超时")
	}
	runtime.Close()
	if err := <-finished; !errors.Is(err, ErrClosed) {
		test.Fatalf("交互没有随宿主关闭：%v", err)
	}
	entry, err := database.Interaction(ctx, id)
	if err != nil || entry.Outcome != OutcomeVoided {
		test.Fatalf("关闭时应完成交互清理：%+v %v", entry, err)
	}
	if _, won, err := runtime.Respond(ctx, id, store.Resolution{Outcome: OutcomeAnswered}, Answer{}); won || !errors.Is(err, ErrClosed) {
		test.Fatalf("关闭后仍接受回答：%v %v", won, err)
	}
}

package host_test

// T0 测试网（Mortise docs/89 T0）：子会话的外部可观察行为，只经 host 的导出接口。
// 已有覆盖不重复：建子会话 / 续用 / 别的父会话不能续用（subagent_test.go TestSpawnSubagent）、
// 继承父会话上限（apphost/child_inherit_test.go）、读子会话记录（modules/collab/sessions/review_test.go）。
// 这里补：父回合取消连带取消同步子会话；父会话回退取消正在跑的异步子会话。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// t0Model 最后一条用户文本含 "block" 时阻塞到 ctx 取消并记下被取消的会话；否则回 "re:<文本>"。
type t0Model struct {
	mu        sync.Mutex
	started   map[string]bool
	cancelled map[string]bool
	id        string
}

func (m *t0Model) Stream(ctx context.Context, req session.Request, _ func(string)) (session.AssistantItem, session.StopReason, error) {
	txt := ""
	for _, p := range req.Messages[len(req.Messages)-1].Content {
		txt += p.Text
	}
	if strings.Contains(txt, "block") {
		m.mu.Lock()
		m.started[m.id] = true
		m.mu.Unlock()
		<-ctx.Done()
		m.mu.Lock()
		m.cancelled[m.id] = true
		m.mu.Unlock()
		return session.AssistantItem{}, session.StopReason{}, ctx.Err()
	}
	return session.AssistantItem{Content: session.Content{session.NewTextPart("re:" + txt)}}, session.StopReason{V: "stop"}, nil
}

type t0Rig struct {
	h      *host.Host
	db     *memstore.Store
	mu     sync.Mutex
	models map[string]*t0Model
}

func (r *t0Rig) model(id string) *t0Model {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.models[id]
}

func (r *t0Rig) flag(id string, f func(*t0Model) map[string]bool) bool {
	m := r.model(id)
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return f(m)[id]
}

func newT0Rig(t *testing.T) *t0Rig {
	t.Helper()
	db := memstore.New()
	t.Cleanup(func() { db.Close() })
	r := &t0Rig{db: db, models: map[string]*t0Model{}}
	r.h = &host.Host{Workspace: "w", DB: db, New: func(id, def string) (*agent.Agent, *session.Config, error) {
		m := &t0Model{id: id, started: map[string]bool{}, cancelled: map[string]bool{}}
		r.mu.Lock()
		r.models[id] = m
		r.mu.Unlock()
		hub := toolhub.New(toolhub.Options{Store: agent.ToolStore{DB: db}})
		return &agent.Agent{Store: db, SessionID: id, Model: m, Hub: hub},
			&session.Config{Model: "m", Policy: session.DefaultPolicy()}, nil
	}}
	t.Cleanup(r.h.Close)
	return r
}

func t0Wait(t *testing.T, what string, f func() bool) {
	t.Helper()
	dl := time.Now().Add(5 * time.Second)
	for time.Now().Before(dl) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等不到：%s", what)
}

// 父会话的回合被取消（委派工具的 ctx 取消）：同步等结果的子会话回合随之取消，Spawn 返回取消错误；
// 子会话本身保留，之后还能续用。
func TestT0ParentCancelCancelsWaitingChild(t *testing.T) {
	r := newT0Rig(t)
	ctx := context.Background()
	if _, err := r.h.Create(ctx, "p", "", nil); err != nil {
		t.Fatal(err)
	}
	pctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := r.h.Spawn(pctx, "p", "p/sub-1", "", r.h.New, "block 一下")
		done <- err
	}()
	t0Wait(t, "子会话回合开始", func() bool {
		return r.flag("p/sub-1", func(m *t0Model) map[string]bool { return m.started })
	})
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("父回合取消后 Spawn 应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("父回合取消后 Spawn 应返回")
	}
	if !r.flag("p/sub-1", func(m *t0Model) map[string]bool { return m.cancelled }) {
		t.Fatal("子会话的模型调用应被取消")
	}
	l, err := r.db.Load(ctx, "p/sub-1", nil)
	if err != nil || l.Meta.ParentID != "p" {
		t.Fatalf("子会话应保留：%+v %v", l, err)
	}
	out, err := r.h.Spawn(ctx, "p", "p/sub-1", "", r.h.New, "再查")
	if err != nil || out != "re:再查" {
		t.Fatalf("取消后子会话应能续用：%q %v", out, err)
	}
}

// 父会话回退（Rewind）：正在跑的异步子会话被取消并关闭。
func TestT0ParentRewindCancelsRunningChild(t *testing.T) {
	r := newT0Rig(t)
	ctx := context.Background()
	hp, err := r.h.Create(ctx, "p", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := hp.Do(host.Command{Kind: host.Send, ItemID: host.NewItemID(), Text: "第一轮"}); err != nil {
		t.Fatal(err)
	}
	if err := hp.Wait(); err != nil {
		t.Fatal(err)
	}
	id, err := r.h.StartSession(ctx, host.StartOptions{Creator: "p", ID: "p/sub-a", Child: true, Factory: r.h.New,
		Task: "block 长任务", ReplyMode: host.ReplyNone})
	if err != nil {
		t.Fatal(err)
	}
	t0Wait(t, "子会话回合开始", func() bool {
		return r.flag(id, func(m *t0Model) map[string]bool { return m.started })
	})
	if err := hp.Do(host.Command{Kind: host.Rewind, ToTurn: 1}); err != nil {
		t.Fatal(err)
	}
	t0Wait(t, "子会话被取消", func() bool {
		return r.flag(id, func(m *t0Model) map[string]bool { return m.cancelled })
	})
	t0Wait(t, "子会话关闭", func() bool { _, ok := r.h.Get(id); return !ok })
	l, err := r.db.Load(ctx, id, nil)
	if err != nil || l.Meta.ParentID != "p" {
		t.Fatalf("子会话行应保留：%v", err)
	}
}

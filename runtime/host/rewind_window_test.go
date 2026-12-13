package host

// 回退到压缩点之前（Mortise docs/98 5.9）：会话按压缩边界开窗后，Rewind 指向窗口之前的条目、
// 或回退会截掉压缩条目（更早的压缩点不在窗口里）时，宿主从 0 重读整份日志再回退，提交后按新的压缩点重新开窗。
// 窗口内的回退与没有压缩边界的会话不重读。

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
)

// zeroLoadCounter 数显式从 0 重读整份日志的 Load（base == 0）。
type zeroLoadCounter struct {
	store.Store
	zero atomic.Int32
}

func (c *zeroLoadCounter) Load(ctx context.Context, id string, base *int) (*store.Loaded, error) {
	if base != nil && *base == 0 {
		c.zero.Add(1)
	}
	return c.Store.Load(ctx, id, base)
}

// newWindowRig 搭一个带计数器的宿主：宿主与智能体共用同一个计数存储。
func newWindowRig(t *testing.T) (*rig, *zeroLoadCounter) {
	t.Helper()
	c := &zeroLoadCounter{Store: memstore.New()}
	return newRig(t, c, &fakeModel{}), c
}

// ask 发一条输入并等回合结束。
func ask(t *testing.T, hd Handle, s string) {
	t.Helper()
	if err := hd.Do(Command{Kind: Send, Text: s}); err != nil {
		t.Fatalf("send %q: %v", s, err)
	}
	if err := hd.Wait(); err != nil {
		t.Fatalf("wait %q: %v", s, err)
	}
}

// reopen 关掉会话再用同一个宿主打开：打开时按压缩边界加载窗口。
func reopen(t *testing.T, r *rig, hd Handle, id string) Handle {
	t.Helper()
	if err := hd.Do(Command{Kind: Close}); err != nil {
		t.Fatalf("关闭: %v", err)
	}
	<-hd.Done()
	hd2, err := r.h.OpenExisting(context.Background(), id)
	if err != nil {
		t.Fatalf("重开: %v", err)
	}
	return hd2
}

// compactedOne 造一个压缩过的会话：四回合（每回合 2 条），压缩点 = 第 3 回合起点（下标 4），压缩条目在下标 6，
// 第 4 回合在下标 7、8。重开后窗口 = [4, 9)。返回重开后的句柄。
func compactedOne(t *testing.T, r *rig) Handle {
	t.Helper()
	hd, err := r.h.Create(context.Background(), "s", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b", "c"} {
		ask(t, hd, s)
	}
	if err := hd.Do(Command{Kind: Compact, Text: "摘要", Upto: 4}); err != nil {
		t.Fatalf("压缩: %v", err)
	}
	ask(t, hd, "d")
	hd = reopen(t, r, hd, "s")
	if s := hd.Agent().Committed(); s.Base != 4 || len(s.Entries) != 5 || s.Header.LogLen != 9 {
		t.Fatalf("重开应按压缩点加载窗口 [4,9)：base=%d 条数=%d log_len=%d", s.Base, len(s.Entries), s.Header.LogLen)
	}
	return hd
}

// head 读存储里已提交的头部。
func head(t *testing.T, r *rig, id string) session.Header {
	t.Helper()
	l, err := LoadHead(context.Background(), r.db, id)
	if err != nil {
		t.Fatal(err)
	}
	return l.Snapshot.Header
}

// 回退到压缩点之前的回合（to_turn）：从 0 重读后截到该回合起点，压缩点退回上一次（这里是 0），再按窗口重开。
func TestRewindToTurnBeforeCompactionPoint(t *testing.T) {
	r, c := newWindowRig(t)
	hd := compactedOne(t, r)
	var to int
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 2, RewoundTo: &to}); err != nil {
		t.Fatalf("回退到压缩点之前的回合应成功：%v", err)
	}
	if to != 2 {
		t.Fatalf("应截到第 2 回合起点 2：%d", to)
	}
	if h := head(t, r, "s"); h.LogLen != 2 || h.CompactionBase != 0 {
		t.Fatalf("存储里应剩 2 条、无压缩点：log_len=%d compaction_base=%d", h.LogLen, h.CompactionBase)
	}
	if s := hd.Agent().Committed(); s.Base != 0 || len(s.Entries) != 2 {
		t.Fatalf("提交后应按窗口重开：base=%d 条数=%d", s.Base, len(s.Entries))
	}
	if n := c.zero.Load(); n != 1 {
		t.Fatalf("整份日志应只重读 1 次：%d", n)
	}
	// 之后照常对话与压缩：发给模型的请求以新摘要开头。
	if err := hd.Do(Command{Kind: Compact, Text: "摘要2", Upto: 2}); err != nil {
		t.Fatalf("回退后压缩: %v", err)
	}
	ask(t, hd, "e")
	ms := r.m.reqs[len(r.m.reqs)-1].Messages
	if len(ms) != 2 || ms[0].Content[0].Text != "摘要2" || ms[1].Content[0].Text != "e" {
		t.Fatalf("压缩后的请求应为 [摘要2, e]：%+v", ms)
	}
}

// 按下标回退到窗口之前（to < base）。
func TestRewindToIndexBeforeWindow(t *testing.T) {
	r, c := newWindowRig(t)
	hd := compactedOne(t, r)
	if err := hd.Do(Command{Kind: Rewind, To: 2}); err != nil {
		t.Fatalf("按下标回退到窗口之前应成功：%v", err)
	}
	if h := head(t, r, "s"); h.LogLen != 2 || h.CompactionBase != 0 {
		t.Fatalf("存储里应剩 2 条、无压缩点：log_len=%d compaction_base=%d", h.LogLen, h.CompactionBase)
	}
	if n := c.zero.Load(); n != 1 {
		t.Fatalf("整份日志应只重读 1 次：%d", n)
	}
}

// 回退点仍在窗口内、但截掉了压缩条目：更早的压缩点不在窗口里，要从 0 重读才能退回去。
// 两次压缩：第一次 upto=2（条目在下标 4），第二次 upto=4（条目在下标 9），第 5 回合在下标 10、11。
// 回退到第 3 回合（下标 5）截掉两次压缩条目，压缩点应退回到第一次的 upto=2，窗口变成 [2, 5)。
func TestRewindCuttingCompactionEntryNeedsPrefix(t *testing.T) {
	ctx := context.Background()
	r, c := newWindowRig(t)
	hd, err := r.h.Create(ctx, "s", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ask(t, hd, "a")
	ask(t, hd, "b")
	if err := hd.Do(Command{Kind: Compact, Text: "摘要1", Upto: 2}); err != nil {
		t.Fatalf("第一次压缩: %v", err)
	}
	ask(t, hd, "c")
	ask(t, hd, "d")
	if err := hd.Do(Command{Kind: Compact, Text: "摘要2", Upto: 4}); err != nil {
		t.Fatalf("第二次压缩: %v", err)
	}
	ask(t, hd, "e")
	hd = reopen(t, r, hd, "s")
	if s := hd.Agent().Committed(); s.Base != 4 || len(s.Entries) != 8 || s.Header.LogLen != 12 {
		t.Fatalf("重开应按压缩点加载窗口 [4,12)：base=%d 条数=%d log_len=%d", s.Base, len(s.Entries), s.Header.LogLen)
	}
	var to int
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 3, RewoundTo: &to}); err != nil {
		t.Fatalf("回退截掉压缩条目应成功：%v", err)
	}
	if to != 5 {
		t.Fatalf("应截到第 3 回合起点 5：%d", to)
	}
	if h := head(t, r, "s"); h.LogLen != 5 || h.CompactionBase != 2 {
		t.Fatalf("压缩点应退回到 2、剩 5 条：log_len=%d compaction_base=%d", h.LogLen, h.CompactionBase)
	}
	if s := hd.Agent().Committed(); s.Base != 2 || len(s.Entries) != 3 {
		t.Fatalf("提交后应按窗口 [2,5) 重开：base=%d 条数=%d", s.Base, len(s.Entries))
	}
	if n := c.zero.Load(); n != 1 {
		t.Fatalf("整份日志应只重读 1 次：%d", n)
	}
	ask(t, hd, "f")
}

// 回退点与截断范围都在窗口内、不碰压缩条目：不重读，照常成功（回归）。
func TestRewindInsideWindowNeedsNoFullLoad(t *testing.T) {
	r, c := newWindowRig(t)
	hd := compactedOne(t, r)
	var to int
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 4, RewoundTo: &to}); err != nil {
		t.Fatalf("窗口内回退: %v", err)
	}
	if to != 7 {
		t.Fatalf("应截到第 4 回合起点 7：%d", to)
	}
	if h := head(t, r, "s"); h.LogLen != 7 || h.CompactionBase != 4 {
		t.Fatalf("应剩 7 条、压缩点不变：log_len=%d compaction_base=%d", h.LogLen, h.CompactionBase)
	}
	if n := c.zero.Load(); n != 0 {
		t.Fatalf("窗口内回退不应重读整份日志：%d", n)
	}
}

// 目标回合已不存在（重发同一 to_turn）：什么都不截，也不重读。
func TestRewindMissingTurnInWindowNeedsNoFullLoad(t *testing.T) {
	r, c := newWindowRig(t)
	hd := compactedOne(t, r)
	var to int
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 4, RewoundTo: &to}); err != nil {
		t.Fatal(err)
	}
	cur := head(t, r, "s")
	c.zero.Store(0)
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 4, RewoundTo: &to}); err != nil {
		t.Fatalf("重发同一 to_turn 应无害：%v", err)
	}
	if to != 7 || head(t, r, "s").LogLen != cur.LogLen {
		t.Fatalf("重发不应再截：to=%d", to)
	}
	if n := c.zero.Load(); n != 0 {
		t.Fatalf("目标回合已不存在时不应重读整份日志：%d", n)
	}
}

// 没有压缩边界的会话：回退照旧，不重读整份日志（CompactionBase == 0 行为不变）。
func TestRewindWithoutCompactionNeedsNoFullLoad(t *testing.T) {
	ctx := context.Background()
	r, c := newWindowRig(t)
	hd, err := r.h.Create(ctx, "s", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b", "c"} {
		ask(t, hd, s)
	}
	var to int
	if err := hd.Do(Command{Kind: Rewind, ToTurn: 2, RewoundTo: &to}); err != nil {
		t.Fatalf("按回合回退: %v", err)
	}
	if to != 2 || head(t, r, "s").LogLen != 2 {
		t.Fatalf("应截到 2：to=%d", to)
	}
	if err := hd.Do(Command{Kind: Rewind, To: 0}); err != nil {
		t.Fatalf("按下标回退到 0: %v", err)
	}
	if h := head(t, r, "s"); h.LogLen != 0 {
		t.Fatalf("应清空：%d", h.LogLen)
	}
	if err := hd.Do(Command{Kind: Rewind, To: 1}); err == nil {
		t.Fatal("不是回合起点应拒绝")
	}
	if n := c.zero.Load(); n != 0 {
		t.Fatalf("没有压缩边界时不应重读整份日志：%d", n)
	}
}

// 分叉到压缩点之前：分叉本来就从 0 读整份日志，照常成功。
func TestForkBeforeCompactionPoint(t *testing.T) {
	ctx := context.Background()
	r, _ := newWindowRig(t)
	hd := compactedOne(t, r)
	_ = hd
	f, err := r.h.Fork(ctx, "s", "f", 2, "fork")
	if err != nil {
		t.Fatalf("分叉到压缩点之前应成功：%v", err)
	}
	if s := f.Agent().Committed(); s.Header.LogLen != 2 || s.Header.CompactionBase != 0 || len(s.Entries) != 2 {
		t.Fatalf("分叉会话应带前 2 条、无压缩点：%+v", s.Header)
	}
	// 来源会话不受影响。
	if h := head(t, r, "s"); h.LogLen != 9 || h.CompactionBase != 4 {
		t.Fatalf("来源会话不应被改：log_len=%d compaction_base=%d", h.LogLen, h.CompactionBase)
	}
}

// 按窗口打开与整份日志打开，发给模型的请求逐条一致（同一会话、同一时点）。
func TestWindowedOpenRequestMatchesFullLog(t *testing.T) {
	ctx := context.Background()
	r, _ := newWindowRig(t)
	hd := compactedOne(t, r)
	zero := 0
	full, err := r.db.Load(ctx, "s", &zero)
	if err != nil {
		t.Fatal(err)
	}
	win := hd.Agent().Committed()
	build := func(s session.Snapshot) session.Request {
		t.Helper()
		req, err := session.BuildRequest(session.Context{Config: s.Header.Config, Items: s.Entries, Base: s.Base})
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	a, _ := json.Marshal(build(win))
	b, _ := json.Marshal(build(full.Snapshot))
	if string(a) != string(b) {
		t.Fatalf("窗口与全长的请求应一致：\n窗口 %s\n全长 %s", a, b)
	}
}

package host

// 压测基线（Mortise docs/98 5.9）：大会话冷打开、Host.Turns、session.entries 翻页、多个会话同时打开的耗时与堆内存。
// 只测量，不改内核；默认跳过，例行 go test ./... 不受影响。
//
// 跑法（PowerShell）：
//
//	$env:TENON_PERF = "1"
//	go test ./runtime/host/ -run TestPerfBaseline -v -timeout 30m
//
// 规模（环境变量，给小机器用）：
//
//	TENON_PERF_ENTRIES          大会话条目数（缺省 100000）
//	TENON_PERF_ENTRY_BYTES      每条平均序列化字节（缺省 2048）
//	TENON_PERF_SESSIONS         多会话场景的会话数（缺省 20）
//	TENON_PERF_SESSION_ENTRIES  多会话场景每个会话的条目数（缺省 10000）
//	TENON_PERF_REPEAT           每项计时重复次数（缺省 5）
//	TENON_PERF_COMPACTED       1 = 大会话带压缩边界（压缩点约在日志的 1/10 处，冷打开只读压缩点之后的窗口）；缺省 0 = 没有压缩边界
//
// 量的是什么：
//   - 冷打开：新建的 Host 打开存储里已有的会话（进程内没有该会话的任何对象）：存储读出 JSON 正文并反序列化，
//     再 session.Restore 逐条校验。有压缩边界时只读压缩点之后的窗口（两种存储的 Load 缺省从 compaction_base 读）。
//   - Host.Turns：runtime/host/query.go，每次全量读条目。
//   - session.entries：照 appapi App.Entries 的取法（LoadHead 只读头部，再按区间读存储），不含线上格式翻译。
//   - 存储：tenon 模块内只有内存存储 memstore，条目与 sqlite 一样按 JSON 存取。所以量到的是「读出正文 + 反序列化 +
//     逐条校验」的成本，不含磁盘与 SQLite 查询的 I/O；测完不落盘，没有临时目录要清理。
//   - 堆内存：测量前后各 runtime.GC() 一次再 runtime.ReadMemStats，读 HeapAlloc（存活对象）与 HeapInuse（含未归还的
//     空闲 span）；增量 = 打开后 − 打开前（打开前只有存储里的 JSON 正文）。
//   - 造数据是确定性的（固定种子），同样的规模每次得到同样的会话。
//
// —— 本次实测 ——
// 日期：2026-12-13
// 机器：Intel Core i5-11600K（6 核 12 线程）、32 GB 内存、Windows 11。跑的时候机器上有其他进程占满 CPU，耗时波动可达 2 倍以上。
// Go：go1.26.10 windows/amd64
// 规模：大会话 100000 条，JSON 正文 195.6 MiB（平均每条 2050 字节）；多会话 20 个 × 10000 条（共 391.0 MiB）；每项计时 5 次取中位。
//
// 大会话（100000 条）：
//
//	冷打开 Host.OpenExisting     5947 ms（5 次 5289 / 5947 / 7695 / 6030 / 5898）
//	打开后的堆内存               HeapAlloc 236.8 → 451.9 MiB（+215.1），HeapInuse 315.9 → 617.9 MiB（+302.0）
//	补充 · 两段成本（单次）      Store.Load 5545 ms；session.Restore 196 ms
//	Host.Turns                  4735 ms（5 次 7238 / 4087 / 4735 / 4512 / 5264）
//	session.entries 尾部 50 条   11.35 ms（5 次 10.02 / 23.74 / 7.10 / 27.91 / 11.35）
//	session.entries 最前 50 条    9.14 ms（5 次 7.90 / 13.61 / 9.14 / 6.49 / 9.66）
//
// 多会话（20 个 × 10000 条）：
//
//	全部打开的总耗时             39034 ms（5 次 19311 / 44669 / 25333 / 41014 / 39034；平均每个 1952 ms）
//	全部打开后的堆内存           HeapAlloc 475.5 → 906.0 MiB（+430.5），HeapInuse 498.0 → 1107.9 MiB（+610.0）
//
// 同一规模另跑过两次，耗时随机器负载变化：较早一次冷打开中位 4962 ms、Host.Turns 5218 ms、多会话全部打开 7609 ms；
// 多会话部分单独再跑一次，中位 17015 ms（5 次 14414–60042）。
// 读法：冷打开与 Host.Turns 都是秒级、都随日志全长线性增长（每条约 50 微秒）；翻页取 50 条是十毫秒级。
//
// —— 回退到压缩点之前的修复（docs/98 5.9）前后，2026-12-13，同一台机器、同一规模 ——
// 修复只动回退路径，不碰打开与加载；没有压缩边界的会话前后走同一条路径，差异是机器负载。
//
// 没有压缩边界（100000 条，全长加载）：
//
//	冷打开 Host.OpenExisting     改前 2650 ms（5 次 2559–2888），改后 2991 ms（5 次 2540–3842）
//	打开后的堆内存               改前改后都是 HeapAlloc +215.1 MiB、HeapInuse +301.8 MiB
//	Host.Turns                  改前 2620 ms，改后 2311 ms
//	多会话全部打开               改前 4667 ms，改后 5919 ms；堆内存都是 HeapAlloc +430.5 MiB
//
// 带压缩边界（TENON_PERF_COMPACTED=1；压缩点在下标 10000，冷打开只读窗口里的 90001 条）：
//
//	冷打开 Host.OpenExisting     1723 ms（5 次 1646–1880）
//	打开后的堆内存               HeapAlloc +193.5 MiB、HeapInuse +262.6 MiB（约为全长的 90%，与窗口大小成比例）
//	Host.Turns                  2394 ms（仍读全长）

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/agent"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/store/memstore"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// perfRounds 每回合的工具调用轮数：1 条用户输入 + perfRounds 轮（助手调用 + 工具结果）+ 1 条助手收尾。
const perfRounds = 4

// perfScale 压测规模。
type perfScale struct {
	Entries        int // 大会话条目数
	EntryBytes     int // 每条平均序列化字节
	Sessions       int // 多会话场景的会话数
	SessionEntries int // 多会话场景每个会话的条目数
	Repeat         int // 每项计时重复次数
	Compacted      bool
}

// perfScaleFromEnv 读环境变量里的规模；没给的用缺省（100000 条 × 2 KB、20 个 × 10000 条、计时 5 次）。
func perfScaleFromEnv(t *testing.T) perfScale {
	t.Helper()
	s := perfScale{Entries: 100000, EntryBytes: 2048, Sessions: 20, SessionEntries: 10000, Repeat: 5}
	for _, e := range []struct {
		name string
		dst  *int
		min  int
	}{
		{"TENON_PERF_ENTRIES", &s.Entries, 1},
		{"TENON_PERF_ENTRY_BYTES", &s.EntryBytes, 64},
		{"TENON_PERF_SESSIONS", &s.Sessions, 1},
		{"TENON_PERF_SESSION_ENTRIES", &s.SessionEntries, 1},
		{"TENON_PERF_REPEAT", &s.Repeat, 1},
	} {
		v := os.Getenv(e.name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < e.min {
			t.Fatalf("%s=%q 无效（应为不小于 %d 的整数）", e.name, v, e.min)
		}
		*e.dst = n
	}
	s.Compacted = os.Getenv("TENON_PERF_COMPACTED") == "1"
	return s
}

// TestPerfBaseline 压测基线：TENON_PERF=1 才跑。
func TestPerfBaseline(t *testing.T) {
	if os.Getenv("TENON_PERF") != "1" {
		t.Skip("压测基线默认跳过：设 TENON_PERF=1 再跑")
	}
	s := perfScaleFromEnv(t)
	t.Logf("规模：大会话 %d 条 × 约 %d 字节；多会话 %d 个 × %d 条；每项计时 %d 次",
		s.Entries, s.EntryBytes, s.Sessions, s.SessionEntries, s.Repeat)
	t.Run("大会话", func(t *testing.T) { perfBigSession(t, s) })
	t.Run("多会话", func(t *testing.T) { perfManySessions(t, s) })
}

// perfBigSession 大会话：冷打开的耗时与堆内存、Host.Turns、session.entries 取尾部 / 最前 50 条。
func perfBigSession(t *testing.T, s perfScale) {
	ctx := context.Background()
	db := memstore.New()
	defer db.Close()
	const id = "perf-big"

	entries, hdr, total := perfBuild(s.Entries, s.EntryBytes)
	if s.Compacted {
		entries, hdr, total = perfCompact(entries, hdr, s.Entries/10)
		t.Logf("大会话带压缩边界：压缩点 = 下标 %d（冷打开只读 [压缩点, 末尾) 共 %d 条）", hdr.CompactionBase, hdr.LogLen-hdr.CompactionBase)
	}
	if err := db.CreateSession(ctx, store.SessionMeta{ID: id}, hdr, entries); err != nil {
		t.Fatalf("写入大会话: %v", err)
	}
	logLen := hdr.LogLen
	entries, hdr = nil, session.Header{} // 造数据用的条目不再引用：之后量到的堆内存只含存储里的 JSON 正文与打开后的会话
	runtime.GC()
	t.Logf("大会话：%d 条，JSON 正文共 %.1f MiB，平均每条 %d 字节", logLen, perfMiB(uint64(total)), total/int64(logLen))

	// 补充：冷打开的两段成本分开量——存储读出并反序列化（Store.Load）与逐条校验（session.Restore）。
	// 先空跑一次（不计时）：第一次把堆涨到这个规模的一次性代价不计入，量完即丢弃、不留在进程里。
	{
		if l, err := db.Load(ctx, id, nil); err != nil {
			t.Fatalf("Store.Load: %v", err)
		} else if _, err := session.Restore(l.Snapshot); err != nil {
			t.Fatalf("session.Restore: %v", err)
		}
		runtime.GC()
		start := time.Now()
		l, err := db.Load(ctx, id, nil)
		if err != nil {
			t.Fatalf("Store.Load: %v", err)
		}
		dLoad := time.Since(start)
		start = time.Now()
		if _, err := session.Restore(l.Snapshot); err != nil {
			t.Fatalf("session.Restore: %v", err)
		}
		dRestore := time.Since(start)
		t.Logf("补充 · 冷打开两段（单次）：Store.Load（读出 + 反序列化）%s；session.Restore（逐条校验）%s", perfMS(dLoad), perfMS(dRestore))
	}
	runtime.GC()

	// 冷打开：每次用新建的 Host；前几次量完就关掉会话（释放进程内的条目），最后一次留着做后面的查询。
	var openD []time.Duration
	var openAlloc, openInuse []int64
	var h *Host
	var hd Handle
	for i := 0; i < s.Repeat; i++ {
		hi := perfHost(db)
		m0 := perfReadMem()
		start := time.Now()
		hdi, err := hi.OpenExisting(ctx, id)
		d := time.Since(start)
		if err != nil {
			t.Fatalf("冷打开: %v", err)
		}
		m1 := perfReadMem()
		openD = append(openD, d)
		openAlloc = append(openAlloc, int64(m1.alloc)-int64(m0.alloc))
		openInuse = append(openInuse, int64(m1.inuse)-int64(m0.inuse))
		t.Logf("冷打开 #%d：%s；堆 HeapAlloc %.1f → %.1f MiB（%s），HeapInuse %.1f → %.1f MiB（%s）",
			i+1, perfMS(d), perfMiB(m0.alloc), perfMiB(m1.alloc), perfSignedMiB(openAlloc[i]),
			perfMiB(m0.inuse), perfMiB(m1.inuse), perfSignedMiB(openInuse[i]))
		if i == s.Repeat-1 {
			h, hd = hi, hdi
		} else {
			perfCloseHandle(t, hdi)
			hi.Close()
		}
	}
	t.Logf("冷打开 中位：%s；HeapAlloc 增量中位 %s，HeapInuse 增量中位 %s",
		perfMS(perfMedian(openD)), perfSignedMiB(perfMedianInt(openAlloc)), perfSignedMiB(perfMedianInt(openInuse)))

	// Host.Turns（会话开着）。
	var turnsD []time.Duration
	turns := 0
	for i := 0; i < s.Repeat; i++ {
		start := time.Now()
		ts, err := h.Turns(ctx, id)
		turnsD = append(turnsD, time.Since(start))
		if err != nil {
			t.Fatalf("Host.Turns: %v", err)
		}
		turns = len(ts)
	}
	t.Logf("Host.Turns 中位 %s（%d 个回合）%s", perfMS(perfMedian(turnsD)), turns, perfRuns(turnsD))

	// session.entries：尾部 50 条（{tail: 50}）与最前 50 条（{from: 0, to: 50}）。
	for _, c := range []struct {
		name string
		rng  func(logLen int) (from, to int)
	}{
		{"尾部 50 条", func(logLen int) (int, int) { return max(logLen-50, 0), logLen }},
		{"最前 50 条（from:0,to:50）", func(int) (int, int) { return 0, 50 }},
	} {
		var ds []time.Duration
		n := 0
		for i := 0; i < s.Repeat; i++ {
			start := time.Now()
			got, err := perfReadEntries(ctx, db, id, c.rng)
			ds = append(ds, time.Since(start))
			if err != nil {
				t.Fatalf("session.entries %s: %v", c.name, err)
			}
			n = got
		}
		t.Logf("session.entries %s 中位 %s（取到 %d 条）%s", c.name, perfMS(perfMedian(ds)), n, perfRuns(ds))
	}

	perfCloseHandle(t, hd)
	h.Close()
}

// perfManySessions 多个会话同时打开：全部打开的总耗时与堆内存。
func perfManySessions(t *testing.T, s perfScale) {
	ctx := context.Background()
	db := memstore.New()
	defer db.Close()
	ids := make([]string, s.Sessions)
	var total int64
	for i := range ids {
		ids[i] = fmt.Sprintf("perf-many-%03d", i)
		entries, hdr, bytes := perfBuild(s.SessionEntries, s.EntryBytes)
		if err := db.CreateSession(ctx, store.SessionMeta{ID: ids[i]}, hdr, entries); err != nil {
			t.Fatalf("写入 %s: %v", ids[i], err)
		}
		total += bytes
	}
	runtime.GC()
	t.Logf("多会话：%d 个 × %d 条，JSON 正文共 %.1f MiB", s.Sessions, s.SessionEntries, perfMiB(uint64(total)))

	// 每轮用新建的 Host 依次打开全部会话，量完关掉全部会话（释放进程内的条目）。
	var allD []time.Duration
	var allAlloc, allInuse []int64
	for i := 0; i < s.Repeat; i++ {
		h := perfHost(db)
		m0 := perfReadMem()
		start := time.Now()
		hds := make([]Handle, 0, len(ids))
		for _, id := range ids {
			hd, err := h.OpenExisting(ctx, id)
			if err != nil {
				t.Fatalf("打开 %s: %v", id, err)
			}
			hds = append(hds, hd)
		}
		d := time.Since(start)
		m1 := perfReadMem()
		allD = append(allD, d)
		allAlloc = append(allAlloc, int64(m1.alloc)-int64(m0.alloc))
		allInuse = append(allInuse, int64(m1.inuse)-int64(m0.inuse))
		t.Logf("全部打开 #%d：总耗时 %s（平均每个 %s）；堆 HeapAlloc %.1f → %.1f MiB（%s），HeapInuse %.1f → %.1f MiB（%s）",
			i+1, perfMS(d), perfMS(d/time.Duration(len(ids))),
			perfMiB(m0.alloc), perfMiB(m1.alloc), perfSignedMiB(allAlloc[i]),
			perfMiB(m0.inuse), perfMiB(m1.inuse), perfSignedMiB(allInuse[i]))
		for _, hd := range hds {
			perfCloseHandle(t, hd)
		}
		h.Close()
	}
	t.Logf("全部打开 中位：总耗时 %s（平均每个 %s）；HeapAlloc 增量中位 %s，HeapInuse 增量中位 %s",
		perfMS(perfMedian(allD)), perfMS(perfMedian(allD)/time.Duration(len(ids))),
		perfSignedMiB(perfMedianInt(allAlloc)), perfSignedMiB(perfMedianInt(allInuse)))
}

// perfHost 搭一个只做「打开已有会话」的宿主（不调模型、不跑回合）。
func perfHost(db store.Store) *Host {
	return &Host{DB: db, New: func(id, def string) (*agent.Agent, *session.Config, error) {
		hub := toolhub.New(toolhub.Options{Store: agent.ToolStore{DB: db}})
		a := &agent.Agent{Store: db, SessionID: id, Model: perfModel{}, Hub: hub}
		return a, perfSessionConfig(), nil
	}}
}

// perfModel 基准测试不调模型：被调到即报错。
type perfModel struct{}

func (perfModel) Stream(context.Context, session.Request, func(string)) (session.AssistantItem, session.StopReason, error) {
	return session.AssistantItem{}, session.StopReason{}, errors.New("perf: 基准测试不调模型")
}

// perfCloseHandle 关闭会话并等 actor 退出（释放进程内的条目与写租约）。
func perfCloseHandle(t *testing.T, hd Handle) {
	t.Helper()
	if err := hd.Do(Command{Kind: Close}); err != nil {
		t.Fatalf("关闭 %s: %v", hd.ID(), err)
	}
	<-hd.Done()
}

// perfReadEntries 照 appapi App.Entries 的取法读条目：LoadHead 只读头部，再按区间读存储。返回取到的条数。
func perfReadEntries(ctx context.Context, db store.Store, id string, rng func(logLen int) (from, to int)) (int, error) {
	l, err := LoadHead(ctx, db, id)
	if err != nil {
		return 0, err
	}
	from, to := rng(l.Snapshot.Header.LogLen)
	es, err := db.Entries(ctx, id, from, to)
	return len(es), err
}

// perfBuild 造 n 条条目的会话日志（确定性）：每回合 1 条用户输入 + perfRounds 轮（助手工具调用 + 工具结果）+
// 1 条助手收尾，工具结果正文最长、占字节大头，平均每条约 entryBytes 字节。返回条目、头部与全部条目的序列化总字节。
func perfBuild(n, entryBytes int) ([]*session.Entry, session.Header, int64) {
	return perfLog(n, entryBytes, perfCalibrate(entryBytes))
}

// perfLog 同 perfBuild，工具结果正文字节数由调用方给。
func perfLog(n, entryBytes, toolLen int) ([]*session.Entry, session.Header, int64) {
	userLen, callLen, finalLen := max(entryBytes/8, 16), max(entryBytes/16, 16), max(entryBytes/8, 16)
	tools := []string{"read_file", "shell", "grep", "list_dir"}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC).UnixMilli()
	entries := make([]*session.Entry, 0, n)
	var total int64
	turn := uint32(0)
	push := func(e *session.Entry) {
		e.V = 1
		e.ID = perfEntryID(len(entries))
		e.At = at + int64(len(entries))*1500
		b, _ := json.Marshal(e) // 纯文本与固定结构，不会失败；只用来统计总字节
		total += int64(len(b))
		entries = append(entries, e)
	}
	for len(entries) < n {
		turn++
		push(&session.Entry{Turn: turn,
			Meta: map[string]any{session.MetaSource: "user", session.MetaTrust: "trusted"},
			Item: session.Item{Kind: session.KindUser, User: &session.UserItem{
				Content: session.Content{session.NewTextPart(perfFiller(userLen, uint64(len(entries))+1))}}}})
		// 剩余条数不够「调用 + 结果」时不再开调用，保证日志尾部没有未闭合的调用。
		for r := 0; r < perfRounds && n-len(entries) >= 2; r++ {
			call := session.ToolCall{
				ID:   fmt.Sprintf("call-%06d", len(entries)),
				Name: tools[(len(entries)/2)%len(tools)],
				Args: json.RawMessage(`{"path":"runtime/host/host.go","offset":1,"limit":120}`),
			}
			call.WireID = call.ID
			push(&session.Entry{Turn: turn, Item: session.Item{Kind: session.KindAssistant, Assistant: &session.AssistantItem{
				Content:   session.Content{session.NewTextPart(perfFiller(callLen, uint64(len(entries))+1))},
				ToolCalls: []session.ToolCall{call},
				Model:     "perf-model",
				Usage:     session.Usage{Input: 12000, Output: 240, CacheRead: 8000, Source: "Reported"}}}})
			push(&session.Entry{Turn: turn, Item: session.Item{Kind: session.KindToolResult, ToolResult: &session.ToolResultItem{
				CallID: call.ID,
				Status: session.ToolOK,
				Output: session.Content{session.NewTextPart(perfFiller(toolLen, uint64(len(entries))+1))}}}})
		}
		if len(entries) < n {
			push(&session.Entry{Turn: turn, Item: session.Item{Kind: session.KindAssistant, Assistant: &session.AssistantItem{
				Content: session.Content{session.NewTextPart(perfFiller(finalLen, uint64(len(entries))+1))},
				Model:   "perf-model",
				Usage:   session.Usage{Input: 16000, Output: 180, CacheRead: 12000, Source: "Reported"}}}})
		}
	}
	hdr := session.Header{
		Version: 1,
		Config:  perfSessionConfig(),
		Ext:     map[string]any{},
		Status:  session.StatusIdle,
		LogLen:  n,

		LastEntryID: entries[n-1].ID,
		NextNeedID:  uint64(turn) + 1,
	}
	return entries, hdr, total
}

// perfCompact 给造好的日志在 want 之后最近的回合起点处插一条压缩条目，头部记上压缩点：
// 会话按窗口加载时只读 [压缩点, 末尾)，不再反序列化整份日志。返回新的条目、头部与全部条目的序列化总字节。
func perfCompact(entries []*session.Entry, hdr session.Header, want int) ([]*session.Entry, session.Header, int64) {
	base := max(want, 1)
	for base < len(entries) && (entries[base].Item.Kind != session.KindUser || entries[base-1].Turn == entries[base].Turn) {
		base++
	}
	sum := &session.Entry{V: 1, ID: perfEntryID(len(entries)), Turn: entries[base-1].Turn, At: entries[base-1].At,
		Item: session.Item{Kind: session.KindCompaction, Compaction: &session.CompactionItem{Upto: base,
			Summary: session.Content{session.NewTextPart("压测基线：压缩点之前的日志已总结成这一条。")}}}}
	out := make([]*session.Entry, 0, len(entries)+1)
	out = append(out, entries[:base]...)
	out = append(out, sum)
	out = append(out, entries[base:]...)
	var total int64
	for _, e := range out {
		b, _ := json.Marshal(e)
		total += int64(len(b))
	}
	hdr.CompactionBase = base
	hdr.LogLen = len(out)
	hdr.LastEntryID = out[len(out)-1].ID
	return out, hdr, total
}

// perfCalibrate 求工具结果正文的字节数，使一个完整回合（2*perfRounds+2 条）的序列化总字节等于 entryBytes × 条数。
func perfCalibrate(entryBytes int) int {
	perTurn := 2*perfRounds + 2
	_, _, s1 := perfLog(perTurn, entryBytes, entryBytes)
	_, _, s2 := perfLog(perTurn, entryBytes, entryBytes+512)
	slope := float64(s2-s1) / 512 // 工具结果正文每加 1 字节，一个回合多出的序列化字节
	if slope <= 0 {
		return entryBytes
	}
	return max(entryBytes+int((float64(entryBytes*perTurn)-float64(s1))/slope), 16)
}

// perfFiller 生成 n 字节的确定性日志样正文（ASCII，含换行，不含引号与反斜杠）。
func perfFiller(n int, seed uint64) string {
	if n <= 0 {
		return ""
	}
	ws := strings.Fields("INFO WARN module request handler session entry cache hit miss worker queue flush commit idx bytes ok retry span token chunk batch page limit offset")
	var b strings.Builder
	b.Grow(n + 128)
	x := seed*2862933555777941757 + 3037000493
	for line := 1; b.Len() < n; line++ {
		x = x*6364136223846793005 + 1442695040888963407
		fmt.Fprintf(&b, "2026-12-01T09:%02d:%02dZ %s worker=%d %s=%d\n",
			(line/60)%60, line%60, ws[(x>>33)%uint64(len(ws))], x%64, ws[(x>>41)%uint64(len(ws))], x%1000)
	}
	return b.String()[:n]
}

// perfEntryID 第 i 条条目的 id（UUID 形状，按下标有序且唯一）。
func perfEntryID(i int) string { return fmt.Sprintf("019a0000-0000-7000-8000-%012d", i) }

// perfSessionConfig 会话配置（工具清单与真实会话同形）。
func perfSessionConfig() *session.Config {
	schema := json.RawMessage(`{"type":"object"}`)
	return &session.Config{
		Model:  "perf-model",
		System: []session.SystemBlock{{Text: "你是压测基线用的助手。", Source: "agent"}},
		Tools: []session.ToolSpec{
			{Name: "read_file", Schema: schema}, {Name: "shell", Schema: schema},
			{Name: "grep", Schema: schema}, {Name: "list_dir", Schema: schema},
		},
		Policy: session.DefaultPolicy(),
	}
}

// perfMem 堆内存读数：先 runtime.GC() 再 runtime.ReadMemStats。
type perfMem struct{ alloc, inuse uint64 }

func perfReadMem() perfMem {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return perfMem{alloc: m.HeapAlloc, inuse: m.HeapInuse}
}

func perfMiB(b uint64) float64 { return float64(b) / (1 << 20) }

func perfSignedMiB(v int64) string { return fmt.Sprintf("%+.1f MiB", float64(v)/(1<<20)) }

func perfMS(d time.Duration) string { return fmt.Sprintf("%.2f ms", float64(d.Nanoseconds())/1e6) }

func perfMedian(ds []time.Duration) time.Duration {
	cp := append([]time.Duration(nil), ds...)
	slices.Sort(cp)
	return cp[len(cp)/2]
}

// perfRuns 各次耗时（跟在「中位」后面打印，便于看波动）。
func perfRuns(ds []time.Duration) string {
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = perfMS(d)
	}
	return "；各次 " + strings.Join(parts, " / ")
}

func perfMedianInt(vs []int64) int64 {
	cp := append([]int64(nil), vs...)
	slices.Sort(cp)
	return cp[len(cp)/2]
}

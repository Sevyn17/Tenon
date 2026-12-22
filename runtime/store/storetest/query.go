package storetest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/store"
)

func requirePreview(test *testing.T, database store.Store, id, want string) *store.Loaded {
	test.Helper()
	loaded, err := database.Load(test.Context(), id, nil)
	if err != nil || loaded.Preview != want {
		test.Fatalf("Load %s 预览应为 %q：%+v %v", id, want, loaded, err)
	}
	list, err := database.ListSessions(test.Context(), 0, 10)
	if err != nil || len(list) != 1 || list[0].ID != id || list[0].Preview != want {
		test.Fatalf("ListSessions %s 预览应为 %q：%+v %v", id, want, list, err)
	}
	return loaded
}

func testPreview(test *testing.T, database store.Store) {
	const id = "s"
	core := newCore()
	create(test, database, store.SessionMeta{Workdir: "w", ID: id}, core)
	if err := core.Inject(session.KindStatus, "不进入预览的状态", nil); err != nil {
		test.Fatal(err)
	}
	if err := core.Record(txt("你好"), nil); err != nil {
		test.Fatal(err)
	}
	length := commitAll(test, database, id, core, 0, func(checkpoint *store.Checkpoint) { checkpoint.Preview = "第一版" })
	requirePreview(test, database, id, "第一版")
	if err := core.Record(txt("再说"), nil); err != nil {
		test.Fatal(err)
	}
	length = commitAll(test, database, id, core, length, nil)
	requirePreview(test, database, id, "第一版")
	for _, step := range []struct {
		keep int
		want string
	}{{2, "你好"}, {1, ""}} {
		if err := core.Rewind(step.keep); err != nil {
			test.Fatal(err)
		}
		prefix := core.Snapshot()
		if err := database.Commit(test.Context(), store.Checkpoint{SessionID: id, ExpectLogLen: length,
			TruncateFrom: &step.keep, Header: prefix.Header, Preview: store.Preview(prefix.Entries)}); err != nil {
			test.Fatal(err)
		}
		stored := requirePreview(test, database, id, step.want)
		if stored.Snapshot.Header.LogLen != step.keep || stored.Snapshot.Header.LastEntryID != prefix.Header.LastEntryID {
			test.Fatalf("截断后应保留 %d 条：%+v", step.keep, stored.Snapshot.Header)
		}
		length = step.keep
	}
}

// testSessionQuery 可选的 SessionQueryStore（客户端改进 M7 协议T12）：文本命中标题与任一条用户消息、% _ 按字面、
// 按业务键、归档三种取值、分页游标、工作区。
func testSessionQuery(t *testing.T, st store.Store) {
	ctx := context.Background()
	qs, ok := st.(store.SessionQueryStore)
	if !ok {
		t.Skip("存储未实现可选的 SessionQueryStore")
	}
	ms, ok := st.(store.SessionMetaStore)
	if !ok {
		t.Skip("归档要 SessionMetaStore")
	}
	// mk 建会话并依次记下用户消息；会话之间隔 2ms，updated_at 各不相同（顺序确定）。
	mk := func(m store.SessionMeta, users ...string) {
		t.Helper()
		c := newCore()
		create(t, st, m, c)
		for _, u := range users {
			if err := c.Record(txt(u), nil); err != nil {
				t.Fatal(err)
			}
		}
		if len(users) > 0 {
			commitAll(t, st, m.ID, c, 0, nil)
		}
		time.Sleep(2 * time.Millisecond)
	}
	// 子会话关系由产品写在业务键里（docs/89 §会话关系）：这里用 collab.parent 演示按业务键过滤。
	child := json.RawMessage(`{"collab":{"parent":"p"}}`)
	top := []string{"collab.parent"}
	mk(store.SessionMeta{ID: "t1", Title: "Alpha 计划", Workdir: "w", AgentID: "main"}, "随便聊聊")
	mk(store.SessionMeta{ID: "m2", Workdir: "w", AgentID: "coder"}, "第一条", "第二条里有找到我")
	mk(store.SessionMeta{ID: "pct", Workdir: "w"}, "完成 100% 了")
	mk(store.SessionMeta{ID: "und", Workdir: "w"}, "a_b")
	mk(store.SessionMeta{ID: "plain", Workdir: "w"}, "abc 100 xyz")
	mk(store.SessionMeta{ID: "other", Workdir: "w2"}, "alpha 别的工作区")
	mk(store.SessionMeta{ID: "third", Workdir: "w3"}, "alpha 第三个工作区")
	mk(store.SessionMeta{ID: "arch", Title: "alpha 已归档", Workdir: "w"})
	mk(store.SessionMeta{ID: "p", Workdir: "w"})
	mk(store.SessionMeta{ID: "p/c1", Workdir: "w", Meta: child, AgentID: "main"}, "子任务 alpha")
	mk(store.SessionMeta{ID: "p/c2", Workdir: "w", Meta: child})
	if err := ms.UpdateSessionMeta(ctx, "arch", nil, map[string]any{store.MetaArchived: true}); err != nil {
		t.Fatal(err)
	}

	list := func(q store.SessionQuery) []store.SessionInfo {
		t.Helper()
		ls, err := qs.QuerySessions(ctx, q)
		if err != nil {
			t.Fatalf("%+v：%v", q, err)
		}
		return ls
	}
	ids := func(q store.SessionQuery) []string {
		t.Helper()
		var out []string
		for _, x := range list(q) {
			out = append(out, x.ID)
		}
		slices.Sort(out)
		return out
	}
	want := func(name string, q store.SessionQuery, w ...string) {
		t.Helper()
		slices.Sort(w)
		if got := ids(q); !slices.Equal(got, w) {
			t.Errorf("%s：%v，应为 %v", name, got, w)
		}
	}

	want("标题命中，ASCII 不分大小写；排除已归档、别的工作区、子会话", store.SessionQuery{Workdir: "w", ExcludeMeta: top, Text: "ALPHA"}, "t1")
	want("第二条用户消息命中", store.SessionQuery{Workdir: "w", Text: "找到我"}, "m2")
	want("% 按字面", store.SessionQuery{Workdir: "w", Text: "%"}, "pct")
	want("0% 按字面", store.SessionQuery{Workdir: "w", Text: "0%"}, "pct")
	want("_ 按字面", store.SessionQuery{Workdir: "w", Text: "_"}, "und")
	want(`\ 按字面`, store.SessionQuery{Workdir: "w", Text: `\`})
	want("不分工作区", store.SessionQuery{ExcludeMeta: top, Text: "alpha"}, "t1", "other", "third")
	want("parent 的直接子会话", store.SessionQuery{Meta: map[string]string{"collab.parent": "p"}}, "p/c1", "p/c2")
	want("parent 与文本", store.SessionQuery{Meta: map[string]string{"collab.parent": "p"}, Text: "alpha"}, "p/c1")
	// 按定义名（docs/72 B1）：与工作区、顶层、parent 叠加；行上带 AgentID。
	want("按定义名", store.SessionQuery{Agent: "main"}, "t1", "p/c1")
	want("按定义名只要顶层", store.SessionQuery{Agent: "main", ExcludeMeta: top}, "t1")
	want("按定义名与 parent", store.SessionQuery{Agent: "main", Meta: map[string]string{"collab.parent": "p"}}, "p/c1")
	want("按定义名与工作区", store.SessionQuery{Agent: "coder", Workdir: "w2"})
	if ls := list(store.SessionQuery{Agent: "coder"}); len(ls) != 1 || ls[0].AgentID != "coder" {
		t.Errorf("行应带 AgentID：%+v", ls)
	}
	// 按工作区稳定 id（Mortise docs/74 W4a）：与 Workspace 等价，可与定义名叠加。
	want("按工作区 id", store.SessionQuery{WorkspaceID: store.WorkspaceID("w2"), ExcludeMeta: top}, "other")
	want("按工作区 id 与定义名", store.SessionQuery{WorkspaceID: store.WorkspaceID("w"), Agent: "main", ExcludeMeta: top}, "t1")
	want("按不存在的工作区 id", store.SessionQuery{WorkspaceID: store.WorkspaceID("nope")})

	// 归档三种取值。
	want("只看已归档", store.SessionQuery{Workdir: "w", ExcludeMeta: top, Archived: store.ArchivedOnly}, "arch")
	excl := ids(store.SessionQuery{Workdir: "w", ExcludeMeta: top})
	incl := ids(store.SessionQuery{Workdir: "w", ExcludeMeta: top, Archived: store.ArchivedInclude})
	if slices.Contains(excl, "arch") || !slices.Contains(incl, "arch") || len(incl) != len(excl)+1 {
		t.Errorf("缺省排除已归档、include 都要：%v / %v", excl, incl)
	}
	if ls := list(store.SessionQuery{Workdir: "w", Archived: store.ArchivedOnly}); len(ls) != 1 || !store.ArchivedOf(ls[0].Meta) {
		t.Errorf("已归档的行带 archived 业务键：%+v", ls)
	}
	// 旧方法不看归档（与升级前一致；appapi 在存储实现了 SessionQueryStore 时改走 QuerySessions）。
	if ls, _ := st.ListSessionsIn(ctx, "w", 0, 50); !slices.ContainsFunc(ls, func(x store.SessionInfo) bool { return x.ID == "arch" }) {
		t.Errorf("ListSessionsIn 不应按归档过滤：%+v", ls)
	}
	// 恢复后回到缺省列表。
	if err := ms.UpdateSessionMeta(ctx, "arch", nil, map[string]any{store.MetaArchived: nil}); err != nil {
		t.Fatal(err)
	}
	if got := ids(store.SessionQuery{Workdir: "w", ExcludeMeta: top}); !slices.Contains(got, "arch") {
		t.Errorf("恢复后缺省列表应有 arch：%v", got)
	}

	// 分页：按 updated_at 倒序，游标是上一页最后一行的 updated_at，拼起来等于一次取全。
	all := list(store.SessionQuery{Workdir: "w", ExcludeMeta: top, Limit: 50})
	var paged []store.SessionInfo
	var before int64
	for range 20 {
		pg := list(store.SessionQuery{Workdir: "w", ExcludeMeta: top, Limit: 2, Before: before})
		paged = append(paged, pg...)
		if len(pg) < 2 {
			break
		}
		before = pg[len(pg)-1].UpdatedAt
	}
	same := len(all) == len(paged) && len(all) == 7
	for i := 0; same && i < len(all); i++ {
		same = all[i].ID == paged[i].ID
	}
	if !same {
		t.Errorf("分页拼起来应等于一次取全（7 条）：%v / %v", infoIDs(all), infoIDs(paged))
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].UpdatedAt < all[i].UpdatedAt {
			t.Errorf("应按 updated_at 倒序：%v", all)
		}
	}
	// 分页同样适用于文本搜索。
	if pg := list(store.SessionQuery{ExcludeMeta: top, Text: "alpha", Limit: 2}); len(pg) != 2 ||
		len(list(store.SessionQuery{ExcludeMeta: top, Text: "alpha", Limit: 2, Before: pg[1].UpdatedAt})) != 2 {
		t.Errorf("文本搜索分页：%v", infoIDs(pg))
	}
}

func infoIDs(ls []store.SessionInfo) []string {
	out := make([]string, len(ls))
	for i, x := range ls {
		out[i] = x.ID
	}
	return out
}

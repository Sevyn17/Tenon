package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/appapi/wire"
)

// session.update：改标题、置顶；session.updated 持久事件与 sessions.changed；不改列表顺序。
func TestV2UpdateTitlePin(t *testing.T) {
	app := newApp(t)
	for _, id := range []string{"a", "b"} {
		if _, e := call2(t, app, "session.create", `{"session":"`+id+`"}`); e != nil {
			t.Fatal(e)
		}
	}
	c := app.NewConn(context.Background(), LocalPrincipal)
	defer c.Close()
	if err := c.Subscribe(context.Background(), wire.SubscribeArgs{Session: "a"}); err != nil {
		t.Fatal(err)
	}
	waitKind(t, c, wire.EvSynced)

	out, e := call2(t, app, "session.update", `{"session":"a","title":"  我的会话  ","pinned":true}`)
	if e != nil {
		t.Fatal(e)
	}
	snap := out.(wire.SessionSnapshot)
	if snap.Title != "我的会话" || !snap.Pinned {
		t.Fatalf("快照：%+v", snap)
	}
	// session.updated（订阅）与 sessions.changed（连接级）先后不定：两个都等到为止。
	var up *wire.Envelope
	var ch *wire.SessionsChanged
	for up == nil || ch == nil {
		evs := waitKind(t, c, map[bool]string{true: wire.EvSessionUpdated, false: wire.EvSessionsChanged}[up == nil])
		for i := range evs {
			switch d := evs[i].Data.(type) {
			case wire.SessionUpdated:
				up = &evs[i]
			case wire.SessionsChanged:
				ch = &d
			}
		}
	}
	if d := up.Data.(wire.SessionUpdated); d.Title != "我的会话" || !d.Pinned || up.Cursor == 0 || up.Cursor != snap.Cursor {
		t.Fatalf("session.updated：%+v（快照 cursor %d）", up, snap.Cursor)
	}
	if ch.ID != "a" || ch.Title != "我的会话" || !ch.Pinned || ch.UpdatedAt != 0 {
		t.Fatalf("sessions.changed：%+v", ch)
	}

	list, _ := call2(t, app, "sessions.list", `{}`)
	items := list.(wire.ListResult).Items
	if len(items) != 2 || items[0].ID != "b" || !items[1].Pinned {
		t.Fatalf("改标题不应改顺序，行带 pinned：%+v", items)
	}
	pinned, _ := call2(t, app, "sessions.list", `{"pinned":true}`)
	if p := pinned.(wire.ListResult).Items; len(p) != 1 || p[0].ID != "a" {
		t.Fatalf("置顶列表：%+v", p)
	}

	if _, e := call2(t, app, "session.update", `{"session":"a","pinned":false}`); e != nil {
		t.Fatal(e)
	}
	if p, _ := call2(t, app, "sessions.list", `{"pinned":true}`); len(p.(wire.ListResult).Items) != 0 {
		t.Fatalf("取消置顶后：%+v", p)
	}
	if s, _ := call2(t, app, "session.get", `{"session":"a"}`); s.(wire.SessionSnapshot).Title != "我的会话" {
		t.Fatal("只改 pinned 不应动标题")
	}

	_, e = call2(t, app, "session.update", `{"session":"a","title":"x\ny"}`)
	wantCode(t, e, wire.CodeInvalid, "")
	_, e = call2(t, app, "session.update", `{"session":"none","title":"x"}`)
	wantCode(t, e, wire.CodeNotFound, "")
}

// session.delete：只删这一个会话（内核不认父子关系，连带删除由产品订阅事件做，docs/89 §会话关系）；
// 订阅方收到 session.closed {deleted}，列表收到 sessions.changed {deleted}；别的会话与分叉不受影响；重删 not_found。
func TestV2Delete(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"d"}`); e != nil {
		t.Fatal(e)
	}
	sendWait(t, app, "d", "hi", "c1")
	if _, err := app.Host().Create(context.Background(), "d-other", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, e := call2(t, app, "session.fork", `{"session":"d","to":"d-fork"}`); e != nil {
		t.Fatal(e)
	}
	c := app.NewConn(context.Background(), LocalPrincipal)
	defer c.Close()
	if err := c.Subscribe(context.Background(), wire.SubscribeArgs{Session: "d"}); err != nil {
		t.Fatal(err)
	}
	waitKind(t, c, wire.EvSynced)
	if _, e := call2(t, app, "session.delete", `{"session":"d"}`); e != nil {
		t.Fatal(e)
	}
	got := waitKind(t, c, wire.EvSessionClosed)
	if d := got[len(got)-1].Data.(wire.SessionClosed); d.Reason != "deleted" {
		t.Fatalf("session.closed：%+v", d)
	}
	deleted := map[string]bool{}
	note := func(evs []wire.Envelope) {
		for _, e := range evs {
			if d, ok := e.Data.(wire.SessionsChanged); ok && d.Deleted {
				deleted[d.ID] = true
			}
		}
	}
	note(got)
	for !deleted["d"] {
		note(waitKind(t, c, wire.EvSessionsChanged))
	}
	_, e := call2(t, app, "session.get", `{"session":"d"}`)
	wantCode(t, e, wire.CodeNotFound, "")
	if _, ok := app.Host().Get("d"); ok {
		t.Fatal("d 应已关闭")
	}
	for _, id := range []string{"d-other", "d-fork"} {
		if _, e := call2(t, app, "session.get", `{"session":"`+id+`"}`); e != nil {
			t.Fatalf("%s 不应删：%v", id, e)
		}
	}
	_, e = call2(t, app, "session.delete", `{"session":"d"}`)
	wantCode(t, e, wire.CodeNotFound, "")
}

type fakeModels struct{}

func (fakeModels) List() wire.ModelsListResult {
	return wire.ModelsListResult{Default: "m", Models: []wire.ModelInfo{{ID: "m", Provider: "p", Available: true}, {ID: "p/big", Provider: "p", Available: true}}}
}

func (fakeModels) Check(id string) error {
	if id == "m" || id == "p/big" {
		return nil
	}
	return errors.New("目录里没有")
}

// session.settings {model}：校验、落库、settings_changed 带 model、快照带 model。
func TestV2SwitchModel(t *testing.T) {
	app := newApp(t)
	_, e := call2(t, app, "models.list", `{}`)
	wantCode(t, e, wire.CodeUnsupported, "")
	app.o.Models = fakeModels{}
	if _, e := call2(t, app, "session.create", `{"session":"m1"}`); e != nil {
		t.Fatal(e)
	}
	out, e := call2(t, app, "models.list", `{}`)
	if e != nil || len(out.(wire.ModelsListResult).Models) != 2 {
		t.Fatalf("models.list：%v %v", out, e)
	}
	c := app.NewConn(context.Background(), LocalPrincipal)
	defer c.Close()
	if err := c.Subscribe(context.Background(), wire.SubscribeArgs{Session: "m1"}); err != nil {
		t.Fatal(err)
	}
	waitKind(t, c, wire.EvSynced)
	_, e = call2(t, app, "session.settings", `{"session":"m1","model":"nope"}`)
	wantCode(t, e, wire.CodeInvalid, "")
	r, e := call2(t, app, "session.settings", `{"session":"m1","model":"p/big"}`)
	if e != nil || r.(wire.SettingsResult).Settings.Model != "p/big" || !r.(wire.SettingsResult).Committed {
		t.Fatalf("settings：%+v %v", r, e)
	}
	got := waitKind(t, c, wire.EvSettingsChanged)
	if d := got[len(got)-1].Data.(wire.SettingsChanged); d.Settings.Model != "p/big" {
		t.Fatalf("settings_changed：%+v", d)
	}
	snap, _ := call2(t, app, "session.get", `{"session":"m1"}`)
	if snap.(wire.SessionSnapshot).Settings.Model != "p/big" {
		t.Fatalf("快照：%+v", snap.(wire.SessionSnapshot).Settings)
	}
	sendWait(t, app, "m1", "hi", "c1") // 换了模型后照常能跑回合（fakeModel 不看别名）
}

// session.settings {reasoning}：取值校验、落库、settings_changed 与快照带上、"" 清回厂商缺省、不动模型。
func TestV2Reasoning(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"r1"}`); e != nil {
		t.Fatal(e)
	}
	c := app.NewConn(context.Background(), LocalPrincipal)
	defer c.Close()
	if err := c.Subscribe(context.Background(), wire.SubscribeArgs{Session: "r1"}); err != nil {
		t.Fatal(err)
	}
	waitKind(t, c, wire.EvSynced)
	_, e := call2(t, app, "session.settings", `{"session":"r1","reasoning":"max"}`)
	wantCode(t, e, wire.CodeInvalid, "")
	r, e := call2(t, app, "session.settings", `{"session":"r1","reasoning":"high"}`)
	if e != nil || r.(wire.SettingsResult).Settings.Reasoning != "high" || !r.(wire.SettingsResult).Committed {
		t.Fatalf("settings：%+v %v", r, e)
	}
	got := waitKind(t, c, wire.EvSettingsChanged)
	if d := got[len(got)-1].Data.(wire.SettingsChanged); d.Settings.Reasoning != "high" {
		t.Fatalf("settings_changed：%+v", d)
	}
	snap, _ := call2(t, app, "session.get", `{"session":"r1"}`)
	if st := snap.(wire.SessionSnapshot).Settings; st.Reasoning != "high" {
		t.Fatalf("快照：%+v", st)
	}
	model := snap.(wire.SessionSnapshot).Settings.Model
	if _, e := call2(t, app, "session.settings", `{"session":"r1","reasoning":""}`); e != nil {
		t.Fatal(e)
	}
	snap, _ = call2(t, app, "session.get", `{"session":"r1"}`)
	if st := snap.(wire.SessionSnapshot).Settings; st.Reasoning != "" || st.Model != model {
		t.Fatalf("清空后：%+v", st)
	}
	sendWait(t, app, "r1", "hi", "c1")
}

// feedback.set / list：打分、改分、撤销；按连接身份记 by；不改列表顺序；随会话删除。
func TestV2Feedback(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"f"}`); e != nil {
		t.Fatal(e)
	}
	c := app.NewConn(context.Background(), wire.Principal{ID: "alice", Role: wire.RoleOperator})
	defer c.Close()
	callC := func(cmd, args string) (any, error) { return c.Call(context.Background(), cmd, json.RawMessage(args)) }
	if _, err := callC("feedback.set", `{"session":"f","entry":"e1","vote":"up"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := callC("feedback.set", `{"session":"f","entry":"e2","vote":"down","note":"答非所问"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := callC("feedback.set", `{"session":"f","entry":"e1","vote":"down"}`); err != nil {
		t.Fatal(err)
	}
	out, _ := call2(t, app, "feedback.list", `{"session":"f"}`)
	items := out.(wire.FeedbackListResult).Items
	byEntry := map[string]wire.Feedback{}
	for _, f := range items {
		byEntry[f.Entry] = f
	}
	if len(items) != 2 || byEntry["e1"].Vote != "down" || byEntry["e2"].Note != "答非所问" || byEntry["e2"].By != "alice" || items[0].At > items[1].At {
		t.Fatalf("列表：%+v", items)
	}
	if _, err := callC("feedback.set", `{"session":"f","entry":"e1","vote":""}`); err != nil {
		t.Fatal(err)
	}
	out, _ = call2(t, app, "feedback.list", `{"session":"f"}`)
	if len(out.(wire.FeedbackListResult).Items) != 1 {
		t.Fatalf("撤销后：%+v", out)
	}
	if _, err := callC("feedback.set", `{"session":"f","entry":"e1","vote":"meh"}`); AsError(err).Code != wire.CodeInvalid {
		t.Fatalf("非法 vote：%v", err)
	}
	if _, err := callC("feedback.set", `{"session":"none","entry":"e1","vote":"up"}`); AsError(err).Code != wire.CodeNotFound {
		t.Fatalf("会话不存在：%v", err)
	}
	v := app.NewConn(context.Background(), wire.Principal{ID: "v", Role: wire.RoleViewer})
	defer v.Close()
	if _, err := v.Call(context.Background(), "feedback.set", json.RawMessage(`{"session":"f","entry":"e1","vote":"up"}`)); AsError(err).Code != wire.CodeForbidden {
		t.Fatalf("viewer 不能打分：%v", err)
	}
	if _, err := v.Call(context.Background(), "feedback.list", json.RawMessage(`{"session":"f"}`)); err != nil {
		t.Fatalf("viewer 能看：%v", err)
	}
}

// session.followups：取最后结束回合的输入与回答，结果按回合缓存；未装配 unsupported。
func TestV2Followups(t *testing.T) {
	app := newApp(t)
	_, e := call2(t, app, "session.followups", `{"session":"x"}`)
	wantCode(t, e, wire.CodeUnsupported, "")
	calls := 0
	var gotIn, gotAns string
	app.o.Followups = func(_ context.Context, model, input, answer string) ([]string, error) {
		calls++
		gotIn, gotAns = input, answer
		return []string{"再说说 " + input}, nil
	}
	if _, e := call2(t, app, "session.create", `{"session":"fu"}`); e != nil {
		t.Fatal(e)
	}
	out, e := call2(t, app, "session.followups", `{"session":"fu"}`)
	if e != nil || len(out.(wire.FollowupsResult).Items) != 0 || calls != 0 {
		t.Fatalf("空会话：%+v %v", out, e)
	}
	sendWait(t, app, "fu", "天气", "c1")
	out, e = call2(t, app, "session.followups", `{"session":"fu"}`)
	r := out.(wire.FollowupsResult)
	if e != nil || r.Turn != 1 || len(r.Items) != 1 || r.Items[0] != "再说说 天气" || gotIn != "天气" || gotAns != "re:天气" {
		t.Fatalf("结果：%+v %v in=%q ans=%q", r, e, gotIn, gotAns)
	}
	if _, e := call2(t, app, "session.followups", `{"session":"fu","turn":1}`); e != nil || calls != 1 {
		t.Fatalf("同一回合应走缓存：calls=%d %v", calls, e)
	}
	sendWait(t, app, "fu", "明天", "c2")
	out, _ = call2(t, app, "session.followups", `{"session":"fu"}`)
	if r := out.(wire.FollowupsResult); r.Turn != 2 || calls != 2 || r.Items[0] != "再说说 明天" {
		t.Fatalf("新回合：%+v calls=%d", r, calls)
	}
}

func TestV2FollowupsCacheIdentity(test *testing.T) {
	for _, change := range []string{"rewind", "recreate", "sameContent", "model"} {
		test.Run(change, func(test *testing.T) {
			app := newApp(test)
			app.o.Models = fakeModels{}
			calls := 0
			app.o.Followups = func(_ context.Context, model, input, answer string) ([]string, error) {
				calls++
				return []string{model + ":" + input + ":" + answer}, nil
			}
			run := func(method, args string) {
				test.Helper()
				if _, err := call2(test, app, method, args); err != nil {
					test.Fatal(err)
				}
			}
			check := func(want string, wantCalls int) []string {
				test.Helper()
				got, err := app.SessionFollowups(test.Context(), wire.FollowupsArgs{Session: "fu"})
				if err != nil || got.Turn != 1 || len(got.Items) != 1 || got.Items[0] != want || calls != wantCalls {
					test.Fatalf("got %+v calls=%d err=%v; want %q calls=%d", got, calls, err, want, wantCalls)
				}
				return got.Items
			}
			run("session.create", `{"session":"fu"}`)
			sendWait(test, app, "fu", "old", "c1")
			check("m:old:re:old", 1)
			want := "m:new:re:new"
			switch change {
			case "rewind":
				run("session.rewind", `{"session":"fu","to_turn":1}`)
				sendWait(test, app, "fu", "new", "c2")
			case "recreate", "sameContent":
				run("session.delete", `{"session":"fu"}`)
				run("session.create", `{"session":"fu"}`)
				if change == "sameContent" {
					want = "m:old:re:old"
					sendWait(test, app, "fu", "old", "c2")
				} else {
					sendWait(test, app, "fu", "new", "c2")
				}
			case "model":
				run("session.settings", `{"session":"fu","model":"p/big"}`)
				want = "p/big:old:re:old"
			}
			check(want, 2)[0] = "changed after miss"
			check(want, 2)[0] = "changed after hit"
			check(want, 2)
		})
	}
}

func TestV2FollowupsDiscardLateResponse(test *testing.T) {
	app := newApp(test)
	if _, err := call2(test, app, "session.create", `{"session":"fu"}`); err != nil {
		test.Fatal(err)
	}
	sendWait(test, app, "fu", "old", "c1")
	args := wire.FollowupsArgs{Session: "fu"}
	calls := 0
	checkNew := func() {
		test.Helper()
		got, err := app.SessionFollowups(test.Context(), args)
		if err != nil || len(got.Items) != 1 || got.Items[0] != "new" || calls != 2 {
			test.Fatalf("new result: %+v calls=%d err=%v", got, calls, err)
		}
	}
	app.o.Followups = func(_ context.Context, _, input, _ string) ([]string, error) {
		calls++
		if calls == 1 {
			if _, err := call2(test, app, "session.rewind", `{"session":"fu","to_turn":1}`); err != nil {
				test.Fatal(err)
			}
			sendWait(test, app, "fu", "new", "c2")
			checkNew()
		}
		return []string{input}, nil
	}
	got, err := app.SessionFollowups(test.Context(), args)
	if err != nil || len(got.Items) != 0 {
		test.Errorf("late result: %+v err=%v", got, err)
	}
	checkNew()
}

// session.update {meta}：只能写 ui.*（存进 bizMeta.ui），null 删键；非 ui. 键、超限被拒；sessions.list 与快照带上。
func TestV2UpdateUIMeta(t *testing.T) {
	app := newApp(t)
	if _, e := call2(t, app, "session.create", `{"session":"a"}`); e != nil {
		t.Fatal(e)
	}
	uiOf := func(meta any) map[string]any {
		b, _ := json.Marshal(meta)
		var m struct {
			UI map[string]any `json:"ui"`
		}
		_ = json.Unmarshal(b, &m)
		return m.UI
	}
	out, e := call2(t, app, "session.update", `{"session":"a","meta":{"ui.order":1.5,"ui.note":"x"}}`)
	if e != nil {
		t.Fatal(e)
	}
	if ui := uiOf(out.(wire.SessionSnapshot).Meta); ui["order"] != 1.5 || ui["note"] != "x" {
		t.Fatalf("快照 ui：%+v", ui)
	}
	list, _ := call2(t, app, "sessions.list", `{}`)
	items := list.(wire.ListResult).Items
	if len(items) != 1 || uiOf(items[0].Meta)["order"] != 1.5 {
		t.Fatalf("列表应带 ui.order：%+v", items)
	}
	// 按点分路径过滤同口径
	if f, _ := call2(t, app, "sessions.list", `{"meta":{"ui.order":"1.5"}}`); len(f.(wire.ListResult).Items) != 1 {
		t.Fatalf("按 ui.order 过滤：%+v", f)
	}
	// 改一个键不动另一个；null 删除
	if _, e := call2(t, app, "session.update", `{"session":"a","meta":{"ui.order":null}}`); e != nil {
		t.Fatal(e)
	}
	s, _ := call2(t, app, "session.get", `{"session":"a"}`)
	if ui := uiOf(s.(wire.SessionSnapshot).Meta); ui["note"] != "x" || ui["order"] != nil {
		t.Fatalf("删 order 后：%+v", ui)
	}
	if _, e := call2(t, app, "session.update", `{"session":"a","meta":{"ui.note":null}}`); e != nil {
		t.Fatal(e)
	}
	s, _ = call2(t, app, "session.get", `{"session":"a"}`)
	if b, _ := json.Marshal(s.(wire.SessionSnapshot).Meta); strings.Contains(string(b), `"ui"`) {
		t.Fatalf("ui 清空后应删掉整个对象：%s", b)
	}
	// 只许 ui.<名字>
	for _, bad := range []string{
		`{"pinned":true}`, `{"archived":true}`, `{"collab.parent":"x"}`, `{"fork":{}}`, `{"review":true}`, `{"feedback":{}}`,
		`{"ui":{"order":1}}`, `{"ui.":1}`, `{"ui.a.b":1}`, `{"ui.a b":1}`, `{"UI.order":1}`,
		`{"ui.` + strings.Repeat("k", 65) + `":1}`,
		`{"ui.big":"` + strings.Repeat("x", 4<<10) + `"}`,
	} {
		_, e := call2(t, app, "session.update", `{"session":"a","meta":`+bad+`}`)
		wantCode(t, e, wire.CodeInvalid, "")
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = `"ui.k` + strconv.Itoa(i) + `":1`
	}
	_, e = call2(t, app, "session.update", `{"session":"a","meta":{`+strings.Join(many, ",")+`}}`)
	wantCode(t, e, wire.CodeInvalid, "")
	// 合计上限：分几次写满 16 KiB 之后再写被拒
	for i := 0; i < 4; i++ {
		if _, e := call2(t, app, "session.update", `{"session":"a","meta":{"ui.v`+strconv.Itoa(i)+`":"`+strings.Repeat("y", 4000)+`"}}`); e != nil {
			t.Fatalf("第 %d 次：%v", i, e)
		}
	}
	_, e = call2(t, app, "session.update", `{"session":"a","meta":{"ui.v4":"`+strings.Repeat("y", 4000)+`"}}`)
	wantCode(t, e, wire.CodeInvalid, "")
	// 被拒的请求不改别的字段
	if s, _ := call2(t, app, "session.get", `{"session":"a"}`); s.(wire.SessionSnapshot).Pinned {
		t.Fatal("被拒的 meta 不应置顶")
	}
	_, e = call2(t, app, "session.update", `{"session":"none","meta":{"ui.order":1}}`)
	wantCode(t, e, wire.CodeNotFound, "")
	// viewer 不能改
	v := app.NewConn(context.Background(), wire.Principal{ID: "v", Role: wire.RoleViewer})
	defer v.Close()
	if _, err := v.Call(context.Background(), "session.update", json.RawMessage(`{"session":"a","meta":{"ui.order":1}}`)); AsError(err).Code != wire.CodeForbidden {
		t.Fatalf("viewer：%v", err)
	}
}

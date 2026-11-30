package host_test

// T0 测试网（Mortise docs/89 T0、K5 验收）：信封投递的外部可观察行为，只经 host 的导出接口
// （Deliver / DeliverRemote / Create / Get）。已有的包内测试（t3_test.go TestDeliverAgentCreatesAndReusesKey、
// TestGuardContactAndHop）走了未导出的 deliverQueued / open；K5 把 agent: 解析迁出内核后，这里的断言应原样成立
// （届时由地址解析钩子提供 agent: 行为，用例改为经产品装配跑）。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Sevyn17/tenon/runtime/host"
	"github.com/Sevyn17/tenon/runtime/mail"
	"github.com/Sevyn17/tenon/runtime/store"
)

func human(id string) mail.Address { return mail.Address{Kind: mail.AddrHuman, ID: id} }

// userTexts 会话已提交历史里的用户消息文本。
func userTexts(t *testing.T, r *t0Rig, id string) []string {
	t.Helper()
	l, err := r.db.Load(context.Background(), id, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range l.Snapshot.Entries {
		if e.Item.User == nil {
			continue
		}
		s := ""
		for _, p := range e.Item.User.Content {
			s += p.Text
		}
		out = append(out, bodyOf(s))
	}
	return out
}

// bodyOf 去掉投递时包的 <msg ...>…</msg> 外壳（外壳格式是渲染细节，不在 T0 锁定范围内）。
func bodyOf(s string) string {
	if strings.HasPrefix(s, "<msg") && strings.HasSuffix(s, "</msg>") {
		if i := strings.Index(s, ">"); i >= 0 {
			return s[i+1 : len(s)-len("</msg>")]
		}
	}
	return s
}

func waitIdle(t *testing.T, r *t0Rig, id string) {
	t.Helper()
	hd, ok := r.h.Get(id)
	if !ok {
		t.Fatalf("会话 %s 应已打开", id)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// session: 地址直接送达已有会话，开一个回合；不存在的会话报 ErrSessionNotFound，不建会话。
func TestT0DeliverSessionAddress(t *testing.T) {
	r := newT0Rig(t)
	ctx := context.Background()
	if _, err := r.h.Create(ctx, "s1", "", nil); err != nil {
		t.Fatal(err)
	}
	env := mail.Envelope{From: human(""), To: mail.Address{Kind: mail.AddrSession, ID: "s1"}, Body: "你好"}
	env.From.ID = "local"
	// 本机创建的会话 Creator 为空：任何本机 human 都可投。
	if err := r.h.Deliver(ctx, env); err != nil {
		t.Fatalf("session: 投递：%v", err)
	}
	waitIdle(t, r, "s1")
	if got := userTexts(t, r, "s1"); len(got) != 1 || got[0] != "你好" {
		t.Fatalf("会话应收到信并开回合：%v", got)
	}
	env.To.ID = "ghost"
	if err := r.h.Deliver(ctx, env); !errors.Is(err, host.ErrSessionNotFound) {
		t.Fatalf("不存在的会话应报 ErrSessionNotFound：%v", err)
	}
	if ok, _ := r.db.Exists(ctx, "ghost"); ok {
		t.Fatal("session: 投递不应建会话")
	}
}

// agent: + Key：同（定义, 发送者, Key）两次落到同一会话；换 Key 或换发送者是另一个会话。
func TestT0DeliverAgentKeyFindsOrCreates(t *testing.T) {
	r := newT0Rig(t)
	ctx := context.Background()
	send := func(from, key, body string) string {
		t.Helper()
		env := mail.Envelope{From: human(from), To: mail.Address{Kind: mail.AddrAgent, ID: "worker"}, Key: key, Body: body}
		if err := r.h.Deliver(ctx, env); err != nil {
			t.Fatalf("Deliver(%s,%s)：%v", from, key, err)
		}
		id, err := r.db.FindSessionByKey(ctx, "worker", from, key)
		if err != nil {
			t.Fatalf("FindSessionByKey(%s,%s)：%v", from, key, err)
		}
		waitIdle(t, r, id)
		return id
	}
	a := send("u1", "k1", "一")
	b := send("u1", "k1", "二")
	if a != b {
		t.Fatalf("同 Key 两次应落到同一会话：%s / %s", a, b)
	}
	if got := userTexts(t, r, a); len(got) != 2 || got[0] != "一" || got[1] != "二" {
		t.Fatalf("同一会话应收到两封信：%v", got)
	}
	if c := send("u1", "k2", "三"); c == a {
		t.Fatal("换 Key 应是另一个会话")
	}
	if d := send("u2", "k1", "四"); d == a {
		t.Fatal("换发送者应是另一个会话")
	}
	l, err := r.db.Load(ctx, a, nil)
	if err != nil || l.Meta.AgentID != "worker" || l.Meta.Creator != "u1" || l.Meta.SessionKey != "k1" {
		t.Fatalf("会话行：%+v %v", l, err)
	}
}

// 联系名单：会话有创建者时，别的 human 投递被拒（ErrNotAllowed），信不进会话。
func TestT0DeliverContactDenied(t *testing.T) {
	r := newT0Rig(t)
	ctx := context.Background()
	env := mail.Envelope{From: human("u1"), To: mail.Address{Kind: mail.AddrAgent, ID: "worker"}, Key: "k", Body: "建"}
	if err := r.h.Deliver(ctx, env); err != nil {
		t.Fatal(err)
	}
	id, err := r.db.FindSessionByKey(ctx, "worker", "u1", "k")
	if err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r, id)
	to := mail.Address{Kind: mail.AddrSession, ID: id}
	if err := r.h.Deliver(ctx, mail.Envelope{From: human("u2"), To: to, Body: "冒充"}); !errors.Is(err, host.ErrNotAllowed) {
		t.Fatalf("非创建者应被拒：%v", err)
	}
	if err := r.h.Deliver(ctx, mail.Envelope{From: human("u1"), To: to, Body: "本人"}); err != nil {
		t.Fatalf("创建者应放行：%v", err)
	}
	waitIdle(t, r, id)
	for _, s := range userTexts(t, r, id) {
		if s == "冒充" {
			t.Fatal("被拒的信不应进会话")
		}
	}
	// 会话（非回信）直投别人的会话：拒绝。
	if err := r.h.Deliver(ctx, mail.Envelope{From: mail.Address{Kind: mail.AddrSession, ID: "other"}, To: to, Body: "x"}); !errors.Is(err, host.ErrNotAllowed) {
		t.Fatalf("session 直投应被拒：%v", err)
	}
}

// 跳数上限：沿链保留跳数的入口（DeliverRemote）带满跳数时截断，报 ErrTooManyHops，不建会话、不投信；
// 本机入口 Deliver 忽略调用方给的跳数（从 0 起算）。
func TestT0DeliverHopLimit(t *testing.T) {
	r := newT0Rig(t)
	ctx := context.Background()
	if _, err := r.h.Create(ctx, "s1", "", nil); err != nil {
		t.Fatal(err)
	}
	from := mail.Address{Kind: mail.AddrAgent, ID: "peer"}
	err := r.h.DeliverRemote(ctx, mail.Envelope{From: from, To: mail.Address{Kind: mail.AddrAgent, ID: "worker"}, Key: "k", Body: "x", Hop: host.MaxHop})
	if !errors.Is(err, host.ErrTooManyHops) {
		t.Fatalf("满跳数应截断：%v", err)
	}
	if _, err := r.db.FindSessionByKey(ctx, "worker", "", "k"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("截断时不应建会话：%v", err)
	}
	r.h.MaxHop = 2
	err = r.h.DeliverRemote(ctx, mail.Envelope{From: from, To: mail.Address{Kind: mail.AddrSession, ID: "s1"}, Kind: mail.KindNotify, Body: "y", Hop: 2})
	if !errors.Is(err, host.ErrTooManyHops) {
		t.Fatalf("宿主调小的上限应生效：%v", err)
	}
	// 本机入口：调用方传的 hop 被忽略。
	if err := r.h.Deliver(ctx, mail.Envelope{From: human("local"), To: mail.Address{Kind: mail.AddrSession, ID: "s1"}, Body: "z", Hop: 99}); err != nil {
		t.Fatalf("Deliver 应从 0 起算跳数：%v", err)
	}
	waitIdle(t, r, "s1")
	if got := userTexts(t, r, "s1"); len(got) != 1 || got[0] != "z" {
		t.Fatalf("只应收到本机那封：%v", got)
	}
}

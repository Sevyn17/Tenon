package agent

import (
	"encoding/json"
	"testing"

	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/store"
)

// 会话行（定义名与哈希、创建者、会话键、meta、使用配置）要落到 Ctx 上：
// 组件只看 Ctx 就能知道这次调用发生在哪个会话、谁触发、按哪份配置。
func TestBindCtx(t *testing.T) {
	a := &Agent{SessionID: "s1", Ctx: callctx.New(callctx.Options{Tenant: "local", SessionID: "s1"})}
	a.bindCtx(store.SessionMeta{
		ID: "s1", AgentID: "support", ConfigRef: "deadbeef", Creator: "u42",
		SessionKey: "ticket-1",
		Meta:       json.RawMessage(`{"shop":"s9"}`),
		UseConfig:  json.RawMessage(`{"memory":{"store":"memlib"}}`),
	})
	s := a.Ctx.Session()
	if s.Definition != "support" || s.Hash != "deadbeef" || s.Creator != "u42" || s.Key != "ticket-1" {
		t.Fatalf("Session = %+v", s)
	}
	if m := a.Ctx.Meta(); m["shop"] != "s9" {
		t.Fatalf("Meta = %v", m)
	}
	if _, ok := a.Ctx.Use("memory"); !ok {
		t.Fatal("缺 memory 使用配置")
	}
	// 没配 Ctx 时按会话 id 兜底，工具不会拿到 nil。
	bare := &Agent{SessionID: "s2"}
	if k := bare.toolCtx(); k == nil || k.SessionID() != "s2" {
		t.Fatalf("toolCtx = %+v", bare.toolCtx())
	}
	// 也不会 panic。
	nilCtx := &Agent{SessionID: "s3"}
	nilCtx.bindCtx(store.SessionMeta{Workdir: "w", ID: "s3"})
}

package agent

// 会话配置的组件部分（Mortise docs/89 K4）：内核不算配置链，Resolver 给的 Use 原样存成 use_config。

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Sevyn17/tenon/runtime/callctx"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
	"github.com/Sevyn17/tenon/runtime/store"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// useAgent 造一个能落库的会话执行体（工具管理器必需，这里不装工具）。
func useAgent(t *testing.T, db store.Store, cfg *sessioncfg.Config) *Agent {
	t.Helper()
	a := &Agent{
		Model: fakeModel{}, Store: db, Workdir: "w", SessionID: "s1",
		Ctx: callctx.New(callctx.Options{Tenant: store.Tenant, SessionID: "s1"}),
		Cfg: cfg,
	}
	a.Hub = toolhub.New(toolhub.Options{Store: ToolStore{DB: db}, OnSpan: a.HubSpan})
	return a
}

// 新会话把配置里的 Use 原样存进 use_config（不补缺省、不叠层、不校验），组件经 Ctx 读到同一份；重开沿用库里那份。
func TestOpenAsStoresConfigUseVerbatim(t *testing.T) {
	db := tempStore(t)
	a := useAgent(t, db, &sessioncfg.Config{Name: "support", Use: map[string]map[string]any{
		"memory": {"store": "memlib", "top": 3},
	}})
	if _, err := a.OpenAs(context.Background(), testCfg(), store.SessionMeta{Workdir: "w", Creator: "u42"}); err != nil {
		t.Fatalf("OpenAs: %v", err)
	}
	l, err := db.Load(context.Background(), "s1", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	var got map[string]map[string]any
	if err := json.Unmarshal(l.Meta.UseConfig, &got); err != nil {
		t.Fatalf("use_config 不是 JSON 对象：%v（%s）", err, l.Meta.UseConfig)
	}
	if len(got) != 1 || len(got["memory"]) != 2 || got["memory"]["store"] != "memlib" || got["memory"]["top"] != float64(3) {
		t.Fatalf("use_config 应原样等于配置的 Use：%v", got)
	}
	var use struct {
		Store string `json:"store"`
		Top   int    `json:"top"`
	}
	if err := a.Ctx.Config("memory", &use); err != nil || use.Store != "memlib" || use.Top != 3 {
		t.Fatalf("Ctx.Config = %+v %v", use, err)
	}
	// 重开：配置后来变了也不影响已有会话（use_config 建会话时定下）。
	a.Cfg = &sessioncfg.Config{Name: "support", Use: map[string]map[string]any{"memory": {"store": "other"}}}
	if _, err := a.OpenAs(context.Background(), testCfg(), store.SessionMeta{Workdir: "w"}); err != nil {
		t.Fatalf("重开：%v", err)
	}
	if err := a.Ctx.Config("memory", &use); err != nil || use.Store != "memlib" {
		t.Fatalf("重开后 use_config 被改：%+v %v", use, err)
	}
}

// 调用方已经给了 use_config 就不再用配置里的。
func TestOpenAsKeepsGivenUseConfig(t *testing.T) {
	db := tempStore(t)
	given := json.RawMessage(`{"memory":{"store":"inherited"}}`)
	a := useAgent(t, db, &sessioncfg.Config{Name: "support", Use: map[string]map[string]any{"memory": {"store": "memlib"}}})
	if _, err := a.OpenAs(context.Background(), testCfg(), store.SessionMeta{Workdir: "w", UseConfig: given}); err != nil {
		t.Fatalf("OpenAs: %v", err)
	}
	l, err := db.Load(context.Background(), "s1", nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if string(l.Meta.UseConfig) != string(given) {
		t.Fatalf("use_config 被改写：%s", l.Meta.UseConfig)
	}
}

package tenon_test

// Mortise docs/89 K4 验收（§11.3）：会话打开时内核不读多层配置，配置只来自 Resolver；
// Resolver 给的 ref 原样存成会话行 config_ref，Use 原样存成 use_config。

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/Sevyn17/tenon"
	"github.com/Sevyn17/tenon/runtime/sessioncfg"
)

func TestSessionConfigOnlyFromResolver(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	ref := "prod-ref-1"
	r := sessioncfg.Func(func(_ context.Context, name string) (sessioncfg.Config, string, error) {
		calls.Add(1)
		if name != "support" {
			return sessioncfg.Config{}, "", sessioncfg.ErrNotFound
		}
		// 产品已经算好的最终配置：permission 写的是组件缺省之外的值，内核不应补、不应改。
		return sessioncfg.Config{Name: "support", Prompt: "客服",
			Use: map[string]map[string]any{"permission": {"mode": "read-only"}}}, ref, nil
	})
	opts := append(base(t), tenon.WithAgents(r), tenon.WithDefaultAgent("support"))
	app, err := tenon.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	in := app.Internals()
	if _, err := in.Host.Create(ctx, "s1", "", nil); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if calls.Load() == 0 {
		t.Fatal("建会话没有经 Resolver 取配置")
	}
	l, err := in.DB.Load(ctx, "s1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.Meta.AgentID != "support" || l.Meta.ConfigRef != ref {
		t.Fatalf("会话行 = %q / %q，期望 support / %q（ref 原样存）", l.Meta.AgentID, l.Meta.ConfigRef, ref)
	}
	var use map[string]map[string]any
	if err := json.Unmarshal(l.Meta.UseConfig, &use); err != nil {
		t.Fatal(err)
	}
	if len(use) != 1 || len(use["permission"]) != 1 || use["permission"]["mode"] != "read-only" {
		t.Fatalf("use_config 应原样等于 Resolver 给的 Use（内核不叠加缺省、租户、用户层）：%s", l.Meta.UseConfig)
	}
	// Resolver 换了 ref：已有会话的 config_ref 不变，新会话记新 ref。
	ref = "prod-ref-2"
	if _, err := in.Host.Create(ctx, "s2", "", nil); err != nil {
		t.Fatal(err)
	}
	l1, _ := in.DB.Load(ctx, "s1", nil)
	l2, _ := in.DB.Load(ctx, "s2", nil)
	if l1.Meta.ConfigRef != "prod-ref-1" || l2.Meta.ConfigRef != "prod-ref-2" {
		t.Fatalf("config_ref：老会话 %q、新会话 %q", l1.Meta.ConfigRef, l2.Meta.ConfigRef)
	}
}

package component

import (
	"context"
	"testing"

	"github.com/Sevyn17/tenon/runtime/sessioncfg"
)

// 组件登记内置会话配置：装配后能经 TemplateResolver 按名取到，ref 是内容哈希。
func TestRegistrarTemplate(t *testing.T) {
	p := reg(t, "tpl", &fake{setup: func(cx *Registrar) error {
		cx.Template(sessioncfg.Config{Name: "x", Description: "测试"})
		return nil
	}})
	asm, err := Assemble(Spec{Plugins: entries(p)})
	if err != nil {
		t.Fatalf("Assemble：%v", err)
	}
	ts := asm.Templates()
	if len(ts) != 1 || ts[0].Owner != p || ts[0].Config.Name != "x" {
		t.Fatalf("Templates = %+v", ts)
	}
	cfg, ref, err := asm.TemplateResolver().Resolve(context.Background(), "x")
	if err != nil || cfg.Name != "x" || ref == "" || ref != sessioncfg.Ref(cfg) {
		t.Fatalf("Resolve = %+v %q %v", cfg, ref, err)
	}
	if _, _, err := asm.TemplateResolver().Resolve(context.Background(), "nope"); err == nil {
		t.Fatal("不存在的名字应报错")
	}
}

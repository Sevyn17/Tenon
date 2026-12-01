package component

import (
	"testing"
)

// 组件登记使用配置原型：装配结束后能按组件名查到原型（产品的 Resolver 用它校验）。
func TestRegistrarAgentConfig(t *testing.T) {
	type memoryUse struct {
		Store string `toml:"store"`
	}
	p := reg(t, "memory", &fake{setup: func(cx *Registrar) error {
		return cx.AgentConfig(&memoryUse{})
	}})
	other := reg(t, "plain", &fake{})
	asm, err := Assemble(Spec{Plugins: entries(p, other)})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	names, protos := asm.AgentConfigs()
	if len(names) != 1 || names[0] != p {
		t.Fatalf("AgentConfigs = %v", names)
	}
	if _, ok := protos[p].(*memoryUse); !ok {
		t.Fatalf("原型类型 = %T", protos[p])
	}
	if _, ok := protos[other]; ok {
		t.Fatal("没登记使用配置的组件不该查到")
	}
}

// 重复登记同一份使用配置算装配错误。
func TestRegistrarAgentConfigDuplicate(t *testing.T) {
	type dupUse struct {
		A int `toml:"a"`
	}
	p := reg(t, "dup", &fake{setup: func(cx *Registrar) error {
		if err := cx.AgentConfig(&dupUse{}); err != nil {
			return err
		}
		return cx.AgentConfig(&dupUse{})
	}})
	if _, err := Assemble(Spec{Plugins: entries(p)}); err == nil {
		t.Fatal("重复登记应当报错")
	}
}

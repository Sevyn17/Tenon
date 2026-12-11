package permission

// MN-53（Mortise docs/49）：[use.permission] 的多层上限（caps）。
// 上限档位名的取法（去重、去空、两种切片形状）与 default 对每一层的校验。

import (
	"reflect"
	"testing"
)

func TestCapLayerNames(t *testing.T) {
	// 冻结的 mode 与 caps、定义当前的 mode 与 caps 都算一层；去重、去空，保持先后。
	u := UseConfig{Mode: "no-write", Caps: []string{"no-write", "", "no-shell"}}
	got := capLayerNames(u, "no-write", []string{"no-shell", "", "no-write"})
	if want := []string{"no-write", "no-shell"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("上限层 = %v，应为 %v", got, want)
	}
	// 冻结层与定义层不同时两层都要在。
	if got := capLayerNames(UseConfig{Mode: "no-write"}, "no-shell", nil); !reflect.DeepEqual(got, []string{"no-write", "no-shell"}) {
		t.Fatalf("冻结层与定义层应各判一层：%v", got)
	}
	// 没写上限时一层也没有。
	if got := capLayerNames(UseConfig{}, "", nil); len(got) != 0 {
		t.Fatalf("没写上限时不应有层：%v", got)
	}
}

func TestCapNamesOf(t *testing.T) {
	// []any（TOML 解出来）与 []string（程序直接给）都认。
	if got := capNamesOf([]any{"no-write", "no-shell"}); !reflect.DeepEqual(got, []string{"no-write", "no-shell"}) {
		t.Fatalf("[]any：%v", got)
	}
	if got := capNamesOf([]string{"no-write"}); !reflect.DeepEqual(got, []string{"no-write"}) {
		t.Fatalf("[]string：%v", got)
	}
	if got := capNamesOf(nil); got != nil {
		t.Fatalf("没写 caps 时不应有层：%v", got)
	}
	// 不是字符串的项、不是列表的值：按不存在的档位名处理（lookup 落 read-only），不因笔误放开。
	if got := capNamesOf([]any{"no-write", 1}); !reflect.DeepEqual(got, []string{"no-write", badCapName}) {
		t.Fatalf("非字符串项应按不存在的档位：%v", got)
	}
	if got := capNamesOf("no-write"); !reflect.DeepEqual(got, []string{badCapName}) {
		t.Fatalf("不是列表的值应按不存在的档位：%v", got)
	}
}

func TestCheckDefaultAgainstEveryCap(t *testing.T) {
	reg, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	// default 不宽于 mode、但宽于 caps 里的一层：也要报错。
	if err := checkDefault(reg, "workspace", []string{"full", "read-only"}); err == nil {
		t.Fatal("default 宽于 caps 里的 read-only 应报错")
	}
	// 不存在的上限档位按 read-only：default 比它宽就报错。
	if err := checkDefault(reg, "workspace", []string{"nope"}); err == nil {
		t.Fatal("不存在的上限档位按 read-only，default 宽于它应报错")
	}
	// 不宽于任何一层：放行；空层跳过。
	if err := checkDefault(reg, "read-only", []string{"workspace", "full"}); err != nil {
		t.Fatalf("default 不宽于任何一层应放行：%v", err)
	}
	if err := checkDefault(reg, "workspace", []string{""}); err != nil {
		t.Fatalf("空层应跳过：%v", err)
	}
	if err := checkDefault(reg, "", []string{"read-only"}); err != nil {
		t.Fatalf("没写 default 不校验：%v", err)
	}
	// default 档位不存在：报错。
	if err := checkDefault(reg, "nope", nil); err == nil {
		t.Fatal("default 档位不存在应报错")
	}
}

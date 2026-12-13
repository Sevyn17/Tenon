package host

// TurnNumbers（Mortise docs/98 5.9）：只要回合号的集合——存储实现了 store.TurnLister 就用它（不解码条目正文），
// 没实现就由宿主扫 Entries 兜底。两条路径结果一致（升序、去重，与 Turns 的回合集合相同）；
// 空日志为空，不存在的会话 ErrSessionNotFound，rewind 后回合集合变小。

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Sevyn17/tenon/runtime/store"
)

// noTurnLister 包一层宿主存储，藏起可选的 store.TurnLister（宿主走扫 Entries 的兜底）。
type noTurnLister struct{ Store }

func TestTurnNumbers(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name string
		hide bool
	}{
		{"存储实现", false},
		{"宿主兜底", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, nil, &fakeModel{})
			if c.hide {
				r.h.DB = noTurnLister{Store: r.h.DB}
			}
			// 两条路径确实不同：一条走存储的可选接口，一条走宿主兜底。
			if _, ok := r.h.DB.(store.TurnLister); ok == c.hide {
				t.Fatalf("存储是否实现 store.TurnLister = %v，期望 %v", ok, !c.hide)
			}

			hd := mustOpen(t, r.h, "s1")
			if got, err := r.h.TurnNumbers(ctx, "s1"); err != nil || len(got) != 0 {
				t.Fatalf("空日志应返回空：%v %v", got, err)
			}
			for _, text := range []string{"一", "二", "三"} {
				if err := hd.Do(Command{Kind: Send, Text: text}); err != nil {
					t.Fatal(err)
				}
				if err := hd.Wait(); err != nil {
					t.Fatal(err)
				}
			}
			check := func(why string, want []uint32) {
				t.Helper()
				got, err := r.h.TurnNumbers(ctx, "s1")
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("%s：回合号 %v，期望 %v", why, got, want)
				}
				// 与 Turns 的回合集合一致。
				ts, err := r.h.Turns(ctx, "s1")
				if err != nil {
					t.Fatal(err)
				}
				var live []uint32
				for _, tc := range ts {
					if !slices.Contains(live, tc.Turn) {
						live = append(live, tc.Turn)
					}
				}
				slices.Sort(live)
				if !slices.Equal(got, live) {
					t.Fatalf("%s：与 Turns 的回合集合不一致：%v vs %v", why, got, live)
				}
			}
			check("写入后", []uint32{1, 2, 3})
			if err := hd.Do(Command{Kind: Rewind, ToTurn: 2}); err != nil {
				t.Fatal(err)
			}
			check("rewind 后", []uint32{1})
			if _, err := r.h.TurnNumbers(ctx, "nope"); !errors.Is(err, ErrSessionNotFound) {
				t.Fatalf("不存在的会话：%v", err)
			}
		})
	}
}

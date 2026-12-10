package host

// SetExt 条件写（CAS）：Command.CAS=true 时在 actor 内按 JSON 比较当前值与 Expect，
// 不符返回 ErrExtMismatch 且不写入（Mortise docs/58：降级写不得覆盖 AfterTurn 已推进的状态）。

import (
	"errors"
	"testing"
)

func TestSetExtCASIdle(t *testing.T) {
	r := newRig(t, nil, &fakeModel{})
	hd := mustOpen(t, r.h, "cas1")
	get := func() any { return hd.Agent().Committed().Header.Ext["app.k"] }

	// 期望键不存在：成立，写入 v1。
	if err := hd.Do(Command{Kind: SetExt, Key: "app.k", Value: map[string]any{"round": 0}, CAS: true, Expect: nil}); err != nil {
		t.Fatalf("期望不存在时应写入：%v", err)
	}
	// 期望值不符：拒绝且不变。
	err := hd.Do(Command{Kind: SetExt, Key: "app.k", Value: map[string]any{"round": 9}, CAS: true, Expect: map[string]any{"round": 5}})
	if !errors.Is(err, ErrExtMismatch) {
		t.Fatalf("期望不符应返回 ErrExtMismatch，得到 %v", err)
	}
	if m, _ := get().(map[string]any); m == nil || toInt(m["round"]) != 0 {
		t.Fatalf("不符时不得写入，当前 %v", get())
	}
	// 期望值相符（不同 Go 类型、JSON 等价）：写入。
	if err := hd.Do(Command{Kind: SetExt, Key: "app.k", Value: map[string]any{"round": 1}, CAS: true, Expect: map[string]any{"round": 0.0}}); err != nil {
		t.Fatalf("期望相符应写入：%v", err)
	}
	if m, _ := get().(map[string]any); m == nil || toInt(m["round"]) != 1 {
		t.Fatalf("相符后应为 round=1，当前 %v", get())
	}
	// 不带 CAS：行为不变（无条件写）。
	if err := hd.Do(Command{Kind: SetExt, Key: "app.k", Value: "plain"}); err != nil {
		t.Fatal(err)
	}
	if get() != "plain" {
		t.Fatalf("无条件写失败：%v", get())
	}
}

// 回合中路径：模型阻塞期间投递 CAS 写，在步边界受理；不符返回 ErrExtMismatch 不写，相符写入。
func TestSetExtCASInTurn(t *testing.T) {
	m := &scriptedModel{gate: make(chan struct{}), start: make(chan int, 8)}
	r := newT2Rig(t, nil, m, 0, nil)
	hd := mustOpen(t, r.h, "cas2")
	if err := hd.Do(Command{Kind: SetExt, Key: "app.k", Value: map[string]any{"round": 0}}); err != nil {
		t.Fatal(err)
	}
	if err := hd.Do(Command{Kind: Send, ItemID: NewItemID(), Text: "一", Source: "user", Trust: "trusted"}); err != nil {
		t.Fatal(err)
	}
	waitStarted(t, m.start, "回合开始")
	if !hd.InTurn() {
		t.Fatal("应在回合中")
	}
	bad, good := make(chan error, 1), make(chan error, 1)
	go func() {
		bad <- hd.Do(Command{Kind: SetExt, Key: "app.k", Value: map[string]any{"round": 9}, CAS: true, Expect: map[string]any{"round": 5}})
	}()
	go func() {
		good <- hd.Do(Command{Kind: SetExt, Key: "app.k", Value: map[string]any{"round": 1}, CAS: true, Expect: map[string]any{"round": 0}})
	}()
	close(m.gate)
	if err := <-bad; !errors.Is(err, ErrExtMismatch) {
		t.Fatalf("回合中期望不符应返回 ErrExtMismatch，得到 %v", err)
	}
	if err := <-good; err != nil {
		t.Fatalf("回合中期望相符应写入：%v", err)
	}
	if err := hd.Wait(); err != nil {
		t.Fatal(err)
	}
	if mm, _ := hd.Agent().Committed().Header.Ext["app.k"].(map[string]any); mm == nil || toInt(mm["round"]) != 1 {
		t.Fatalf("回合后应为 round=1，当前 %v", hd.Agent().Committed().Header.Ext["app.k"])
	}
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return -1
}

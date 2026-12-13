package fs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

func callAs(t *testing.T, tl *toolhub.Tool, sid, args string) toolhub.Output {
	t.Helper()
	out, err := tl.Call(context.Background(), &toolhub.Cx{SessionID: sid}, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// 读后写（2026-11-04 审查 P1-43）：覆盖 / 编辑已存在的文件前，本会话必须读过它，且之后没被别人改过。
// 新建文件不受限；自己刚写的结果算读过；另一个会话读过不算。
func TestReadBeforeWrite(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a.txt")
	if err := os.WriteFile(p, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := &Tracker{}
	rd, ed, wr := ReadFile(root, tr), Edit(root, tr), WriteFile(root, tr)

	// 没读过：拒绝覆盖与编辑。
	if o := callAs(t, wr, "s1", `{"path":"a.txt","content":"x"}`); o.Status != session.ToolError || !strings.Contains(outText(o), "还没读过") {
		t.Fatalf("没读过就覆盖应被拒：%q", outText(o))
	}
	if o := callAs(t, ed, "s1", `{"path":"a.txt","edits":[{"old_text":"one","new_text":"two"}]}`); o.Status != session.ToolError {
		t.Fatalf("没读过就编辑应被拒：%q", outText(o))
	}
	// 新建文件不受限。
	if o := callAs(t, wr, "s1", `{"path":"new.txt","content":"n"}`); o.Status != session.ToolOK {
		t.Fatalf("新建文件不应受限：%q", outText(o))
	}
	// 另一个会话读过不算。
	callAs(t, rd, "s2", `{"path":"a.txt"}`)
	if o := callAs(t, ed, "s1", `{"path":"a.txt","edits":[{"old_text":"one","new_text":"two"}]}`); o.Status != session.ToolError {
		t.Fatal("别的会话读过不应放行")
	}
	// 读过：可以编辑，之后连续编辑不必重读。
	callAs(t, rd, "s1", `{"path":"a.txt"}`)
	if o := callAs(t, ed, "s1", `{"path":"a.txt","edits":[{"old_text":"one","new_text":"two"}]}`); o.Status != session.ToolOK {
		t.Fatalf("读过后编辑应成功：%q", outText(o))
	}
	if o := callAs(t, ed, "s1", `{"path":"a.txt","edits":[{"old_text":"two","new_text":"three"}]}`); o.Status != session.ToolOK {
		t.Fatalf("自己写过的文件连续编辑应成功：%q", outText(o))
	}
	// 读过之后被外部改过：拒绝，提示重读。
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(p, []byte("user edit, longer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if o := callAs(t, wr, "s1", `{"path":"a.txt","content":"x"}`); o.Status != session.ToolError || !strings.Contains(outText(o), "被改过") {
		t.Fatalf("外部改过后应拒绝：%q", outText(o))
	}
	callAs(t, rd, "s1", `{"path":"a.txt"}`)
	if o := callAs(t, wr, "s1", `{"path":"a.txt","content":"x"}`); o.Status != session.ToolOK {
		t.Fatalf("重读后应能写：%q", outText(o))
	}
}

// 组件装配的 fs 工具共用一份记录：plugin 里 read_file 读过的文件，edit 才放行。
func TestPluginToolsShareTracker(t *testing.T) {
	tr := &Tracker{}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	callAs(t, ReadFile(root, tr), "s", `{"path":"b.txt"}`)
	if o := callAs(t, Edit(root, tr), "s", `{"path":"b.txt","edits":[{"old_text":"b","new_text":"c"}]}`); o.Status != session.ToolOK {
		t.Fatalf("同一记录下读后编辑应成功：%q", outText(o))
	}
}

// docs/98 6.3 第 15 条：写入冲突的报错带上记录值与当前值的差异（大小、修改时间），
// 能给出首个不同的行时给出行号与内容。write_file 与 edit 的报错一致。
func TestConflictErrorShowsRecordedAndCurrent(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "c.txt")
	old, cur := "第一行\n第二行\n第三行\n", "第一行\n第二行改了\n第三行\n"
	if err := os.WriteFile(p, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := &Tracker{}
	rd, ed, wr := ReadFile(root, tr), Edit(root, tr), WriteFile(root, tr)
	callAs(t, rd, "s1", `{"path":"c.txt"}`)
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(p, []byte(cur), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args string }{
		{"write_file", `{"path":"c.txt","content":"x"}`},
		{"edit", `{"path":"c.txt","edits":[{"old_text":"第一行","new_text":"第一行改"}]}`},
	} {
		tl := wr
		if tc.name == "edit" {
			tl = ed
		}
		o := callAs(t, tl, "s1", tc.args)
		txt := outText(o)
		if o.Status != session.ToolError || !strings.Contains(txt, "被改过") {
			t.Fatalf("%s：外部改过后应拒绝：%q", tc.name, txt)
		}
		for _, want := range []string{
			"记录值", "当前值", "修改时间",
			fmt.Sprintf("大小 %d 字节", len(old)), fmt.Sprintf("大小 %d 字节", len(cur)),
			"首个不同的行：第 2 行", "记录：第二行\n",
		} {
			if !strings.Contains(txt, want) {
				t.Fatalf("%s：冲突报错应含 %q：%q", tc.name, want, txt)
			}
		}
		if !strings.HasSuffix(txt, "当前：第二行改了") {
			t.Fatalf("%s：冲突报错应以当前第 2 行的内容结尾：%q", tc.name, txt)
		}
	}
}

// 留不下内容副本的大文件给不出首个不同的行，但记录值与当前值的大小、修改时间照样给。
func TestConflictErrorWithoutLineDiff(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "big.txt")
	if err := os.WriteFile(p, []byte(strings.Repeat("a\n", 150_000)), 0o644); err != nil { // 300 KB
		t.Fatal(err)
	}
	tr := &Tracker{}
	callAs(t, ReadFile(root, tr), "s1", `{"path":"big.txt","limit":1}`)
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(p, []byte(strings.Repeat("b\n", 150_001)), 0o644); err != nil {
		t.Fatal(err)
	}
	o := callAs(t, WriteFile(root, tr), "s1", `{"path":"big.txt","content":"x"}`)
	txt := outText(o)
	if o.Status != session.ToolError || !strings.Contains(txt, "被改过") {
		t.Fatalf("外部改过后应拒绝：%q", txt)
	}
	for _, want := range []string{"记录值", "当前值", "修改时间", "大小 300000 字节", "大小 300002 字节"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("冲突报错应含 %q：%q", want, txt)
		}
	}
	if strings.Contains(txt, "首个不同的行") {
		t.Fatalf("没留内容副本时不应给首个不同的行：%q", txt)
	}
}

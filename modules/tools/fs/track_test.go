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

// 内容副本的预算：单会话 TrackBodyBudget、全局 TrackBodyGlobalBudget；任一用完，新记录只留大小与修改时间。

// bigFiles 造 n 个正好 TrackBodyMaxBytes 字节的文本文件，返回路径。
// 先写一个源文件再硬链接出其余的：省掉 n 份 256 KB 的写入（硬链接不可用时退回整份写）。
func bigFiles(t *testing.T, dir string, n int) []string {
	t.Helper()
	body := []byte(strings.Repeat("a", TrackBodyMaxBytes))
	src := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(src, body, 0o644); err != nil {
		t.Fatal(err)
	}
	out := make([]string, n)
	for i := range out {
		out[i] = filepath.Join(dir, fmt.Sprintf("big-%03d.txt", i))
		if err := os.Link(src, out[i]); err != nil {
			if err := os.WriteFile(out[i], body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return out
}

// rewrite 把 p 换成一个内容为 content 的新文件（先删再写：p 可能是别的文件的硬链接）。
func rewrite(t *testing.T, p string, content []byte) {
	t.Helper()
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

// keptBody 某个会话对某个文件是否留了内容副本。
func keptBody(tr *Tracker, sid, p string) bool {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.seen[sid][p].kept
}

func noteAs(tr *Tracker, sid, p string) { tr.Note(&toolhub.Cx{SessionID: sid}, p) }

// fill 用记账把 sid 的副本额度填到单会话上限（不经文件：省掉几十次 256 KB 的读）。
func fill(tr *Tracker, sid string) {
	big := stamp{regular: true, body: strings.Repeat("b", TrackBodyMaxBytes), kept: true}
	for i := 0; i < TrackBodyBudget/TrackBodyMaxBytes; i++ {
		tr.record(sid, fmt.Sprintf("%s-fill-%03d.txt", sid, i), big)
	}
}

// 单会话超过 16 MB：该会话不再留副本，别的会话不受影响。
func TestBodyBudgetPerSession(t *testing.T) {
	tr := &Tracker{}
	files := bigFiles(t, t.TempDir(), 2)
	fill(tr, "s1") // s1 的 16 MB 用满
	noteAs(tr, "s1", files[0])
	if keptBody(tr, "s1", files[0]) {
		t.Fatal("单会话上限用完后 s1 不应再留副本")
	}
	noteAs(tr, "s2", files[1])
	if !keptBody(tr, "s2", files[1]) {
		t.Fatal("s1 用满单会话上限不应影响 s2")
	}
}

// 多个会话合计超过 64 MB：后来的会话不再留副本，已留的不收回。
func TestBodyBudgetGlobal(t *testing.T) {
	tr := &Tracker{}
	files := bigFiles(t, t.TempDir(), 3)
	for s := 1; s <= 4; s++ { // 4 × 16 MB = 64 MB，全局上限用满
		fill(tr, fmt.Sprintf("s%d", s))
	}
	if tr.total != TrackBodyGlobalBudget {
		t.Fatalf("全局已留 %d 字节，应为 %d", tr.total, TrackBodyGlobalBudget)
	}
	for _, p := range files {
		noteAs(tr, "s5", p)
		if keptBody(tr, "s5", p) {
			t.Fatalf("全局上限用完后 s5 的 %s 不应再留副本", filepath.Base(p))
		}
	}
	if !keptBody(tr, "s1", "s1-fill-000.txt") {
		t.Fatal("已在预算内的副本不应被收回")
	}
}

// 预算回收后仍能留：同一文件重记成更小的内容，旧的副本释放出额度。
func TestBodyBudgetReclaimed(t *testing.T) {
	tr := &Tracker{}
	files := bigFiles(t, t.TempDir(), 6)
	big := stamp{regular: true, body: strings.Repeat("b", TrackBodyMaxBytes), kept: true}
	for _, p := range files[:3] { // s1 的三个文件先各记一份 256 KB 的副本
		tr.record("s1", p, big)
	}
	for s := 1; s <= 4; s++ { // 再把四个会话的额度填满，全局 64 MB 用满
		fill(tr, fmt.Sprintf("s%d", s))
	}
	if tr.total != TrackBodyGlobalBudget {
		t.Fatalf("全局已留 %d 字节，应为 %d", tr.total, TrackBodyGlobalBudget)
	}
	// s1 的这三个文件改成 1 KB 后重记，各释放约 255 KB。
	for _, p := range files[:3] {
		rewrite(t, p, []byte(strings.Repeat("b", 1024)))
		noteAs(tr, "s1", p)
		if !keptBody(tr, "s1", p) {
			t.Fatal("重记的小文件应留副本")
		}
	}
	// s1 自己的额度也回收了：再记一个新文件仍能留。
	noteAs(tr, "s1", files[3])
	if !keptBody(tr, "s1", files[3]) {
		t.Fatal("单会话额度回收后应能再留副本")
	}
	// 全局回收的约 765 KB，s1 自己用掉 256 KB，还够 s5 留一份 256 KB 的副本，再下一份留不下。
	noteAs(tr, "s5", files[4])
	if !keptBody(tr, "s5", files[4]) {
		t.Fatal("全局额度回收后应能再留副本")
	}
	noteAs(tr, "s5", files[5])
	if keptBody(tr, "s5", files[5]) {
		t.Fatal("回收的额度用完后不应再留副本")
	}
}

// 预算回收：会话的记录表满 TrackMaxFiles 个文件被整表清空时，它占的全局额度一并释放。
// 直接调 record 记账、不经文件：造 4096 个文件在这台机器上要几十秒。
func TestBodyBudgetReclaimedOnTableClear(t *testing.T) {
	tr := &Tracker{}
	small := stamp{regular: true, body: strings.Repeat("a", 4096), kept: true}
	for i := 0; i < TrackMaxFiles; i++ { // 4096 × 4 KB = 16 MB
		p := fmt.Sprintf("s1-%04d.txt", i)
		tr.record("s1", p, small)
		if !keptBody(tr, "s1", p) {
			t.Fatalf("s1 第 %d 个文件应留副本", i+1)
		}
	}
	for s := 2; s <= 4; s++ { // 再加 48 MB，全局上限用满
		fill(tr, fmt.Sprintf("s%d", s))
	}
	if tr.total != TrackBodyGlobalBudget {
		t.Fatalf("全局已留 %d 字节，应为 %d", tr.total, TrackBodyGlobalBudget)
	}
	big := stamp{regular: true, body: strings.Repeat("b", TrackBodyMaxBytes), kept: true}
	tr.record("s5", "s5-0.txt", big)
	if keptBody(tr, "s5", "s5-0.txt") {
		t.Fatal("全局上限用完后不应再留副本")
	}
	tr.record("s1", "s1-4096.txt", big) // 第 4097 个：整表清空，s1 占的 16 MB 从全局额度里释放
	if !keptBody(tr, "s1", "s1-4096.txt") {
		t.Fatal("清表后应能再留副本")
	}
	tr.record("s5", "s5-1.txt", big)
	if !keptBody(tr, "s5", "s5-1.txt") {
		t.Fatal("清表释放的全局额度应让别的会话再留副本")
	}
}

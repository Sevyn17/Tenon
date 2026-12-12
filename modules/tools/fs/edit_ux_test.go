package fs

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// replace_all 替换全部精确出现（2026-11-04 审查 P2 工具体验：原先 old_text 必须唯一，改名要逐处加上下文）。
func TestEditReplaceAll(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.go")
	writeT(t, p, "foo()\nbar\nfoo()\nfoo()\n")
	msg, err := applyEdits(p, "a.go", []editItem{{Old: "foo", New: "baz", All: true}})
	if err != nil {
		t.Fatal(err)
	}
	if got := readT(t, p); got != "baz()\nbar\nbaz()\nbaz()\n" {
		t.Fatalf("内容不符: %q", got)
	}
	if !strings.Contains(msg, "3 处") {
		t.Fatalf("应报 3 处: %s", msg)
	}
	if _, err := applyEdits(p, "a.go", []editItem{{Old: "nope", New: "x", All: true}}); err == nil {
		t.Fatal("replace_all 找不到时应报错")
	}
}

// 未命中时报错要能定位：给出文件总行数与最相近的 1–3 行（带行号，与 read_file 同格式），并保留「先读后改」提示。
func TestEditMissShowsNearestLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.go")
	writeT(t, p, "package main\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}\n")
	want := []string{"找不到 old_text", "共 5 行", "4\t\tfmt.Println(\"hello\")"}
	for _, e := range []editItem{
		{Old: "\tfmt.Println(\"hello, world\")", New: "x"},
		{Old: "\tfmt.Println(\"hello, world\")", New: "x", All: true},
	} {
		_, err := applyEdits(p, "a.go", []editItem{e})
		if err == nil {
			t.Fatalf("未命中应报错（replace_all=%v）", e.All)
		}
		msg := err.Error()
		for _, w := range want {
			if !strings.Contains(msg, w) {
				t.Fatalf("报错应含 %q（replace_all=%v）：\n%s", w, e.All, msg)
			}
		}
		if e.All && !strings.Contains(msg, "replace_all") {
			t.Fatalf("replace_all 的提示应保留：\n%s", msg)
		}
		if !e.All && !strings.Contains(msg, "read_file") {
			t.Fatalf("「先读后改」提示应保留：\n%s", msg)
		}
	}
}

// 多处编辑时，未命中的那处要说明是第几处，并同样给出候选行。
func TestEditMissNamesEditIndex(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.txt")
	writeT(t, p, "alpha\nbeta\ngamma\n")
	_, err := applyEdits(p, "a.txt", []editItem{{Old: "alpha", New: "A"}, {Old: "gammaa", New: "G"}})
	if err == nil {
		t.Fatal("第 2 处未命中应报错")
	}
	msg := err.Error()
	for _, w := range []string{"第 2 处编辑", "找不到 old_text", "共 3 行", "3\tgamma"} {
		if !strings.Contains(msg, w) {
			t.Fatalf("报错应含 %q：\n%s", w, msg)
		}
	}
}

// 文件为空或没有相近行时，至少给出总行数。
func TestEditMissEmptyOrNoSimilarLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "empty.txt")
	writeT(t, p, "")
	msg := applyEditsErr(t, p, []editItem{{Old: "func main() {}", New: "x"}})
	for _, w := range []string{"找不到 old_text", "共 0 行", "没有相近的行"} {
		if !strings.Contains(msg, w) {
			t.Fatalf("空文件报错应含 %q：\n%s", w, msg)
		}
	}
	p2 := filepath.Join(t.TempDir(), "b.txt")
	writeT(t, p2, "aaa\nbbb\nccc\n")
	msg = applyEditsErr(t, p2, []editItem{{Old: "完全不相干的一段文字", New: "x"}})
	for _, w := range []string{"找不到 old_text", "共 3 行", "没有相近的行"} {
		if !strings.Contains(msg, w) {
			t.Fatalf("无相近行时报错应含 %q：\n%s", w, msg)
		}
	}
}

// 大文件只给 1–3 行：报错里不能出现整份文件。
func TestEditMissKeepsBigFileOut(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.txt")
	var src strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&src, "row %d of the file\n", i)
	}
	writeT(t, p, src.String())
	msg := applyEditsErr(t, p, []editItem{{Old: "row 3000 of the file!", New: "x"}})
	for _, w := range []string{"共 3000 行", "3000\trow 3000 of the file"} {
		if !strings.Contains(msg, w) {
			t.Fatalf("报错应含 %q：\n%s", w, msg)
		}
	}
	if strings.Contains(msg, "row 1500 of the file") {
		t.Fatalf("报错不应带出整份文件：\n%s", msg)
	}
	if len(msg) > 1000 {
		t.Fatalf("报错过长（%d 字节）", len(msg))
	}
}

func applyEditsErr(t *testing.T, p string, edits []editItem) string {
	t.Helper()
	_, err := applyEdits(p, filepath.Base(p), edits)
	if err == nil {
		t.Fatal("未命中应报错")
	}
	return err.Error()
}

// 结果按位置列出各处（原先 sort.Strings 让"第 10 处"排在"第 2 处"前），并回显改动后的片段（带行号）。
func TestEditNotesOrderAndSnippet(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.txt")
	var src strings.Builder
	var edits []editItem
	for i := 1; i <= 11; i++ {
		fmt.Fprintf(&src, "line%02d\n", i)
		edits = append(edits, editItem{Old: fmt.Sprintf("line%02d", i), New: fmt.Sprintf("L%02d", i)})
	}
	writeT(t, p, src.String())
	msg, err := applyEdits(p, "a.txt", edits)
	if err != nil {
		t.Fatal(err)
	}
	if i2, i10 := strings.Index(msg, "第 2 处"), strings.Index(msg, "第 10 处"); i2 < 0 || i10 < 0 || i2 > i10 {
		t.Fatalf("各处应按位置排列：\n%s", msg)
	}
	if !strings.Contains(msg, "1\tL01") || !strings.Contains(msg, "2\tL02") {
		t.Fatalf("应回显带行号的改动片段：\n%s", msg)
	}
}

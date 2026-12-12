package shell

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/Sevyn17/tenon/pkg/proc"
)

func gbkBytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 解码：整体合法 UTF-8 就原样返回，不合法用 GBK 回退（6.2 第 5 条）；末尾被切断的半个字符留到下次读取。
func TestDecodeOutput(t *testing.T) {
	const cn = "所在位置 行:3 字符: 20"
	for _, tc := range []struct {
		name string
		in   []byte
		want string
		hold int
	}{
		{"合法 UTF-8 原样", []byte(cn + " abc"), cn + " abc", 0},
		{"纯 ASCII", []byte("abc"), "abc", 0},
		{"GBK 回退", gbkBytes(t, cn), cn, 0},
		{"UTF-8 末尾半个字符留到下次", append([]byte(cn), 0xE4, 0xB8), cn, 2},
		{"GBK 末尾半个字符留到下次", append(gbkBytes(t, cn), 0xCB), cn, 1},
	} {
		got, hold := decodeOutput(tc.in)
		if got != tc.want || hold != tc.hold {
			t.Errorf("%s：得 %q（留 %d 字节），应为 %q（留 %d 字节）", tc.name, got, hold, tc.want, tc.hold)
		}
	}
}

// 缓冲被环形覆盖后，保留段可能从半个字符开始：开头最多 3 个续字节要去掉。
func TestTrimPartialHead(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []byte
		want int
	}{
		{"一个续字节", []byte{0xAD, 0xE4, 0xB8, 0xAD}, 1},
		{"三个续字节", []byte{0x80, 0x80, 0x80, 0x41}, 3},
		{"四个续字节只去三个", []byte{0x80, 0x80, 0x80, 0x80}, 3},
		{"从字符边界开始", []byte("abc"), 0},
		{"空", nil, 0},
	} {
		if got := trimPartialHead(tc.in); got != tc.want {
			t.Errorf("%s：得 %d，应为 %d", tc.name, got, tc.want)
		}
	}
}

// 包装层设置 UTF-8 输出编码失败时写的那行提示不是命令的输出：从文本里去掉并返回，供调用方记调试日志。
func TestShellTextStripsEncodingWarn(t *testing.T) {
	s := NewShell(t.TempDir())
	warn := proc.UTF8WarnPrefix + "拒绝访问。"
	if got := s.text([]byte(warn+"\r\nafter"), false); got != "after" {
		t.Errorf("提示行应从输出里去掉：得 %q", got)
	}
	if got := s.text([]byte("abc"), false); got != "abc" {
		t.Errorf("没有提示行时原样返回：得 %q", got)
	}
	const cn = "所在位置 行:3 字符: 20"
	if got := s.text(gbkBytes(t, cn), false); got != cn {
		t.Errorf("GBK 输出应可读：得 %q", got)
	}
}

// 包装层的「没有运行过原生程序」标记行在输出最后一行：去掉它并报告出现过。
func TestSplitNoNativeWarn(t *testing.T) {
	mark := proc.NoNativeWarnPrefix
	for _, tc := range []struct {
		name   string
		in     string
		want   string
		marked bool
	}{
		{"只有标记行", mark + "\r\n", "", true},
		{"前面有输出", "out\r\n" + mark + "\r\n", "out\r\n", true},
		{"没有标记", "out\r\n", "out\r\n", false},
		{"不在行首", "x" + mark + "\r\n", "x" + mark + "\r\n", false},
		{"后面还有输出", mark + "\r\nmore", mark + "\r\nmore", false},
	} {
		got, marked := splitNoNativeWarn(tc.in)
		if got != tc.want || marked != tc.marked {
			t.Errorf("%s：得 %q（标记 %v），应为 %q（标记 %v）", tc.name, got, marked, tc.want, tc.marked)
		}
	}
}

// 增量读：管道把一个 UTF-8 多字节字符切成两次写入时，前半段不能被当成 GBK 解（会把整段解花）。
func TestJobOutputSplitUTF8Char(t *testing.T) {
	s := NewShell(t.TempDir())
	j := &job{id: "job-1", buf: &tailBuf{cap: JobBuffer}, done: make(chan struct{}), started: time.Now()}
	s.jobs[j.id] = j
	j.buf.Write([]byte{0xE6, 0x96}) // 「文」的前两个字节
	out, _ := callT(t, s, "job_output", `{"id":"job-1"}`)
	if strings.Contains(out, "文") || strings.Contains(out, "\uFFFD") {
		t.Fatalf("半个字符不应先吐出来：%q", out)
	}
	j.buf.Write([]byte{0x87}) // 后一个字节
	out, _ = callT(t, s, "job_output", `{"id":"job-1"}`)
	if !strings.Contains(out, "文") {
		t.Fatalf("补齐后应读到「文」：%q", out)
	}
}

// 环形覆盖后保留段开头落在多字节字符中间：裁掉的那几个续字节属于本段已经返回的范围，
// 读偏移不能为它们回退——回退会把本段末尾的字节下次再读一遍。
func TestJobOutputRingCutDoesNotReread(t *testing.T) {
	s := NewShell(t.TempDir())
	j := &job{id: "job-1", buf: &tailBuf{cap: JobBuffer}, done: make(chan struct{}), started: time.Now()}
	s.jobs[j.id] = j
	tail := bytes.Repeat([]byte("x"), JobBuffer-2-5)
	tail = append(tail, []byte("END90")...) // 末尾放一段好认的字节
	// 13 字节 + 「中」3 字节 + tail（JobBuffer-2 字节）= JobBuffer+14 字节：保留段从「中」的后两个字节开始。
	j.buf.Write([]byte("0123456789ABC"))
	j.buf.Write([]byte{0xE4, 0xB8, 0xAD})
	j.buf.Write(tail)
	out, _ := callT(t, s, "job_output", `{"id":"job-1"}`)
	if !strings.Contains(out, string(tail)) || strings.Contains(out, "\uFFFD") {
		t.Fatalf("保留段应从字符边界开始解码（末尾 40 字：%q）", out[max(len(out)-40, 0):])
	}
	out, _ = callT(t, s, "job_output", `{"id":"job-1"}`)
	if !strings.HasPrefix(out, "\n[") || strings.Contains(out, "90") {
		t.Fatalf("第二次读不应重复第一段末尾的字节：%q", out)
	}
}

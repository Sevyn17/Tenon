package shell

// 子进程输出的解码（6.2 第 5 条）：中文 Windows 上 Windows PowerShell 5.1 的报错按 GBK 编码写出——
// 解析报错时包装层还没来得及把输出切到 UTF-8，设置编码失败时则全程 GBK。原先把字节直接当 UTF-8 用，
// 整段变成替换字符。现在先按 UTF-8 校验，不合法再用 GBK 回退解码。

import (
	"log/slog"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/Sevyn17/tenon/pkg/proc"
)

// decodeOutput 把一段输出字节解码成文本，并返回**末尾要留到下次读取的原始字节数**：
// 管道读、环形缓冲覆盖都可能把一个多字节字符切成两段，单独解半段会把它误判成另一种编码、把整段解花。
// 增量读（job_output）据此回退读偏移，下次连同新输出一起拼；一次读完的调用方忽略这个数。
func decodeOutput(b []byte) (string, int) {
	if n := incompleteUTF8(b); n > 0 && utf8.Valid(b[:len(b)-n]) {
		return string(b[:len(b)-n]), n // 末尾是半个 UTF-8 字符：前面的原样返回，半个留到下次
	}
	if utf8.Valid(b) {
		return string(b), 0
	}
	n := incompleteGBK(b)
	return decodeGBK(b[:len(b)-n]), n
}

// decodeGBK 按 GBK 解码；解不出来（解码器报错）时退回原始字节，与改前一致。
func decodeGBK(b []byte) string {
	if s, err := simplifiedchinese.GBK.NewDecoder().Bytes(b); err == nil {
		return string(s)
	}
	return string(b)
}

// incompleteUTF8 末尾不完整的 UTF-8 多字节序列的字节数（0 = 没有）。
func incompleteUTF8(b []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(b); n++ {
		i := len(b) - n
		if b[i]&0xC0 == 0x80 { // 续字节：序列从更前面开始
			continue
		}
		if !utf8.FullRune(b[i:]) { // 起始字节，但序列没写完
			return n
		}
		return 0
	}
	return 0
}

// incompleteGBK 末尾孤立的 GBK 引导字节数（0 或 1）：按 GBK 的双字节结构从头走一遍，
// 最后一个字节是引导字节（0x81–0xFE）且后面没有跟随字节时，它属于被切断的半个字符。
func incompleteGBK(b []byte) int {
	for i := 0; i < len(b); {
		switch {
		case b[i] < 0x80, b[i] == 0x80, b[i] == 0xFF: // 单字节（后两个在 GBK 里不出现，按单字节跳过）
			i++
		case i+1 == len(b): // 引导字节后面没有跟随字节
			return 1
		default:
			i += 2
		}
	}
	return 0
}

// trimPartialHead 开头落在多字节字符中间的续字节数：缓冲被环形覆盖后保留段从半个字符开始，
// 先丢掉它（最多 3 个）解码才能对齐。GBK 的半个字符（跟随字节在 0x40–0x7F 时）不在此列。
func trimPartialHead(b []byte) int {
	n := 0
	for n < utf8.UTFMax-1 && n < len(b) && b[n]&0xC0 == 0x80 {
		n++
	}
	return n
}

// splitEncodingWarn 包装层没能把 PowerShell 输出切到 UTF-8 时，会往错误流写一行以 proc.UTF8WarnPrefix 开头的提示。
// 它是包装层的自述、不是命令的输出：从文本里去掉并返回，供调用方记调试日志。
func splitEncodingWarn(t string) (rest, warn string) {
	if !strings.HasPrefix(t, proc.UTF8WarnPrefix) {
		return t, ""
	}
	line, rest, _ := strings.Cut(t, "\n")
	return rest, strings.TrimRight(line, "\r")
}

// splitNoNativeWarn 包装层在「$? 为假且没跑过原生程序」时往错误流写的标记行（proc.NoNativeWarnPrefix）。
// 它在输出的最后一行（包装层收尾时写的）。返回去掉这一行后的文本与标记是否出现。
func splitNoNativeWarn(t string) (string, bool) {
	end := len(t)
	for end > 0 && (t[end-1] == '\n' || t[end-1] == '\r') {
		end--
	}
	if !strings.HasSuffix(t[:end], proc.NoNativeWarnPrefix) {
		return t, false
	}
	start := end - len(proc.NoNativeWarnPrefix)
	if start > 0 && t[start-1] != '\n' { // 标记行要从行首开始
		return t, false
	}
	return t[:start], true
}

// decodeChunk 解码一段原始输出，并去掉包装层自述的两行：开头的编码提示行（记调试日志）、
// 结尾的「没有运行过原生程序」标记行。返回文本、标记行是否出现、末尾要留到下次读取的原始字节数。
func decodeChunk(raw []byte) (text string, noNative bool, hold int) {
	t, hold := decodeOutput(raw)
	t, warn := splitEncodingWarn(t)
	if warn != "" {
		slog.Debug("shell: PowerShell 未能把输出切到 UTF-8（提示行已从结果里去掉）", "warn", warn)
	}
	t, noNative = splitNoNativeWarn(t)
	return t, noNative, hold
}

// text 把一段原始输出字节变成给模型 / 界面的文本：解码（UTF-8 校验，非法用 GBK 回退）、
// 去掉包装层自述的两行、清洗控制序列。headCut 为真时先丢掉开头半个多字节字符。
func (s *Shell) text(raw []byte, headCut bool) string {
	if headCut {
		raw = raw[trimPartialHead(raw):]
	}
	t, _, _ := decodeChunk(raw)
	return s.clean(t)
}

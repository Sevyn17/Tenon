// Package fs：文件与搜索工具（read_file / write_file / edit / grep / glob / list_dir）。
//
// 相对路径按会话工作目录解析（callctx.Ctx.Workdir()；无目录会话的起点是用户目录）；
// 工作目录外的绝对路径不拒绝，能不能读写交给权限判定（Mortise docs/89 §1.6、§3.3）：
// workspace 档位下目录外读、写都要询问（docs/98 6.1 第 3 条）。shell 读工作目录外的文件不经这里。
package fs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/Sevyn17/tenon/pkg/wsfs"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// baseDir 本次调用的相对路径起点：会话工作目录；会话没有目录时用构造工具时给的 root
// （测试与嵌入方直接构造工具时给），都没有时用用户目录。
func baseDir(cx *toolhub.Cx, root string) string {
	d := ""
	if cx != nil && cx.Ctx != nil {
		d = cx.Ctx.Workdir()
	}
	if d == "" {
		d = root
	}
	if d == "" {
		d, _ = os.UserHomeDir()
	}
	if abs, err := filepath.Abs(d); err == nil {
		d = abs
	}
	return d
}

// resolve 把 p 解析成绝对路径：相对路径接在 base 之后。不拒绝 base 之外的路径（交给权限判定）。
func resolve(base, p string) (string, error) {
	if p == "" {
		p = "."
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return filepath.Clean(p), nil
}

// within p 是否在 root 之内（含 root 本身）。
func within(root, p string) bool { return wsfs.Within(root, p) }

// walkRoot 遍历 start 时的相对路径基准：start 在 base 之内用 base（结果显示相对工作目录的路径），
// 否则用 start 本身（目录）或它所在目录（文件）。outside 报告 start 是否在 base 之外。
func walkRoot(base, start string, isDir bool) (root string, outside bool) {
	if within(base, start) {
		return base, false
	}
	if isDir {
		return start, true
	}
	return filepath.Dir(start), true
}

// simpleCx 同 toolhub.Simple，但 call 拿得到调用上下文（取会话工作目录）。
func simpleCx(name, desc, schema string, call func(context.Context, *toolhub.Cx, json.RawMessage) (string, error)) *toolhub.Tool {
	t := toolhub.Simple(name, desc, schema, nil)
	t.Call = func(ctx context.Context, cx *toolhub.Cx, raw json.RawMessage) (toolhub.Output, error) {
		s, err := call(ctx, cx, raw)
		if err != nil {
			return toolhub.Failf("%v", err), nil
		}
		return toolhub.Text(s), nil
	}
	return t
}

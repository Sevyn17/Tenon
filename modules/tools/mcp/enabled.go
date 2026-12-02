package mcp

// MCP 服务的启用记录（Mortise 客户端改进 M11，配置T14；docs/50 5.1「使用分开」）。只有全局一份（Mortise docs/89 K8：MCP 只有全局）。
//
// 记录放在用户级目录的 mcp-enabled.toml（appid.Home()，如 ~/.<app>/mcp-enabled.toml）：
//
//	[global]
//	disabled = ["github"]  # 停用
//
// 没写 = 启用。运行时启动（workspace.reload）时读一次：改了记录要重建运行时才生效；服务实例由资源管理器保留，重建时不重启。
// 旧版按工作区记的 [workspaces.*] 覆盖不再生效：读到时记一条警告并忽略。
//
// 不放进 mcp.toml：那是定义（可能拷给别人、由管理页整体改写），启用记录是本机状态，两者生命周期不同。

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/Sevyn17/tenon/pkg/wsfs"
	"github.com/Sevyn17/tenon/runtime/appid"
)

// EnableGlobal 启用记录的范围（EnabledStatus.Scope）：只有全局。
const EnableGlobal = "global"

// EnabledFile 启用记录的文件名（在用户级目录下）。
const EnabledFile = "mcp-enabled.toml"

// Enabled 启用记录。Path 空 = <appid.Home()>/mcp-enabled.toml（调用时取）。
type Enabled struct {
	Path string
}

// EnabledStatus 一个服务的有效启用状态。Scope 是让它停用的那条记录的范围（启用时为空）。
type EnabledStatus struct {
	Enabled bool
	Scope   string
}

var enabledMu sync.Mutex // 同一进程里读改写串行

type enabledList struct {
	Disabled []string `toml:"disabled,omitempty"`
}

type enabledFile struct {
	Global enabledList `toml:"global"`
	// Workspaces 旧版按工作区的覆盖：只读出来告警，不生效，写回时丢掉。
	Workspaces map[string]any `toml:"workspaces,omitempty"`
}

func (e *Enabled) path() string {
	if e.Path != "" {
		return e.Path
	}
	return appid.UserPath(EnabledFile) // 宿主可改位置（apphost.Paths.MCPEnabled）
}

func (e *Enabled) read() (enabledFile, error) {
	var f enabledFile
	p := e.path()
	if p == "" {
		return f, nil
	}
	if _, err := toml.DecodeFile(p, &f); err != nil && !os.IsNotExist(err) {
		return enabledFile{}, fmt.Errorf("读 %s：%w", p, err)
	}
	if len(f.Workspaces) > 0 {
		slog.Warn("mcp: 启用记录里按工作区的覆盖已不生效（MCP 只有全局），已忽略", "file", p)
	}
	return f, nil
}

// Statuses 一次读文件，给出这些服务的有效状态。nil 接收者或读失败时全部启用（读失败同时返回错误）。
func (e *Enabled) Statuses(names []string) (map[string]EnabledStatus, error) {
	out := make(map[string]EnabledStatus, len(names))
	var f enabledFile
	var err error
	if e != nil {
		enabledMu.Lock()
		f, err = e.read()
		enabledMu.Unlock()
	}
	for _, n := range names {
		if slices.Contains(f.Global.Disabled, n) {
			out[n] = EnabledStatus{Scope: EnableGlobal}
		} else {
			out[n] = EnabledStatus{Enabled: true}
		}
	}
	return out, err
}

// Set 改一条记录并写回。scope 只能是 global（空 = global）。
func (e *Enabled) Set(name string, enabled bool, scope string) error {
	if e == nil {
		return fmt.Errorf("没有 MCP 启用记录")
	}
	if scope != "" && scope != EnableGlobal {
		return fmt.Errorf("scope 只能是 %s，得到 %q", EnableGlobal, scope)
	}
	p := e.path()
	if p == "" {
		return fmt.Errorf("取不到用户目录，无法保存 MCP 启用记录")
	}
	enabledMu.Lock()
	defer enabledMu.Unlock()
	f, err := e.read()
	if err != nil {
		return err
	}
	f.Global.Disabled = toggle(f.Global.Disabled, name, !enabled)
	f.Workspaces = nil
	var b strings.Builder
	b.WriteString("# MCP 服务启用记录（mcp 管理页维护）：[global] disabled 列出停用的服务。\n")
	if err := toml.NewEncoder(&b).Encode(f); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return wsfs.WriteAtomic(p, []byte(b.String()))
}

// toggle 有序去重地加入或去掉 name。
func toggle(xs []string, name string, in bool) []string {
	xs = slices.DeleteFunc(slices.Clone(xs), func(x string) bool { return x == name })
	if in {
		xs = append(xs, name)
		sort.Strings(xs)
	}
	return xs
}

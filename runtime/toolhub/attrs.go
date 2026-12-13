package toolhub

// 工具管理器定义的通用工具属性与沙箱词汇（thin-kernel-plan §2.3）：
// 工具插件、权限插件、沙箱插件都按这里的名字通信，彼此不 import。

import (
	"encoding/json"
	"fmt"
	"github.com/Sevyn17/tenon/runtime/ext"
	"os/exec"
)

const (
	// AttrWorkspace 本工具只能改工作区内的文件（路径已在工具内限定）。
	AttrWorkspace = "workspace_confined"
	// AttrSandboxed 本工具的执行受沙箱约束，参数可带 sandbox_permissions。
	AttrSandboxed = "sandboxed"
	// AttrWritePath 本工具会写参数里指定的单个文件：值为参数中路径字段的名字（如 "path"）。
	// 文件检查点据此在调用前后精确快照该文件（docs/50 M9）。
	AttrWritePath = "write_path"
	// AttrReadPath 本工具读参数里指定的本机路径：值为参数中路径字段的名字（如 "path"）。
	// 权限层据此判断本次调用读的是不是会话工作目录之外的路径（Mortise docs/98 6.1 第 3 条）。
	// 只给带本机路径参数的读类工具声明；读工件、记忆、会话这类不碰本机路径的工具不声明。
	AttrReadPath = "read_path"
	// AttrMayWrite 本工具可能改工作区里任意文件（shell、扩展进程、非只读 MCP），值为 true。
	// 文件检查点据此在调用前后扫描工作区。run_code 不设：它的子调用各自经过调用栈。
	AttrMayWrite = "may_write_files"
	// AttrCommandArg 本工具在工作区执行参数里某个字段的命令行：值为该字段名（如 "command"）。
	// 文件检查点据此把能保守判定为只读的命令免去前后扫描（回合末补扫兜底）。只和 AttrMayWrite 一起用。
	AttrCommandArg = "command_arg"
	// AttrBackgroundTask 本工具读取或控制已在后台运行的工作（后台 job 的输出、终止等），
	// 那些工作可能在调用返回后还在写文件；值为 true。文件检查点据此在回合末补扫工作区。
	AttrBackgroundTask = "background_task"
)

// 效果类别（06 - 工具权限设计方案 §二）：权限项的 Item.Class 取这些值，权限插件按它查封顶表。
// 原先工具上另有一份 Attrs["effect"]，与 Item.Class 重复且没有读取方（2026-11-04 审查 P2），已删。
const (
	EffectRead        = "read"
	EffectWrite       = "write"
	EffectExec        = "exec"
	EffectNetwork     = "network"
	EffectInteract    = "interact"
	EffectSpawn       = "spawn"
	EffectCollab      = "collab"
	EffectOrchestrate = "orchestrate"
	EffectExternal    = "external"
)

// Effects 全部效果类别。
var Effects = []string{EffectRead, EffectWrite, EffectExec, EffectNetwork, EffectInteract,
	EffectSpawn, EffectCollab, EffectOrchestrate, EffectExternal}

// SandboxMode 沙箱模式。
type SandboxMode string

const (
	SandboxReadOnly       SandboxMode = "read-only"
	SandboxWorkspaceWrite SandboxMode = "workspace-write"
	SandboxFull           SandboxMode = "danger-full-access"
)

// ParseSandboxMode 校验模式名（空 = workspace-write）。
func ParseSandboxMode(s string) (SandboxMode, error) {
	switch SandboxMode(s) {
	case SandboxReadOnly, SandboxWorkspaceWrite, SandboxFull:
		return SandboxMode(s), nil
	case "":
		return SandboxWorkspaceWrite, nil
	}
	return "", fmt.Errorf("sandbox: 未知模式 %q（read-only / workspace-write / danger-full-access）", s)
}

// Rank 宽度序：read-only 0、workspace-write 1、full 2；未知 -1。
func (m SandboxMode) Rank() int {
	switch m {
	case SandboxReadOnly:
		return 0
	case SandboxWorkspaceWrite:
		return 1
	case SandboxFull:
		return 2
	}
	return -1
}

// SandboxWider 报告 a 是否严格宽于 b。
func SandboxWider(a, b SandboxMode) bool { return a.Rank() > b.Rank() }

// RequestedSandbox 从工具参数取 sandbox_permissions（空 = 未申请）。
func RequestedSandbox(args json.RawMessage) (SandboxMode, error) {
	var a struct {
		P string `json:"sandbox_permissions"`
	}
	if err := json.Unmarshal(args, &a); err != nil || a.P == "" {
		return "", nil
	}
	return ParseSandboxMode(a.P)
}

// EffectiveSandbox 执行器侧核对：申请更宽的模式必须已获批准（纵深防御）。
func EffectiveSandbox(session SandboxMode, args json.RawMessage, approved bool) (SandboxMode, error) {
	req, err := RequestedSandbox(args)
	if err != nil {
		return "", err
	}
	if req == "" {
		return session, nil
	}
	if SandboxWider(req, session) && !approved {
		return "", fmt.Errorf("申请 %s 未获批准", req)
	}
	return req, nil
}

// Confiner 把子进程放进给定模式的沙箱（由沙箱插件实现，工具插件经服务取用）。
// root 是本次调用的会话工作目录（workspace-write 的可写根，按调用传，docs/89 §1.6）；空 = 会话没有目录。
// 返回的 cleanup 在 cmd.Start 之后调用；无法强制执行时返回错误，调用方必须拒绝执行。
type Confiner interface {
	Apply(cmd *exec.Cmd, mode SandboxMode, root string) (cleanup func(), err error)
}

// SandboxPolicy 按会话给出沙箱模式（由权限插件实现，沙箱 / shell 插件经服务取用）。
type SandboxPolicy interface {
	SandboxMode(sessionID string) SandboxMode
}

// SandboxApprover 可选：报告某次更宽沙箱申请是否已被会话规则批准（“本次会话内都允许”）。
// 由权限插件实现；沙箱 Guard 与 shell 据此免确认、放宽执行。
type SandboxApprover interface {
	AllowsSandbox(sessionID, tool string, args json.RawMessage, req SandboxMode) bool
}

// 沙箱相关服务的类型化键（审查 P1-48）：sandbox 组件提供 KeySandbox，permission 组件提供 KeySandboxPolicy。
var (
	KeySandbox       = ext.NewKey[Confiner](ext.ServiceSandbox)
	KeySandboxPolicy = ext.NewKey[SandboxPolicy](ext.ServicePermission)
)

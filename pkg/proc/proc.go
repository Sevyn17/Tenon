// Package proc 标准模块共用的子进程工具：选 shell、PowerShell 包装、杀进程树
// （2026-11-04 审查 P1-29：原先散在 shell、hooks、mcp 三处，只有 shell 杀进程树；
// hooks 超时会留下孙进程，mcp 的 npx 类服务关闭时子进程还占着管道）。
// 稳定公开 API（Mortise docs/62 K4）：标准模块与应用（如产品终端）共用，导出名与语义冻结；
// 只依赖标准库，不 import 本仓库其他包（见 runtime/assemble/deps_test.go）。
package proc

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// UTF8WarnPrefix 包装层没能把 PowerShell 输出切到 UTF-8 时，写到错误流的提示行的前缀；
// 调用方据此认出这一行、记一条调试日志并从输出里去掉（它不是命令的输出）。
const UTF8WarnPrefix = "tenon-proc: PowerShell 未能把输出切到 UTF-8："

// NoNativeWarnPrefix 最后一条命令失败、但没有运行过原生程序（$LASTEXITCODE 还是哨兵 $null）时，
// 包装层往错误流写的标记行前缀。PowerShell 里 $? 为假而原生程序没跑过，最常见的是带 -ErrorAction SilentlyContinue
// 的 cmdlet：错误被抑制、没有任何输出，退出码 1 不代表命令失败。调用方据此把它与「原生程序或脚本静默退出 1」
// （git diff --quiet、显式 exit 1，没有这一行）区分开。
const NoNativeWarnPrefix = "tenon-proc: 最后一条命令失败，但没有运行过原生程序："

// psUTF8 强制 PowerShell 以 UTF-8 输出（修中文 Windows 的 GBK 乱码）。
// 设置失败原先被 try/catch 吞掉，什么痕迹都不留；现在往错误流写一行提示（6.2 第 5 条）。
const psUTF8 = "try { [Console]::OutputEncoding=[System.Text.Encoding]::UTF8; $OutputEncoding=[System.Text.Encoding]::UTF8 } catch { try { [Console]::Error.WriteLine('" + UTF8WarnPrefix + "' + $_.Exception.Message) } catch {} }\n"

// psExitPre / psExitPost 让 PowerShell 的退出码等于最后一条命令的结果：最后一条是原生程序且失败时用它的真实退出码。
// 不加时 `powershell -Command` 把原生程序的任何非零退出码都报成 1（`cmd /c exit 2` → 1），
// 钩子的"退出码 2 = 阻止"在 Windows 上静默失效，shell 报给模型的退出码也失真（审查 P0-15）。
// 只在最后一条失败（$? 为假）时生效：成功仍是 0，cmdlet 失败仍是 1，显式 exit N 原样。
//
// 哨兵：$LASTEXITCODE 只有原生程序跑过才会被 PowerShell 赋值，前置把它置成 $null，
// 事后就能区分「有没有原生程序跑过」——跑过就只看 $LASTEXITCODE（6.1 第 2 条）。
// 原先置 0，区分不出「原生程序成功退出」与「没跑过原生程序」：原生程序退出 0、但往 stderr 写了东西并用
// 2>&1 合流时 $? 为假（python -m unittest、go test 的进度都走 stderr），包装层退出 1，测试全过也报 [退出码 1]。
// 代价：原生程序成功之后又有 cmdlet 失败时，$? 为假但 $LASTEXITCODE 是 0，按 0 退出（错误信息仍在输出里）。
// $? 为假且没跑过原生程序时退出 1，并往错误流写一行以 NoNativeWarnPrefix 开头的标记：
// 退出码 1 这时只说明「最后一个 cmdlet 失败了」，分不出错误被抑制与静默失败，由调用方按这行标记区分。
const (
	psExitPre  = "$global:LASTEXITCODE = $null\n"
	psExitPost = "\nif (-not $?) { if ($null -ne $global:LASTEXITCODE) { exit $global:LASTEXITCODE }; try { [Console]::Error.WriteLine('" + NoNativeWarnPrefix + "') } catch {}; exit 1 }"
)

// PSCommand 包装成 PowerShell -Command 的参数：utf8 为真时先切 UTF-8 输出；总是带真实退出码。
func PSCommand(c string, utf8 bool) string {
	if utf8 {
		return psUTF8 + psExitPre + c + psExitPost
	}
	return psExitPre + c + psExitPost
}

// PackagedApp 报告可执行文件是否是 Windows 商店（MSIX）打包应用的执行别名或包内文件。
// 打包应用跑在包容器里：不继承调用方的当前目录，%LOCALAPPDATA% 等目录被虚拟化成包内的私有视图，
// 看不到调用方刚建的目录和文件（2026-11-03 演示）。这类 shell 不能当执行环境，退回系统自带的 Windows PowerShell。
func PackagedApp(p string) bool {
	return strings.Contains(strings.ToLower(filepath.ToSlash(p)), "/windowsapps/")
}

// ShellArgv 返回把一条命令交给本平台 shell 执行的 argv 构造函数：
// Windows 用 pwsh（非商店版）或 powershell，包一层真实退出码；其他平台用 bash 或 sh。
func ShellArgv(utf8 bool) func(string) []string {
	if runtime.GOOS == "windows" {
		bin := "powershell"
		if p, err := exec.LookPath("pwsh"); err == nil && !PackagedApp(p) {
			bin = p
		}
		return func(c string) []string {
			return []string{bin, "-NoProfile", "-NonInteractive", "-Command", PSCommand(c, utf8)}
		}
	}
	bin := "sh"
	if p, err := exec.LookPath("bash"); err == nil {
		bin = p
	}
	return func(c string) []string { return []string{bin, "-c", c} }
}

// SetTree 让 cmd 被取消时杀整个进程树。cmd 必须由 exec.CommandContext 创建（Go 不允许给普通
// exec.Command 设 Cancel，Start 会报错）；普通命令用 Group，关闭时调 Kill。
func SetTree(cmd *exec.Cmd) {
	group(cmd)
	cmd.Cancel = func() error { return Kill(cmd) }
}

// Group 只把 cmd 放进新进程组（不设 Cancel），用于 exec.Command 创建、由调用方自己 Kill 的命令。
func Group(cmd *exec.Cmd) { group(cmd) }

// Kill 杀掉 cmd 的整个进程树（cmd 须已 SetTree / Group 并 Start）；没启动时什么都不做。
func Kill(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return killTree(cmd)
}

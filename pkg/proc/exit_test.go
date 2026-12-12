package proc

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 包装层的退出码（6.1 第 2 条）：跑过原生程序就只看它的 $LASTEXITCODE，不让「$? 为假」把成功的命令判成失败。
// 原生程序往 stderr 写东西、再用 2>&1 合流时 $? 为假（python -m unittest、go test 的进度都走 stderr），
// 原先包装层在这时退出 1：测试全过也报 [退出码 1]。
func TestPSCommandExitCode(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("包装层只包 PowerShell")
	}
	run := func(c string) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		a := ShellArgv(true)(c)
		cmd := exec.CommandContext(ctx, a[0], a[1:]...)
		err := cmd.Run()
		if err == nil {
			return 0
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("%q：%v", c, err)
		}
		return ee.ExitCode()
	}
	for _, tc := range []struct {
		name string
		cmd  string
		want int
	}{
		// 原生程序退出 0、stderr 有输出并 2>&1 合流：成功（改前是 1）。
		{"原生程序写 stderr 且退出 0", `cmd /c "echo boom 1>&2 & exit /b 0" 2>&1`, 0},
		// 原生程序失败：真实退出码原样传出（钩子靠 2 = 阻止）。
		{"原生程序退出 2", `cmd /c exit 2`, 2},
		{"原生程序退出 7", `cmd /c exit 7`, 7},
		// 后面还有成功的 cmdlet：整条命令成功。
		{"原生程序失败后接成功的 cmdlet", `cmd /c exit 7; echo after`, 0},
		// 没跑过原生程序、cmdlet 失败：仍是 1（工具层另按「退出码 1 且没有任何输出」处理）。
		{"cmdlet 失败且没有原生程序", `Get-Item -Path "C:\nonexistent-xyz-123" -ErrorAction SilentlyContinue`, 1},
		{"cmdlet 成功", `echo ok`, 0},
	} {
		if got := run(tc.cmd); got != tc.want {
			t.Errorf("%s：%q 的退出码应为 %d，得到 %d", tc.name, tc.cmd, tc.want, got)
		}
	}
}

// 包装层在「$? 为假且没跑过原生程序」时往错误流写一行标记（6.1 第 2 条补）：调用方靠它区分
// 「错误被抑制的 cmdlet」与「原生程序 / 脚本静默退出 1」。
func TestPSCommandNoNativeMarker(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("包装层只包 PowerShell")
	}
	run := func(c string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		a := ShellArgv(true)(c)
		cmd := exec.CommandContext(ctx, a[0], a[1:]...)
		var se bytes.Buffer
		cmd.Stderr = &se
		_ = cmd.Run()
		return se.String()
	}
	if se := run(`Get-Item -Path "C:\nonexistent-xyz-123" -ErrorAction SilentlyContinue`); !strings.Contains(se, NoNativeWarnPrefix) {
		t.Errorf("cmdlet 失败且没有原生程序时应写标记行：%q", se)
	}
	for _, c := range []string{`cmd /c exit 1`, `exit 1`, `echo ok`, `cmd /c exit 1; echo after`} {
		if se := run(c); strings.Contains(se, NoNativeWarnPrefix) {
			t.Errorf("%q 不应写标记行：%q", c, se)
		}
	}
}

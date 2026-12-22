package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

func shellTool(s *Shell, name string) *toolhub.Tool {
	for _, t := range s.Tools() {
		if t.Spec.Name == name {
			return t
		}
	}
	return nil
}

func callT(t *testing.T, s *Shell, name, args string) (string, bool) {
	t.Helper()
	return callInSession(t, s, "", name, args)
}

func callInSession(test *testing.T, shell *Shell, sessionID, name, args string) (string, bool) {
	test.Helper()
	out, err := shellTool(shell, name).Call(context.Background(), &toolhub.Cx{SessionID: sessionID}, json.RawMessage(args))
	if err != nil {
		test.Fatal(err)
	}
	var sb strings.Builder
	for _, p := range out.Content {
		sb.WriteString(p.Text)
	}
	return sb.String(), out.Status == session.ToolError
}

func waitJobSuccess(test *testing.T, shell *Shell, sessionID, id string) string {
	test.Helper()
	var collected strings.Builder
	deadline := time.Now().Add(2 * time.Minute)
	for {
		output, failed := callInSession(test, shell, sessionID, "job_output", `{"id":"`+id+`","wait":true,"timeout":5}`)
		if failed {
			test.Fatalf("读取 job 失败（id=%s）：%q", id, output)
		}
		if strings.HasSuffix(output, "["+id+" 已结束，退出码 0]") {
			collected.WriteString(output)
			return collected.String()
		}
		status := strings.LastIndex(output, "\n["+id+" 运行中")
		if status < 0 {
			test.Fatalf("job 应正常结束（id=%s）: %q", id, output)
		}
		collected.WriteString(output[:status])
		if !time.Now().Before(deadline) {
			test.Fatalf("job 2 分钟内没有结束（id=%s）: %q", id, collected.String())
		}
	}
}

func q(s string) string { b, _ := json.Marshal(s); return string(b) }

// 平台无关的命令片段。
func sleepCmd(sec int) string {
	if runtime.GOOS == "windows" {
		return "Start-Sleep -Seconds " + itoa(sec)
	}
	return "sleep " + itoa(sec)
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// shell 命令在工作目录里执行，不论用哪个 shell（2026-11-03 演示：商店版 pwsh 不继承进程当前目录，
// 相对路径全部落到它的安装目录，模型误判 write_file「没写进去」）。工作目录名带空格与引号。
func TestShellRunsInWorkdir(t *testing.T) {
	// 放在 %LOCALAPPDATA% 下：商店版 pwsh 对这里做了包内虚拟化，复现条件与演示时一致
	// （%TEMP% 下的 t.TempDir() 复现不出来）。
	base := t.TempDir()
	if la := os.Getenv("LOCALAPPDATA"); runtime.GOOS == "windows" && la != "" {
		var err error
		if base, err = os.MkdirTemp(la, "tenon-shelltest-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(base) })
	}
	root := filepath.Join(base, `my 'proj'`)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "marker.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewShell(root)
	cmd := "ls marker.md"
	if runtime.GOOS == "windows" {
		cmd = "(Get-Location).Path; Test-Path marker.md"
	}
	out, isErr := callT(t, s, "shell", `{"command":`+q(cmd)+`}`)
	if isErr {
		t.Fatalf("命令失败：%q", out)
	}
	if runtime.GOOS == "windows" && (!strings.Contains(out, root) || !strings.Contains(out, "True")) {
		t.Fatalf("应在工作目录 %s 里执行：%q", root, out)
	}
}

func TestShellForegroundUTF8AndExitCode(t *testing.T) {
	s := NewShell(t.TempDir())
	out, isErr := callT(t, s, "shell", `{"command":`+q("echo 你好")+`}`)
	if isErr || !strings.Contains(out, "你好") || !strings.Contains(out, "[退出码 0]") {
		t.Fatalf("中文输出或退出码错: %q", out)
	}
	out, isErr = callT(t, s, "shell", `{"command":"exit 3"}`)
	if !isErr || !strings.Contains(out, "[退出码 3]") {
		t.Fatalf("非零退出应为错误并带退出码: %q", out)
	}
}

// 超时后及时返回，并杀掉进程树（不等到 sleep 自己结束）。
//
// 计时从「主进程写出的标记」起算：命令的第一句往工作目录写 started.marker，从它的修改时间到调用返回，
// 就是「进程已起来 → 超时到点 → 杀进程树 → 返回」这一段。原先从调用前算起，把创建 cmd 与 powershell
// 两个进程的耗时也算了进去：满载时这部分就能占满 15 秒（2026-12-11：超时后未及时返回 19.27s），与被测性质无关。
//
// timeout 从 1 秒调到 5 秒，再放宽到 10 秒（2026-12-11）：缺省 shell 是 Windows PowerShell 5.1（pwsh 是商店打包版时
// 退回它）时，从启动到写出标记实测空载 1.5–3.5 秒、48 / 144 个忙等进程（cmd 循环 ping 回环地址）下 4–9 秒、
// 3 个全量 go test 并行加 24 个忙等下约 12–36 秒；1 秒的超时下进程还没来得及写标记就被终止，命令根本没跑起来
// （实测 15/15 次都没有标记），计时无从谈起。5 秒在上一轮四种负载下有 7/24（空载）、8/24（3×go test + 24 忙等）、
// 3/24（144 忙等）走降级路径；本轮重写的负载脚本下 8 秒是 0/24、9/24、2/24、10/24，10 秒是 0/24、1/24、4/24、
// 5/24（依次为空载、48 忙等、144 忙等、3×go test + 24 忙等；最后一档 PowerShell 启动本身就要十几秒，8 秒与 10 秒
// 都压不住，降级路径仍会被走到）。sleep 仍是 30 秒，不杀进程树的回归仍会表现为从标记起约 30 秒 > 15 秒；
// 10 秒下从标记到返回实测最大 7.2 秒（空载），离 15 秒上限还有近 8 秒。
//
// 降级路径：进程没来得及写标记就被超时终止（或根本没启动）时没有标记文件，无法从标记起算。这时只断言工具
// 报的是超时错误本身（见 timedOut），并把「进程未在超时前启动，仅断言报超时」和实测启动耗时记进日志，方便
// 发现这条路径被频繁走到。两条路径都要求报超时：工具没报超时就返回算失败。
//
// 「杀了进程树」用心跳直接验证（2026-12-11）：命令先起一个后代进程，每 100ms 以内往 heartbeat.log 追加一行，
// 再写标记，然后主进程睡 30 秒。调用返回后等 1.5 秒，心跳文件不得再增长——子进程还活着就一定会再写。
// 原先只靠「从标记到返回 ≤ 15 秒」这一条：把 cmd.Cancel 换成空函数后，Go 的 WaitDelay（10 秒）兜底会在
// 返回前杀掉主进程，5 秒超时下从标记起约 13.6 秒 < 15 秒，用例照样通过（实测 15.08s；10 秒超时下空载时
// 这一条也会超）；旧用例同样抓不到，不是上一轮
// 削弱的。心跳必须由后代进程写：WaitDelay 兜底只杀主进程，主进程一死它写的心跳就停了，断言会漏掉这个回归。
func TestShellTimeoutKillsTree(t *testing.T) {
	const timeout = 10
	dir := t.TempDir()
	s := NewShell(dir)
	const marker, beat, pidFile = "started.marker", "heartbeat.log", "child.pid"
	t.Cleanup(func() { killHeartbeat(filepath.Join(dir, pidFile)) })
	start := time.Now()
	out, isErr := callT(t, s, "shell", `{"command":`+q(heartbeatCmd(marker, beat, pidFile))+`,"timeout":`+itoa(timeout)+`}`)
	if !timedOut(out, isErr, timeout) {
		t.Fatalf("应报超时（超时 %d 秒）: isErr=%v %q", timeout, isErr, out)
	}
	st, err := os.Stat(filepath.Join(dir, marker))
	if err != nil {
		t.Logf("进程未在超时前启动，仅断言报超时：%d 秒内没有写出标记 %s（%v；本次调用耗时 %v）；实测启动耗时 %s",
			timeout, marker, err, time.Since(start), startupToMarker(t, s, dir, marker))
		return
	}
	d := time.Since(st.ModTime())
	if d < 0 {
		t.Fatalf("标记文件 %s 的修改时间晚于调用返回（文件系统时间戳不可信）：%v", marker, d)
	}
	// 直接断言：调用返回时子进程必须已经死了。先量心跳文件大小，等 1.5 秒再量一次；子进程还活着就一定会再写。
	beatPath := filepath.Join(dir, beat)
	before := fileSize(beatPath)
	time.Sleep(heartbeatWait)
	if after := fileSize(beatPath); after > before {
		t.Fatalf("调用返回后子进程仍在写心跳 %s（%d → %d 字节）：超时只杀了主进程，进程树没杀干净", beat, before, after)
	}
	if d > 15*time.Second {
		t.Fatalf("超时后未及时返回: %v", d)
	}
	if before == 0 {
		t.Logf("心跳文件 %s 在返回时为空：子进程没来得及写第一行，本次没有验证到子进程已死（负载高时可能出现）", beat)
	}
	t.Logf("从标记到返回 %v；返回时心跳 %d 字节，其后 %v 没有增长", d, before, heartbeatWait)
}

// heartbeatWait 调用返回后观察心跳的时长：子进程每 100ms 写一行，1.5 秒足够看出它是否还活着。
const heartbeatWait = 1500 * time.Millisecond

// heartbeatCmd 被测命令：先起一个后代进程往 beat 追加心跳（并把它的 pid 记进 pidFile，回归时供清理用），
// 再写标记，然后主进程睡 30 秒（不杀进程树的回归仍会表现为从标记起约 30 秒 > 15 秒）。
//
// 子进程在写标记之前起：标记存在就说明子进程已经在进程表里。Windows 的杀树先拍快照再杀主进程，快照之后
// 才创建的子进程会漏掉；标记不存在（进程没来得及跑起来）时没有这条保证，所以降级路径不做心跳断言。
func heartbeatCmd(marker, beat, pidFile string) string {
	if runtime.GOOS == "windows" {
		// cmd 没有 100ms 级的等待手段（timeout / choice 要控制台，waitfor / ping -n 2 是一秒起），
		// 用 ping 回环地址把循环压到每轮几十毫秒（实测约 50 行/秒，占不到三分之一个核）；
		// 3000 轮（空载约一分钟，比主进程的 30 秒长）后自己退出，兜住没被杀掉的泄漏。
		return "$p = Start-Process -FilePath cmd -NoNewWindow -PassThru -ArgumentList " +
			"'/c @echo off & for /l %i in (1,1,3000) do (echo x>>" + beat + " & ping -n 1 127.0.0.1 >nul)'; " +
			"Set-Content -Path " + pidFile + " -Value $p.Id; " +
			"echo x > " + marker + "; " + sleepCmd(30)
	}
	// 类 Unix：子 shell 每 100ms 追加一行，600 行（60 秒）后自己退出。
	return "(i=0; while [ $i -lt 600 ]; do echo x >> " + beat + "; sleep 0.1; i=$((i+1)); done) & " +
		"echo $! > " + pidFile + "; echo x > " + marker + "; " + sleepCmd(30)
}

// killHeartbeat 回归时（进程树没杀干净）心跳子进程还活着：按 pidFile 里记的 pid 结束它，不留下后台进程。
// 正常路径下它早已被杀，这里什么都不做（读不到 pid、进程已不在都忽略）。
func killHeartbeat(pidFile string) {
	b, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	digits := strings.FieldsFunc(string(b), func(r rune) bool { return r < '0' || r > '9' })
	if len(digits) == 0 {
		return
	}
	pid, err := strconv.Atoi(digits[0])
	if err != nil {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

// fileSize 文件字节数；不存在算 0。
func fileSize(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.Size()
	}
	return 0
}

// timedOut 工具报的是超时错误本身：结果状态是错误，且文本是超时文案。shell 工具没有超时哨兵错误——超时经
// ToolError 状态加「[超时 N 秒，已终止进程树]」（进程已启动）或「[超时 N 秒，命令未启动]」（启动前就到期）
// 报出，Call 不返回 Go error——所以按状态加精确文案匹配，等价于 errors.Is 匹配超时哨兵。
func timedOut(out string, isErr bool, sec int) bool {
	if !isErr {
		return false
	}
	i := strings.Index(out, fmt.Sprintf("[超时 %d 秒", sec))
	if i < 0 {
		return false
	}
	rest := out[i:]
	return strings.HasPrefix(rest, fmt.Sprintf("[超时 %d 秒，已终止进程树]", sec)) ||
		strings.HasPrefix(rest, fmt.Sprintf("[超时 %d 秒，命令未启动]", sec))
}

// startupToMarker 实测缺省 shell 从启动到执行第一句（写出标记）要多久；测不到时返回说明。
func startupToMarker(t *testing.T, s *Shell, dir, marker string) string {
	start := time.Now()
	out, isErr := callT(t, s, "shell", `{"command":`+q("echo x > "+marker)+`}`)
	st, err := os.Stat(filepath.Join(dir, marker))
	if err != nil {
		return fmt.Sprintf("未测到（探测调用耗时 %v，isErr=%v，%q）", time.Since(start), isErr, out)
	}
	return st.ModTime().Sub(start).String()
}

// 截止时间在进程启动前就到了：报超时，不报「无法执行命令」（2026-12-03：满载时 1 秒的 timeout 在
// exec.Cmd.Start 之前用完，Start 返回 context deadline exceeded，TestShellTimeoutKillsTree 偶发失败）。
// 用替换的 argv 在构造命令时睡过截止时间，确定地走到这条路径。
func TestShellTimeoutBeforeStart(t *testing.T) {
	s := NewShell(t.TempDir())
	argv := s.argv
	s.argv = func(c string) []string { time.Sleep(1500 * time.Millisecond); return argv(c) }
	out, isErr := callT(t, s, "shell", `{"command":"echo hi","timeout":1}`)
	if !isErr || !strings.Contains(out, "超时 1 秒") || strings.Contains(out, "无法执行") {
		t.Fatalf("启动前超时应报超时: %q", out)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.argv = func(c string) []string { cancel(); return argv(c) }
	o, err := shellTool(s, "shell").Call(ctx, &toolhub.Cx{}, json.RawMessage(`{"command":"echo hi"}`))
	if err != nil || o.Status != session.ToolError || !strings.Contains(o.Content[0].Text, "已取消") {
		t.Fatalf("启动前取消应报已取消: %+v %v", o, err)
	}
}

// 后台 job：启动 → 等待输出 → 增量读 → kill。
//
// 2026-11-12：修了两个「负载高时才会暴露」的脆弱点（本地全量测试曾偶发失败一次，
// 12.79s 后报 step2 断言不符；此后单跑/包内/race/重负载 30+ 次均未复现）：
//
//  1. 原先硬编码 "job-1" / "job-2" 假定 job 编号从 1 开始且严格递增。
//     但 job id 来自 Shell.seq，是**同一 Shell 实例**内的全局计数——
//     将来若有别的用例共用/污染实例，或实现改成复用编号，断言就会错。
//     改成从启动输出里解析实际 id。
//
//  2. 原先 sleepCmd(1) 只有 1 秒，wait=true timeout=20。负载高时 PowerShell 启动
//     本身就要几百毫秒，1 秒的 sleep 可能来不及让 echo end 落进缓冲就被 Wait 关闭，
//     于是「已结束」出现了但输出不全。改成 sleep 2 秒（给启动留余量），
//     并把等待上限从 20 秒降到 10 秒（失败时更快暴露，不是靠等满）。
func TestShellBackgroundJob(t *testing.T) {
	s := NewShell(t.TempDir())
	defer s.Close()
	// 从启动输出解析 job id，不假定它是 job-1。
	jobID := func(out string) string {
		t.Helper()
		i := strings.Index(out, "job-")
		if i < 0 {
			t.Fatalf("应返回 job id: %q", out)
		}
		rest := out[i+len("job-"):]
		n := 0
		for n < len(rest) && rest[n] >= '0' && rest[n] <= '9' {
			n++
		}
		if n == 0 {
			t.Fatalf("job id 缺编号: %q", out)
		}
		return "job-" + rest[:n]
	}

	cmd := "echo start; " + sleepCmd(2) + "; echo end"
	out, _ := callT(t, s, "shell", `{"command":`+q(cmd)+`,"background":true}`)
	id1 := jobID(out)
	// 等到 job 真的结束：每次 wait 最多 5 秒，没结束就把这段增量记下再等。原先只等一次 10 秒，
	// 默认把「PowerShell 启动 + 2 秒 sleep + 退出」算进 10 秒墙钟里；机器满载时（2026-12-03 复现：
	// CPU 100%，-count=20 -cpu 1,4 失败 29/40）启动就要好几秒，等满 10 秒时 job 还在跑，
	// 返回「运行中」被当成输出不全。现在断言的是真正的性质：结束那次之前的增量拼起来是全部输出，
	// 各段不重复，结束标记只在 job 结束后出现。
	got := waitJobSuccess(t, s, "", id1)
	if strings.Count(got, "start") != 1 || strings.Count(got, "end") != 1 {
		t.Fatalf("结束前各次读到的增量拼起来应是全部输出、且不重复（id=%s）: %q", id1, got)
	}
	out, _ = callT(t, s, "job_output", `{"id":"`+id1+`"}`)
	if strings.Contains(out, "start") {
		t.Fatalf("再次读取不应重复旧输出: %q", out)
	}

	// 长任务被 kill。
	out, _ = callT(t, s, "shell", `{"command":`+q(sleepCmd(60))+`,"background":true}`)
	id2 := jobID(out)
	if id2 == id1 {
		t.Fatalf("两个 job 的 id 应不同: %s / %s", id1, id2)
	}
	out, isErr := callT(t, s, "job_kill", `{"id":"`+id2+`"}`)
	if isErr || !strings.Contains(out, "已终止") {
		t.Fatalf("kill 失败（id=%s）: %q", id2, out)
	}
	if _, isErr := callT(t, s, "job_output", `{"id":"job-9999"}`); !isErr {
		t.Fatal("不存在的 job 应报错")
	}
}

func TestTailBuf(t *testing.T) {
	b := &tailBuf{cap: 4}
	b.Write([]byte("abcdef"))
	s, off, dropped := b.since(0)
	if s != "cdef" || off != 6 || dropped != 2 {
		t.Fatalf("得 %q %d %d", s, off, dropped)
	}
	b.Write([]byte("g"))
	if s, _, _ := b.since(off); s != "g" {
		t.Fatalf("增量读错: %q", s)
	}
}

// 6.1 第 2 条：原生程序退出 0、但 stderr 有输出并用 2>&1 合流（python -m unittest、go test 的进度都走 stderr）——
// $? 为假，但命令没失败：退出码应为 0、状态应为成功。
func TestShellNativeStderrNotFailure(t *testing.T) {
	s := NewShell(t.TempDir())
	cmd := `sh -c 'echo boom >&2; exit 0' 2>&1`
	if runtime.GOOS == "windows" {
		cmd = `cmd /c "echo boom 1>&2 & exit /b 0" 2>&1`
	}
	out, isErr := callT(t, s, "shell", `{"command":`+q(cmd)+`}`)
	if isErr || !strings.Contains(out, "[退出码 0]") {
		t.Fatalf("原生程序退出 0（stderr 已合流）不应判成错误: isErr=%v %q", isErr, out)
	}
}

// 6.1 第 2 条：最后一条是带 -ErrorAction SilentlyContinue 的 cmdlet——错误被抑制、没有任何输出，
// 包装层仍因 $? 为假退出 1。工具层按「退出码 1 + 包装层标记了没有运行过原生程序 + 其余输出为空」当成功处理，
// 并说明原因；包装层那行标记不进结果。
func TestShellSilentCmdletNotFailure(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("-ErrorAction SilentlyContinue 是 PowerShell 的写法")
	}
	s := NewShell(t.TempDir())
	out, isErr := callT(t, s, "shell", `{"command":`+q(`Get-Item -Path "C:\nonexistent-xyz-123" -ErrorAction SilentlyContinue`)+`}`)
	if isErr || !strings.Contains(out, "退出码 1") || !strings.Contains(out, "按成功处理") {
		t.Fatalf("没有任何输出的退出码 1 应按成功处理并说明原因: isErr=%v %q", isErr, out)
	}
	if strings.Contains(out, "tenon-proc") {
		t.Fatalf("包装层的标记行不应出现在结果里: %q", out)
	}
}

// 6.1 第 2 条（补）：原生程序或脚本静默退出 1 仍是错误——工具层只对「包装层标记了没有运行过原生程序」
// 且输出为空的退出码 1 按成功处理，git diff --quiet、显式 exit 1 这类静默失败不能被当成成功。
func TestShellSilentNativeExit1StaysError(t *testing.T) {
	s := NewShell(t.TempDir())
	native := `sh -c 'exit 1'`
	if runtime.GOOS == "windows" {
		native = `cmd /c exit 1`
	}
	for name, cmd := range map[string]string{"原生程序静默退出 1": native, "显式 exit 1": `exit 1`} {
		out, isErr := callT(t, s, "shell", `{"command":`+q(cmd)+`}`)
		if !isErr || !strings.Contains(out, "[退出码 1]") {
			t.Errorf("%s：应报错误: isErr=%v %q", name, isErr, out)
		}
	}
}

// 真失败不能被上一条规则吞掉：退出码非 0 且有输出，或退出码不是 1，照旧报错误。
func TestShellRealFailureStaysError(t *testing.T) {
	s := NewShell(t.TempDir())
	noisy, other := `sh -c 'echo oops; exit 1'`, `sh -c 'exit 3'`
	if runtime.GOOS == "windows" {
		noisy, other = `cmd /c "echo oops & exit /b 1"`, `cmd /c exit 3`
	}
	if out, isErr := callT(t, s, "shell", `{"command":`+q(noisy)+`}`); !isErr || !strings.Contains(out, "[退出码 1]") {
		t.Fatalf("退出码 1 且有输出应报错误: isErr=%v %q", isErr, out)
	}
	if out, isErr := callT(t, s, "shell", `{"command":`+q(other)+`}`); !isErr || !strings.Contains(out, "[退出码 3]") {
		t.Fatalf("退出码 3 应报错误: isErr=%v %q", isErr, out)
	}
}

// 工具描述写明后台 job 的生命周期（6.6 第 23 条）：智能体当时以为「会话结束、我停手，进程都活不了」，
// 实际是它自己 job_kill 的——用户想保留的服务被它停掉。
func TestShellDescriptionExplainsJobLifecycle(t *testing.T) {
	d := shellTool(NewShell(t.TempDir()), "shell").Spec.Description
	for _, want := range []string{"属于本进程", "会话结束不终止", "进程退出与运行时重建时", "不要 job_kill"} {
		if !strings.Contains(d, want) {
			t.Errorf("shell 工具描述应写明 %q：%q", want, d)
		}
	}
}

// 工具描述写明 Windows PowerShell 5.1 非交互下 Invoke-WebRequest 的用法（6.6 第 35 条）：
// 5.1 非交互模式不加 -UseBasicParsing 会失败（11-27 自测报告 3 次）。
func TestShellDescriptionExplainsInvokeWebRequest(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell 5.1 的限制")
	}
	d := shellTool(NewShell(t.TempDir()), "shell").Spec.Description
	for _, want := range []string{"5.1", "Invoke-WebRequest", "-UseBasicParsing", "python"} {
		if !strings.Contains(d, want) {
			t.Errorf("shell 工具描述应写明 %q：%q", want, d)
		}
	}
}

// 工具描述写明 2>&1 与 -ErrorAction SilentlyContinue 对结果判定的影响（6.1 第 2 条）。
func TestShellDescriptionExplainsExitCodeRules(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("这两种写法的影响是 PowerShell 特有的")
	}
	d := shellTool(NewShell(t.TempDir()), "shell").Spec.Description
	for _, want := range []string{"2>&1", "-ErrorAction SilentlyContinue", "退出码 1 按成功处理"} {
		if !strings.Contains(d, want) {
			t.Errorf("shell 工具描述应写明 %q：%q", want, d)
		}
	}
}

// 6.2 第 5 条：中文 Windows 上 Windows PowerShell 5.1 的报错按 GBK 编码写出（解析报错时包装层还没来得及把输出
// 切到 UTF-8），原先把字节直接当 UTF-8 用，整段变成替换字符。现在先按 UTF-8 校验，不合法再用 GBK 回退解码。
// 用 cmd / type（cat）直接吐 GBK 字节、不经 PowerShell 包装层，与报错由 PowerShell 宿主直接写出的情形一致。
func TestShellGBKOutput(t *testing.T) {
	dir := t.TempDir()
	want := "所在位置 行:3 字符: 20"
	gbk, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(want))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gbk.txt"), gbk, 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewShell(dir)
	defer s.Close()
	if runtime.GOOS == "windows" {
		s.argv = func(string) []string { return []string{"cmd", "/c", "type gbk.txt"} }
	} else {
		s.argv = func(string) []string { return []string{"sh", "-c", "cat gbk.txt"} }
	}
	out, isErr := callT(t, s, "shell", `{"command":"x"}`)
	if isErr || !strings.Contains(out, want) {
		t.Fatalf("前台：GBK 编码的中文输出应可读: isErr=%v %q", isErr, out)
	}
	// 后台 job 的增量读走同一条解码路径。
	out, _ = callT(t, s, "shell", `{"command":"x","background":true}`)
	i := strings.Index(out, "job-")
	if i < 0 {
		t.Fatalf("应返回 job id: %q", out)
	}
	id := out[i:]
	if j := strings.IndexAny(id, "（ "); j > 0 {
		id = id[:j]
	}
	out = waitJobSuccess(t, s, "", id)
	if !strings.Contains(out, want) {
		t.Fatalf("后台 job：GBK 编码的中文输出应可读（id=%s）: %q", id, out)
	}
}

// 原生程序的退出码原样报给模型（审查 P0-15：Windows PowerShell 原先一律报 1）。
func TestShellNativeExitCode(t *testing.T) {
	s := NewShell(t.TempDir())
	cmd := "cmd /c exit 7"
	if runtime.GOOS != "windows" {
		cmd = "sh -c 'exit 7'"
	}
	out, isErr := callT(t, s, "shell", `{"command":`+q(cmd)+`}`)
	if !isErr || !strings.Contains(out, "[退出码 7]") {
		t.Fatalf("原生程序退出码应为 7: %q", out)
	}
	if runtime.GOOS == "windows" {
		out, isErr = callT(t, s, "shell", `{"command":`+q("cmd /c exit 7; echo after")+`}`)
		if isErr || !strings.Contains(out, "[退出码 0]") {
			t.Fatalf("最后一条成功时退出码应为 0: %q", out)
		}
	}
}

// 后台 job 属于启动它的会话；结束且输出读完后清理（2026-11-04 审查 P1-9）。
func TestJobScopedToSession(t *testing.T) {
	s := NewShell(t.TempDir())
	defer s.Close()
	call := func(sid, name, args string) string {
		output, _ := callInSession(t, s, sid, name, args)
		return output
	}
	if out := call("A", "shell", `{"command":`+q("echo hi")+`,"background":true}`); !strings.Contains(out, "job-1") {
		t.Fatalf("应启动 job-1: %q", out)
	}
	if out := call("B", "job_output", `{"id":"job-1","wait":true,"timeout":20}`); !strings.Contains(out, "不存在") {
		t.Fatalf("别的会话不应读到: %q", out)
	}
	if out := call("B", "job_kill", `{"id":"job-1"}`); !strings.Contains(out, "不存在") {
		t.Fatalf("别的会话不应杀掉: %q", out)
	}
	if out := waitJobSuccess(t, s, "A", "job-1"); !strings.Contains(out, "hi") || !strings.Contains(out, "已结束") {
		t.Fatalf("本会话应读到输出: %q", out)
	}
	s.mu.Lock()
	n := len(s.jobs)
	s.mu.Unlock()
	if n != 0 {
		t.Fatalf("结束且读完的 job 应清理，还剩 %d 个", n)
	}
}

// 进程已正常退出、残留子进程占着输出管道：WaitDelay 到点后返回已读到的输出与退出码 0，并注明可能不全，
// 不报"无法执行命令"（docs/89 K12 压测 200 并发时偶见 exec: WaitDelay expired before I/O complete）。
//
// 计时从「主进程退出前的信号」算起：命令的最后一步往工作目录写标记文件 main-exit.marker，
// 从它的修改时间到调用返回，就是「主进程已收尾 → WaitDelay 到点 → 返回」这一段。
// 原先从调用前算起，把创建 cmd 与 powershell 两个进程的耗时也算了进去：满载时这部分就要好几秒
// （2026-12-11：负载下同一调用 0.45–1.2s，负载高峰 4.7s，全量并行时 7.18s；3 秒上限里大半是进程启动，与被测性质无关）。
// 残留子进程睡 4 秒：不设 WaitDelay、一直等它退出的话，从标记算起至少 4 秒，一定超过下面的 2 秒。
func TestShellWaitDelayKeepsOutput(t *testing.T) {
	old := waitDelay
	waitDelay = 300 * time.Millisecond
	defer func() { waitDelay = old }()
	// 残留子进程以该目录为当前目录：不用 t.TempDir（清理时目录被占用），自己等它退出后再删。
	dir, err := os.MkdirTemp("", "shell-waitdelay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(200 * time.Millisecond)
		}
	})
	s := NewShell(dir)
	const marker = "main-exit.marker"
	if runtime.GOOS == "windows" {
		s.argv = func(string) []string {
			return []string{"cmd", "/c", "start /b powershell -NoProfile -Command Start-Sleep -Seconds 4 & echo pipe-held & echo x>" + marker}
		}
	} else {
		s.argv = func(string) []string { return []string{"sh", "-c", "sleep 4 & echo pipe-held & echo x>" + marker} }
	}
	out, isErr := callT(t, s, "shell", `{"command":"x"}`)
	st, err := os.Stat(filepath.Join(dir, marker))
	if err != nil {
		t.Fatalf("主进程应在退出前写出标记文件 %s：%v", marker, err)
	}
	// 主进程写完标记到退出只有几毫秒，所以这个时长略多于 WaitDelay（满载实测 0.31–0.46s）。
	d := time.Since(st.ModTime())
	if d < 0 {
		t.Fatalf("标记文件 %s 的修改时间晚于调用返回（文件系统时间戳不可信）：%v", marker, d)
	}
	if d > 2*time.Second {
		t.Fatalf("主进程退出后应在 WaitDelay（%v）后返回，不等残留子进程（它还要 4 秒才退出）：%v", waitDelay, d)
	}
	if isErr || !strings.Contains(out, "pipe-held") || !strings.Contains(out, "[退出码 0]") || !strings.Contains(out, "输出可能不全") {
		t.Fatalf("应返回已读到的输出、退出码 0 并注明可能不全：%q", out)
	}
}

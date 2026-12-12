// Package shell 提供 shell / job_output / job_kill 三个工具：
// 执行命令、读后台任务输出、终止后台任务。
package shell

// 5.3：shell / job_output / job_kill（docs/90 - 归档/20 - 插件/10 - 命令执行.md）。
// 每次调用新进程；超时或取消时杀整个进程树；后台 job 只存在于本进程内存。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Sevyn17/tenon/pkg/proc"
	"github.com/Sevyn17/tenon/runtime/session"
	"github.com/Sevyn17/tenon/runtime/tasks"
	"github.com/Sevyn17/tenon/runtime/toolhub"
)

// shell 相关默认值。
const (
	ShellTimeout    = 120 * time.Second
	ShellMaxTimeout = 600 * time.Second
	ShellMaxOutput  = 4 << 20 // 前台输出内存上限（保留尾部）
	JobBuffer       = 1 << 20 // 每个后台 job 保留的尾部输出
	JobWait         = 30 * time.Second
)

// tailBuf 只保留最近 cap 字节的并发安全缓冲。环形：写满后覆盖最旧的字节，不再重分配
// （2026-11-04 审查 P1-44：原先写满后每次写都把整段 cap 字节复制一遍，大输出命令开销是 O(总量 × cap)）。
type tailBuf struct {
	mu    sync.Mutex
	cap   int
	ring  []byte // 长度增长到 cap 后固定
	total int64  // 累计写入字节；下一个字节写在 ring[total % cap]
}

func (b *tailBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if b.cap <= 0 {
		b.total += int64(n)
		return n, nil
	}
	if len(p) > b.cap { // 只有最后 cap 字节留得下
		b.total += int64(len(p) - b.cap)
		p = p[len(p)-b.cap:]
		if len(b.ring) < b.cap {
			// 这次写会覆盖全部 cap 字节：直接转成满环，按 total % cap 定位
			// （未满时追加是从 ring[0] 起放，与跳过后的 total 对不上）。
			b.ring = append(b.ring, make([]byte, b.cap-len(b.ring))...)
		}
	}
	if len(b.ring) < b.cap { // 还没写满：追加，满了再转成环
		room := b.cap - len(b.ring)
		k := min(room, len(p))
		b.ring = append(b.ring, p[:k]...)
		b.total += int64(k)
		p = p[k:]
	}
	for len(p) > 0 {
		pos := int(b.total % int64(b.cap))
		k := copy(b.ring[pos:], p)
		b.total += int64(k)
		p = p[k:]
	}
	return n, nil
}

// since 返回自累计偏移 off 起的输出、新偏移、被丢弃的字节数。
// size 累计写入的字节数。
func (b *tailBuf) size() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}

func (b *tailBuf) since(off int64) (string, int64, int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	first := b.total - int64(len(b.ring))
	var dropped int64
	if off < first {
		dropped, off = first-off, first
	}
	n := int(b.total - off)
	if n <= 0 {
		return "", b.total, dropped
	}
	if len(b.ring) < b.cap { // 未写满：按顺序存放
		return string(b.ring[len(b.ring)-n:]), b.total, dropped
	}
	start := int(off % int64(b.cap))
	out := make([]byte, 0, n)
	if start+n <= b.cap {
		out = append(out, b.ring[start:start+n]...)
	} else {
		out = append(out, b.ring[start:]...)
		out = append(out, b.ring[:n-(b.cap-start)]...)
	}
	return string(out), b.total, dropped
}

// Shell 一组共享后台 job 表的 shell 工具。
type Shell struct {
	Root string
	// argv 构造命令行（测试可替换）；默认按平台选 pwsh/powershell 或 bash/sh。
	argv func(command string) []string
	// Sandbox 可空（= 不受限）。非空时每次执行按会话模式或已批准的申请放进沙箱，无法强制执行则拒绝（不降级）。
	Sandbox toolhub.Confiner
	// Mode 会话沙箱模式（Sandbox 非空时使用）。
	Mode toolhub.SandboxMode
	// ModeFor 可空：按会话取沙箱模式（权限档位切换后即时生效）；空则用 Mode。
	ModeFor func(sessionID string) toolhub.SandboxMode
	// Approver 可空：会话规则批准的更宽沙箱申请按已批准执行。
	Approver toolhub.SandboxApprover
	// 以下开关零值 = 开启（插件配置 strip_ansi / deny_hint / intro，plugin-switch-plan §2.2）。
	KeepANSI   bool // 不去终端控制序列
	NoDenyHint bool // 不追加沙箱拒绝提示
	NoIntro    bool // 工具描述不带平台语法说明
	// Tasks 可空：后台 job 开始 / 结束时登记（Mortise docs/62 K2）；空则不报。
	Tasks tasks.Sink

	mu   sync.Mutex
	seq  int
	jobs map[string]*job
}

type job struct {
	id string
	// session 启动它的会话：只有同一会话能读 / 杀（2026-11-04 审查 P1-9：原先键全局，A 会话能操作 B 的 job）。
	session string
	command string
	buf     *tailBuf
	read    int64
	done    chan struct{}
	exit    int
	err     error
	cancel  context.CancelFunc
	started time.Time
	// killed job_kill / Close 主动终止过：结束时登记为 stopped 而不是 failed。
	killed atomic.Bool
}

// stop 主动终止 job（记下是被终止的，供任务登记区分 stopped）。
func (j *job) stop() {
	j.killed.Store(true)
	j.cancel()
}

// taskTitleMax 任务标题（命令行）最多保留的字符数。
const taskTitleMax = 200

// task 当前快照（任务登记用）。ended 为真时按退出情况给终态。
func (j *job) task(ended bool) tasks.Task {
	title := j.command
	if r := []rune(title); len(r) > taskTitleMax {
		title = string(r[:taskTitleMax]) + "…"
	}
	t := tasks.Task{ID: j.session + "/" + j.id, Session: j.session, Kind: tasks.KindShell, Title: title,
		Status: tasks.Running, Started: j.started}
	if !ended {
		return t
	}
	t.Ended = time.Now()
	switch {
	case j.killed.Load():
		t.Status, t.Summary = tasks.Stopped, "已终止"
	case j.err != nil:
		t.Status, t.Summary = tasks.Failed, j.err.Error()
	case j.exit != 0:
		t.Status, t.Summary = tasks.Failed, fmt.Sprintf("退出码 %d", j.exit)
	default:
		t.Status, t.Summary = tasks.Done, "退出码 0"
	}
	if j.err == nil {
		code := j.exit
		t.ExitCode = &code
	}
	return t
}

// NewShell 构造 shell 工具组。
func NewShell(root string) *Shell {
	if root != "" {
		root, _ = filepath.Abs(root)
	}
	return &Shell{Root: root, argv: defaultArgv(), jobs: map[string]*job{}}
}

func defaultArgv() func(string) []string { return proc.ShellArgv(true) }

// Tools 返回 shell、job_output、job_kill。
func (s *Shell) Tools() []*toolhub.Tool {
	tail := map[string]any{toolhub.AttrPreview: "tail", toolhub.AttrBackgroundTask: true}
	return []*toolhub.Tool{
		{
			// 描述里写明后台 job 的生命周期（6.6 第 23 条）：它属于本进程，会话结束不终止。
			Spec: session.ToolSpec{Name: "shell",
				Description: fmt.Sprintf(s.intro()+"返回合并的 stdout/stderr 与退出码。每次调用是新进程，已在工作目录执行（不必先 cd），cd 与环境变量不保留。timeout 秒（默认 %d，最大 %d），超时杀整个进程树。长时间运行（服务、监听）用 background:true，返回 job id，再用 job_output 读取输出、job_kill 终止。后台 job 属于本进程：会话结束不终止，进程退出与运行时重建时全部终止；用户要保留的服务不要 job_kill。", int(ShellTimeout.Seconds()), int(ShellMaxTimeout.Seconds())),
				Schema:      json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout":{"type":"integer","description":"超时秒数"},"background":{"type":"boolean","description":"后台运行，立即返回 job id"},"sandbox_permissions":{"type":"string","enum":["read-only","workspace-write","danger-full-access"],"description":"仅在命令被沙箱拒绝后使用：为本次调用申请更宽的沙箱，需要用户批准"}},"required":["command"]}`)},
			Risk:    toolhub.Dangerous,
			Timeout: ShellMaxTimeout + 10*time.Second,
			Attrs: map[string]any{toolhub.AttrPreview: "tail", toolhub.AttrSandboxed: true, toolhub.AttrMayWrite: true,
				toolhub.AttrCommandArg: "command"},
			Items: []string{ItemExec},
			Call:  s.callShell,
		},
		{
			Spec: session.ToolSpec{Name: "job_output",
				Description: "读取后台 job 自上次读取以来的新输出与状态。wait:true 时等到 job 结束或 timeout 秒（默认 30）。",
				Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"wait":{"type":"boolean"},"timeout":{"type":"integer"}},"required":["id"]}`)},
			Risk:    toolhub.Read,
			Timeout: ShellMaxTimeout + 10*time.Second,
			Attrs:   tail,
			Items:   []string{ItemJob},
			Call:    s.callOutput,
		},
		{
			Spec: session.ToolSpec{Name: "job_kill",
				Description: "终止一个后台 job（连同其子进程）。",
				Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)},
			Risk:  toolhub.Write,
			Attrs: map[string]any{toolhub.AttrBackgroundTask: true},
			Items: []string{ItemJob},
			Call:  s.callKill,
		},
	}
}

// dir 本次调用的起点：会话工作目录；会话没有目录时用构造时给的 Root（测试、嵌入方），都没有时用用户目录（docs/89 §3.3）。
func (s *Shell) dir(cx *toolhub.Cx) string {
	if cx != nil && cx.Ctx != nil {
		if d := cx.Ctx.Workdir(); d != "" {
			return d
		}
	}
	if s.Root != "" {
		return s.Root
	}
	h, _ := os.UserHomeDir()
	return h
}

// root 本次调用的沙箱可写根：会话工作目录（或构造时的 Root）；空 = 无目录会话。
func (s *Shell) root(cx *toolhub.Cx) string {
	if cx != nil && cx.Ctx != nil {
		if d := cx.Ctx.Workdir(); d != "" {
			return d
		}
	}
	return s.Root
}

func (s *Shell) command(ctx context.Context, cx *toolhub.Cx, command string, out *tailBuf) *exec.Cmd {
	a := s.argv(command)
	cmd := exec.CommandContext(ctx, a[0], a[1:]...)
	cmd.Dir = s.dir(cx)
	cmd.Stdout, cmd.Stderr = out, out
	proc.SetTree(cmd)
	proc.NoWindow(cmd) // 非交互、输出走管道：不要控制台窗口（终端走 pty，不经这里）
	// WaitDelay 只在进程已退出、但还有子进程占着 stdout/stderr 管道时生效（否则 Wait 会一直挂着）。
	// 它到点会关掉管道，**可能截断最后一段还没读到的输出**——D3 的「等待结束后输出不全」
	// 就是高负载下 2 秒不够、尾部被切断。放宽到 10 秒：正常情况进程退出后管道立刻 EOF，
	// 不会等满；只有残留子进程才走这条路径，宁可多等也不要丢输出。
	cmd.WaitDelay = waitDelay
	return cmd
}

// waitDelay 见 command；变量便于测试缩短。
var waitDelay = 10 * time.Second

func (s *Shell) approved(cx *toolhub.Cx, raw json.RawMessage) bool {
	if cx == nil {
		return false
	}
	if cx.Approved {
		return true
	}
	if s.Approver == nil || cx.Tool == nil {
		return false
	}
	req, err := toolhub.RequestedSandbox(raw)
	return err == nil && req != "" && s.Approver.AllowsSandbox(cx.SessionID, cx.Tool.Spec.Name, raw, req)
}

// confine 按沙箱模式包装 cmd；返回的 cleanup 在 Start 之后调用。
func (s *Shell) confine(cmd *exec.Cmd, cx *toolhub.Cx, raw json.RawMessage) (func(), error) {
	if s.Sandbox == nil {
		return func() {}, nil
	}
	approved := s.approved(cx, raw)
	base := s.Mode
	if s.ModeFor != nil && cx != nil {
		base = s.ModeFor(cx.SessionID)
	}
	mode, err := toolhub.EffectiveSandbox(base, raw, approved)
	if err != nil {
		return nil, err
	}
	return s.Sandbox.Apply(cmd, mode, s.root(cx))
}

func exitCode(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return -1, err
}

func (s *Shell) callShell(ctx context.Context, cx *toolhub.Cx, raw json.RawMessage) (toolhub.Output, error) {
	var a struct {
		Command    string `json:"command"`
		Timeout    int    `json:"timeout"`
		Background bool   `json:"background"`
	}
	if err := json.Unmarshal(raw, &a); err != nil || a.Command == "" {
		return toolhub.Failf("参数不合法：需要 command"), nil
	}
	if a.Background {
		return s.startJob(a.Command, cx, raw)
	}
	to := ShellTimeout
	if a.Timeout > 0 {
		to = min(time.Duration(a.Timeout)*time.Second, ShellMaxTimeout)
	}
	rctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	buf := &tailBuf{cap: ShellMaxOutput}
	cmd := s.command(rctx, cx, a.Command, buf)
	cleanup, err := s.confine(cmd, cx, raw)
	if err != nil {
		return toolhub.Failf("%v（命令未执行）", err), nil
	}
	if err := cmd.Start(); err != nil {
		cleanup()
		// 截止时间在进程启动前就到了（负载高时构造命令、找可执行文件就用完了 1 秒级的 timeout）：
		// exec.Cmd.Start 直接返回 ctx.Err()。这是超时 / 取消，不是命令无法执行，按同样的口径报。
		switch {
		case errors.Is(rctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
			return failText(fmt.Sprintf("[超时 %d 秒，命令未启动]", int(to.Seconds()))), nil
		case ctx.Err() != nil:
			return failText("[已取消，命令未启动]"), nil
		}
		return toolhub.Failf("无法执行命令：%v", err), nil
	}
	cleanup()
	stop := s.watch(cx, buf)
	code, err := exitCode(cmd.Wait())
	stop()
	// ErrWaitDelay：进程已正常退出（退出码 0），只是残留子进程占着管道、WaitDelay 到点关了管道。
	// 进程结果是确定的，返回已读到的输出并注明可能不全，而不是报"无法执行命令"（K12 压测 200 并发时偶见）。
	pipeCut := errors.Is(err, exec.ErrWaitDelay)
	if pipeCut {
		code, err = 0, nil
	}
	text, total, dropped := buf.since(0)
	_ = total
	data := []byte(text)
	if dropped > 0 {
		data = data[trimPartialHead(data):]
	}
	text, noNative, _ := decodeChunk(data)
	text = s.clean(text)
	if dropped > 0 {
		text = fmt.Sprintf("…（前 %d 字节已丢弃）\n", dropped) + text
	}
	if pipeCut {
		text += fmt.Sprintf("\n[进程已退出，但输出管道在 %d 秒内未关闭（可能有残留子进程），输出可能不全]", int(waitDelay.Seconds()))
	}
	switch {
	case errors.Is(rctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
		return failText(text + fmt.Sprintf("\n[超时 %d 秒，已终止进程树]", int(to.Seconds()))), nil
	case ctx.Err() != nil:
		return failText(text + "\n[已取消，进程树已终止]"), nil
	case err != nil:
		return toolhub.Failf("无法执行命令：%v", err), nil
	}
	// 退出码 1 + 包装层标记了「没有运行过原生程序」+ 其余输出为空（标准输出与错误流都为空）：按成功处理。
	// 典型来源是最后一条为带 -ErrorAction SilentlyContinue 的 cmdlet——错误被抑制，但 $? 仍为假，
	// 包装层退出 1（6.1 第 2 条）。没有标记的退出码 1（原生程序或脚本静默退出 1）照旧报错误。
	empty := strings.TrimSpace(text) == ""
	text += fmt.Sprintf("\n[退出码 %d]", code)
	switch {
	case code == 0:
		return toolhub.Text(text), nil
	case code == 1 && noNative && empty:
		return toolhub.Text(text + "，但最后一条命令失败时没有运行过原生程序（常见于 -ErrorAction SilentlyContinue 把错误抑制掉了）、标准输出与错误流都为空：按成功处理"), nil
	default:
		return failText(text + s.hint(cx, raw, text)), nil
	}
}

// 执行中输出的采样（界面实时显示，F12）：每 ProgressEvery 取一次缓冲尾部，变了才报。
var (
	ProgressEvery = 500 * time.Millisecond
	ProgressBytes = 2 << 10
	ProgressLines = 20
)

// watch 前台命令运行期间定时把输出尾部交给 cx.Progress；返回的函数停止采样并等它退出。没人看时什么都不做。
func (s *Shell) watch(cx *toolhub.Cx, buf *tailBuf) func() {
	if cx == nil || cx.Progress == nil {
		return func() {}
	}
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		t := time.NewTicker(ProgressEvery)
		defer t.Stop()
		var seen int64
		for {
			select {
			case <-done:
				return
			case <-t.C:
				text, total, _ := buf.since(max(buf.size()-int64(ProgressBytes), 0))
				if total == seen {
					continue
				}
				seen = total
				cx.Progress(tailLines(s.text([]byte(text), true), ProgressLines))
			}
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}

// tailLines 最后 n 行（统一换行、去掉末尾空行）。
func tailLines(t string, n int) string {
	t = strings.TrimRight(strings.ReplaceAll(t, "\r\n", "\n"), "\n")
	lines := strings.Split(t, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// denyHint 沙箱内命令输出像“拒绝访问”时，提示模型可申请一次更宽的沙箱（需用户批准）。
func (s *Shell) denyHint(cx *toolhub.Cx, raw json.RawMessage, out string) string {
	if s.Sandbox == nil {
		return ""
	}
	base := s.Mode
	if s.ModeFor != nil && cx != nil {
		base = s.ModeFor(cx.SessionID)
	}
	mode, err := toolhub.EffectiveSandbox(base, raw, s.approved(cx, raw))
	if err != nil || mode == toolhub.SandboxFull || !looksDenied(out) {
		return ""
	}
	next := toolhub.SandboxWorkspaceWrite
	if mode == toolhub.SandboxWorkspaceWrite {
		next = toolhub.SandboxFull
	}
	hint := ""
	if strings.Contains(strings.ToLower(out), "spawn eperm") {
		// 写受限令牌下 node/libuv 的命名管道 stdio 打不开（已知限制，见 docs/90 - 归档/20 - 插件/06 - 沙箱.md）
		hint = "node 在沙箱内不能用管道启动子进程；"
	}
	return fmt.Sprintf("\n[可能被沙箱 %s 拒绝：%s如确需越出，用同一命令加 sandbox_permissions:%q 重试，需用户批准，仅本次有效]", mode, hint, next)
}

func looksDenied(s string) bool {
	l := strings.ToLower(s)
	for _, k := range []string{"access is denied", "access to the path", "permission denied", "unauthorizedaccess", "拒绝访问", "operation not permitted", "read-only file system", "spawn eperm"} {
		if strings.Contains(l, k) {
			return true
		}
	}
	return false
}

// stripANSI 去掉终端控制序列（颜色、光标移动、OSC 标题等），只影响返回给模型的文本
// （docs/01 - 设计文档/03 - 约束清单.md“shell / job_output 输出清洗”）。
// 单次执行的输出不是增量读，尾部残缺的序列直接丢掉。
func stripANSI(s string) string {
	out, _ := stripANSIHolding(s)
	return out
}

// stripANSIHolding 同 stripANSI，另外返回**末尾需要留到下次读取的原始字节数**：
// 尾部残缺的转义序列（读到一半，下次才补齐）不能在这里吞掉，否则它后面的正常文本
// 会被当成序列参数丢掉——job_output 按增量读，切点可能正好落在 ESC 与终止字节之间，
// 这是 D3 偶发失败的根因。调用方用返回的字节数回退读偏移，下次连同新输出一起拼。
func stripANSIHolding(s string) (string, int) {
	if !strings.ContainsRune(s, 0x1b) && !strings.ContainsRune(s, 0x9b) {
		return s, 0
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c != 0x1b {
			// 8 位 CSI（U+009B，UTF-8 为 C2 9B）
			if c == 0xc2 && i+1 < len(s) && s[i+1] == 0x9b {
				n := skipCSI(s, i+2)
				if n < 0 { // 残缺：余下全部留到下次
					return b.String(), len(s) - i
				}
				i = n
				continue
			}
			if c == 0xc2 && i+1 >= len(s) { // 可能是 U+009B 的前半，留着
				return b.String(), len(s) - i
			}
			b.WriteByte(c)
			i++
			continue
		}
		if i+1 >= len(s) { // 末尾残缺的 ESC，留着
			return b.String(), len(s) - i
		}
		switch s[i+1] {
		case '[':
			n := skipCSI(s, i+2)
			if n < 0 {
				return b.String(), len(s) - i
			}
			i = n
		case ']', 'P', '_', '^', 'X': // OSC / DCS / APC / PM / SOS：到 BEL 或 ST 为止
			j := i + 2
			for j < len(s) && s[j] != 0x07 && !(s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\') {
				j++
			}
			switch {
			case j >= len(s):
				// 没等到终止符：可能是残缺，也可能是真的没结束。留到下次读补齐。
				return b.String(), len(s) - i
			case s[j] == 0x07:
				i = j + 1
			default:
				i = j + 2
			}
		default:
			i += 2 // 两字节序列，如 ESC = / ESC >
		}
	}
	return b.String(), 0
}

// skipCSI 跳过参数 / 中间字节，返回终止字节（0x40–0x7E）之后的位置；
// 没有终止字节（被读取边界切断）返回 -1，调用方据此保留原文。
func skipCSI(s string, j int) int {
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
		j++
	}
	if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
		return j + 1
	}
	return -1
}

func failText(s string) toolhub.Output {
	o := toolhub.Text(s)
	o.Status = session.ToolError
	return o
}

func (s *Shell) startJob(command string, cx *toolhub.Cx, raw json.RawMessage) (toolhub.Output, error) {
	ctx, cancel := context.WithCancel(context.Background())
	j := &job{session: sessionOf(cx), command: command, buf: &tailBuf{cap: JobBuffer}, done: make(chan struct{}), cancel: cancel, started: time.Now()}
	cmd := s.command(ctx, cx, command, j.buf)
	cleanup, err := s.confine(cmd, cx, raw)
	if err != nil {
		cancel()
		return toolhub.Failf("%v（命令未执行）", err), nil
	}
	err = cmd.Start()
	cleanup()
	if err != nil {
		cancel()
		return toolhub.Failf("无法启动命令：%v", err), nil
	}
	s.mu.Lock()
	s.seq++
	j.id = "job-" + strconv.Itoa(s.seq)
	s.jobs[j.id] = j
	s.mu.Unlock()
	sink := s.Tasks
	if sink != nil {
		sink.Started(j.task(false))
	}
	go func() {
		j.exit, j.err = exitCode(cmd.Wait())
		cancel()
		if sink != nil { // 先登记再 close(done)：job_kill / Close 返回时登记已发出
			sink.Ended(j.task(true))
		}
		close(j.done)
	}()
	return toolhub.Text(fmt.Sprintf("已在后台启动 %s（pid %d）。用 job_output 读取输出，job_kill 终止。", j.id, cmd.Process.Pid)), nil
}

func sessionOf(cx *toolhub.Cx) string {
	if cx == nil {
		return ""
	}
	return cx.SessionID
}

// lookup 取本会话的 job；别的会话的 job 按不存在处理。
func (s *Shell) lookup(id, session string) (*job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok || j.session != session {
		return nil, false
	}
	return j, true
}

// Tail 实现 tasks.Reader：按任务 id（"<会话>/job-N"）读后台 job 输出的最后 max 字节（去控制序列）。
// 只读，不推进 job_output 的读偏移；job 已被回收时 ok 为 false。
func (s *Shell) Tail(id string, max int) (string, int64, bool) {
	i := strings.LastIndexByte(id, '/')
	if i < 0 {
		return "", 0, false
	}
	j, ok := s.lookup(id[i+1:], id[:i])
	if !ok {
		return "", 0, false
	}
	if max <= 0 {
		max = JobBuffer
	}
	total := j.buf.size()
	start := total - int64(max)
	if start < 0 {
		start = 0
	}
	text, _, dropped := j.buf.since(start)
	start += dropped
	for k := 0; k < utf8.UTFMax && len(text) > 0 && !utf8.RuneStart(text[0]); k++ { // 不从多字节字符中间开始
		text, start = text[1:], start+1
	}
	return s.text([]byte(text), true), start, true
}

// forget 已结束、输出已读完的 job 从表里删掉（每个占最多 JobBuffer 字节，原先从不回收）。
func (s *Shell) forget(j *job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobs[j.id] == j {
		delete(s.jobs, j.id)
	}
}

func (s *Shell) callOutput(ctx context.Context, cx *toolhub.Cx, raw json.RawMessage) (toolhub.Output, error) {
	var a struct {
		ID      string `json:"id"`
		Wait    bool   `json:"wait"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolhub.Failf("参数不合法：%v", err), nil
	}
	j, ok := s.lookup(a.ID, sessionOf(cx))
	if !ok {
		return toolhub.Failf("job %s 不存在（进程重启后后台任务已丢失；已结束的 job 读完输出后即清理）", a.ID), nil
	}
	if a.Wait {
		to := JobWait
		if a.Timeout > 0 {
			to = min(time.Duration(a.Timeout)*time.Second, ShellMaxTimeout)
		}
		t := time.NewTimer(to)
		select {
		case <-j.done:
		case <-t.C:
		case <-ctx.Done():
		}
		t.Stop()
	}
	s.mu.Lock() // 读偏移只由本函数推进
	chunk, next, dropped := j.buf.since(j.read)
	data := []byte(chunk)
	// 解码（UTF-8 校验，非法用 GBK 回退）与清洗都会去掉一些字节，但**末尾没写完的不能算读完**：
	// 半个多字节字符（解码留到下次）和残缺的转义序列（清洗留到下次，见下）都要留到下次读取再拼，
	// 否则后半截会被当成另一种编码或序列参数吞掉。偏移的读和写必须是一个原子步骤，否则并发的两次
	// job_output 会各自读到旧偏移、再互相覆盖（后写的把前一次的推进冲掉，同一段输出被吐两次）。
	head := 0
	if dropped > 0 { // 缓冲被环形覆盖：保留段可能从半个字符开始
		head = trimPartialHead(data)
	}
	text, _, hold := decodeChunk(data[head:])
	text, ansiHold := s.cleanHolding(text)
	// next 是本段末尾的绝对偏移（累计写入字节），末尾要留到下次读的只有 hold（原始字节）与 ansiHold。
	// head 裁掉的是本段开头、已经返回过的续字节，不为它回退：回退会把本段末尾的字节下次重读一遍。
	// ansiHold 是**解码后**字符串里的字节数：UTF-8 原样解码时与原始字节一一对应；GBK 回退解码后不是——
	// 残缺的转义序列尾部含非 ASCII 字符时（只可能是没等到终止符的 OSC / DCS 类序列），偏移会多退几个字节，
	// 下次重读一小段。要按原始字节算得让解码器逐字符报告消耗的字节数，代价与风险都不值当，这里只记下限制。
	j.read = next - int64(hold) - int64(ansiHold)
	s.mu.Unlock()
	if dropped > 0 {
		text = fmt.Sprintf("…（%d 字节输出已超出缓冲被丢弃）\n", dropped) + text
	}
	select {
	case <-j.done:
		// 已结束：上面读到的就是剩余的全部输出，交出后清理。
		// 结束时进程不会再写，残缺的尾部不会再补齐——把它也算读完，否则这个 job 永远留着。
		s.mu.Lock()
		rest, _, _ := j.buf.since(j.read)
		s.mu.Unlock()
		if rest == "" || hold+ansiHold > 0 { // 结束时进程不会再写：残缺尾部也一并算读完，否则这个 job 永远留着
			s.forget(j)
		}
		status := fmt.Sprintf("[%s 已结束，退出码 %d]", j.id, j.exit)
		if j.err != nil {
			status = fmt.Sprintf("[%s 异常结束：%v]", j.id, j.err)
		}
		return toolhub.Text(text + "\n" + status), nil
	default:
		return toolhub.Text(text + fmt.Sprintf("\n[%s 运行中，已运行 %s]", j.id, time.Since(j.started).Round(time.Second))), nil
	}
}

func (s *Shell) callKill(_ context.Context, cx *toolhub.Cx, raw json.RawMessage) (toolhub.Output, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return toolhub.Failf("参数不合法：%v", err), nil
	}
	j, ok := s.lookup(a.ID, sessionOf(cx))
	if !ok {
		return toolhub.Failf("job %s 不存在", a.ID), nil
	}
	select {
	case <-j.done:
		s.forget(j)
		return toolhub.Text(fmt.Sprintf("%s 早已结束（退出码 %d）", j.id, j.exit)), nil
	default:
	}
	j.stop()
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
		return toolhub.Failf("已发送终止信号，%s 5 秒内未退出", j.id), nil
	}
	s.forget(j)
	return toolhub.Text(fmt.Sprintf("已终止 %s", j.id)), nil
}

// Close 终止全部后台 job（进程退出时调用）。
func (s *Shell) Close() {
	s.mu.Lock()
	js := make([]*job, 0, len(s.jobs))
	for _, j := range s.jobs {
		js = append(js, j)
	}
	s.mu.Unlock()
	for _, j := range js {
		j.stop()
	}
	for _, j := range js {
		select {
		case <-j.done:
		case <-time.After(5 * time.Second):
		}
	}
}

// shellIntro 按平台说明命令语法，避免模型在 PowerShell 里写 bash 语法；
// Windows 上顺带说明 Windows PowerShell 5.1 非交互下 Invoke-WebRequest 的用法（6.6 第 35 条）。
func shellIntro() string {
	if runtime.GOOS == "windows" {
		return "在工作目录执行一条 PowerShell 命令（不是 bash：不支持 <<<、heredoc、export、反引号命令替换；用 ; 分隔语句，用 $env:NAME 读写环境变量，用 2>&1 合并输出）。" +
			"本机没有 pwsh 时用的是 Windows PowerShell 5.1（非交互）：Invoke-WebRequest 要加 -UseBasicParsing，否则失败；或改用 python。" +
			"退出码取自最后一条命令：失败且跑过原生程序时用它的真实退出码，2>&1 把原生程序的 stderr 并进输出不影响判定；" +
			"最后一条是带 -ErrorAction SilentlyContinue 的 cmdlet 时错误被抑制、命令没有任何输出，退出码 1 按成功处理；" +
			"原生程序或脚本静默退出 1（git diff --quiet、显式 exit 1）仍报错误。"
	}
	return "在工作目录执行一条 bash 命令。"
}

func (s *Shell) intro() string {
	if s.NoIntro {
		return ""
	}
	return shellIntro()
}

func (s *Shell) clean(t string) string {
	if s.KeepANSI {
		return t
	}
	return stripANSI(t)
}

// cleanHolding 同 clean，另外告诉调用方末尾有多少**原始字节**是残缺的转义序列、
// 需要留到下次读取再拼（增量读场景）。保留这些字节的清洗结果里不含它们。
func (s *Shell) cleanHolding(t string) (string, int) {
	if s.KeepANSI {
		return t, 0
	}
	return stripANSIHolding(t)
}

func (s *Shell) hint(cx *toolhub.Cx, raw json.RawMessage, out string) string {
	if s.NoDenyHint {
		return ""
	}
	return s.denyHint(cx, raw, out)
}

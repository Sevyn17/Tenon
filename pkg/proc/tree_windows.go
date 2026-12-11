//go:build windows

package proc

import (
	"os/exec"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// group 新进程组（taskkill /T 按进程树杀，不依赖进程组，但新组让 Ctrl-C 不波及宿主）。
func group(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP // 合并：保留 NoWindow 等已设的字段
}

// 测试钩子（未导出；生产路径上恒为 nil，不执行任何东西）：见 tree_race_windows_test.go。
var (
	// beforeKillHook 在第一张快照之后、杀主进程之前调用：这时主进程还活着，可以在被测的窗口里创建子进程。
	beforeKillHook func()
	// afterSnapshotHook 在每一张快照之后、杀这张快照里的后代之前调用：这时后代还活着，可以创建孙进程。
	afterSnapshotHook func()
)

const (
	// killRounds 最多几轮「杀快照里的后代」。正常三轮以内结束；上限只防后代在被杀之前不停地创建子进程时杀不完。
	killRounds = 5
	// killWaitBudget 等被杀进程真正结束的总预算（一次 killTree 里所有等待共用一个截止时间）。
	// 正常是毫秒级；只有进程卡在内核里结束不掉时才会用满，Kill 最多因此多花这么多时间。
	killWaitBudget = 2 * time.Second
)

// killTree 杀整个进程树：拍一张快照、杀主进程，然后反复「杀快照里还没杀过的后代 → 等钉住的进程真正结束
// → 再拍一张快照」，直到一张「钉住的进程都已结束之后拍的」快照里没有新后代，或到轮数上限。
//
// 不用 taskkill /T：它是另一个进程，负载高时要几百毫秒到几秒，偶尔还会失败（退出码非零），
// 失败时退回只杀主进程就把孙进程留下、占着管道（2026-11-07 CI 全量并行下 proc.TestKillTree 偶发超时）；
// 快照 + TerminateProcess 是纯系统调用，快且不依赖外部程序。快照失败时才退回 taskkill。
//
// 为什么还要再拍快照（2026-12-11 修漏杀）：旧实现只按「杀主进程之前拍的那一张快照」杀后代，主进程（或
// 快照里的后代）在快照之后、被杀之前创建的子进程不在快照里，会漏杀；负载高时快照枚举变慢、窗口变大
// （modules/tools/shell 的 TestShellTimeoutKillsTree 在「3 个全量 go test + 24 个忙等进程」下 1/24 次失败）。
// 现在主进程被杀之后才创建（或正在创建中）的子进程，会被随后拍的快照拍到。TerminateProcess 是异步的：
// 每轮都等主进程和刚杀的后代真正结束再拍下一张，才拍得到它们在被杀之前创建的孩子。
//
// 钉住：主进程和每个后代被杀时都留着它的句柄直到 killTree 结束。句柄开着期间 pid 不会被新进程复用，
// 按 pid 找它的后代不会找错人。结束掉的进程随即从进程表里消失，所以后续快照都从「至今钉住的进程」出发
// 找后代（Windows 不改写子进程记的父 pid，父进程没了它仍找得到），而不是只从主进程出发。
// 钉不住的进程（已经不在了）之后不再当起点。
//
// 已知残留：killHold 返回 0 的进程（已经不在了）只进 seen、不进 pinned，主进程 hold 失败时同理。它后来
// 创建的子进程父 pid 指向它，而它已不在快照里，后续从 pinned 出发会断链、漏杀这些子进程。窗口比旧实现
// 窄得多（要先恰好在「拍到它」和「打开它」之间退出）；这里选了「宁可漏也不按可能被复用的 pid 杀」。
//
// 语义与 Unix 侧一致：「进程已经退出」算成功（见 tree_other.go 的说明）。
func killTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := uint32(cmd.Process.Pid)
	// 第一张快照在主进程还活着时拍，与修复前是同一张：快照失败时退回 taskkill /T 的路径因此不变。
	first, snapOK := descendants(pid)
	if beforeKillHook != nil {
		beforeKillHook()
	}
	var (
		pinned []uint32         // 钉住的进程：后续快照从它们出发找后代
		held   []syscall.Handle // 它们的句柄：killTree 结束才关
	)
	defer func() {
		for _, h := range held {
			syscall.CloseHandle(h)
		}
	}()
	root := hold(pid) // 先钉住主进程再杀
	if root != 0 {
		pinned = append(pinned, pid)
		held = append(held, root)
	}
	err := cmd.Process.Kill() // 先杀主进程：它不再派生子进程
	if !snapOK {
		// 快照失败：退回 taskkill /T，再不行只杀主进程。
		k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(int(pid)))
		NoWindow(k)
		if kerr := k.Run(); kerr != nil && err != nil {
			return err
		}
		return nil // 主进程 Kill 报错多半是它已自行退出，不算失败
	}
	deadline := time.Now().Add(killWaitBudget)
	// settled：这一轮用的快照是否拍在「钉住的进程都已结束」之后。第一轮用的快照拍在主进程被杀之前，
	// 永远不算；之后每一轮都在等上一轮杀掉的进程全部结束之后才拍。
	settled := false
	seen := map[uint32]bool{pid: true} // 不用再杀的：主进程自己，以及已经杀过的
	for round := 0; round < killRounds; round++ {
		kids := first
		if round > 0 {
			var ok bool
			if kids, ok = descendants(pinned...); !ok {
				return nil // 快照失败：主进程和已见到的后代都已杀过，taskkill 帮不上（主进程已经不在了）
			}
		}
		if afterSnapshotHook != nil {
			afterSnapshotHook()
		}
		fresh := 0
		for i := len(kids) - 1; i >= 0; i-- { // 深的先杀（叶子在前）
			if seen[kids[i]] {
				continue
			}
			seen[kids[i]] = true
			fresh++
			if h := killHold(kids[i]); h != 0 {
				pinned = append(pinned, kids[i])
				held = append(held, h)
			}
		}
		if fresh == 0 && settled {
			break // 这张快照拍在「钉住的进程都已结束」之后，里面没有新后代：树已经清干净
		}
		// 等主进程和刚杀的后代真正结束；预算用完就不再等，剩下的轮次只拍快照、杀新后代。
		settled = awaitHeld(held, deadline)
	}
	return nil
}

// descendants roots 及其全部后代（按层序：深的在后面），重复的只算一次。快照失败返回 false。
// roots 里已经结束的进程不影响结果：进程表里它们的后代仍记着它们的 pid。
func descendants(roots ...uint32) ([]uint32, bool) {
	snap, e := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if e != nil {
		return nil, false
	}
	defer syscall.CloseHandle(snap)
	children := map[uint32][]uint32{}
	var pe syscall.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	for e := syscall.Process32First(snap, &pe); e == nil; e = syscall.Process32Next(snap, &pe) {
		children[pe.ParentProcessID] = append(children[pe.ParentProcessID], pe.ProcessID)
	}
	seen := map[uint32]bool{}
	out := make([]uint32, 0, len(roots))
	for _, r := range roots {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for i := 0; i < len(out); i++ { // seen 兜住 pid 复用造成的环，不会无限展开
		for _, c := range children[out[i]] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out, true
}

// hold 打开进程句柄（可结束、可等待）；打不开（多半是已经退出）返回 0。
func hold(pid uint32) syscall.Handle {
	h, e := syscall.OpenProcess(syscall.PROCESS_TERMINATE|syscall.SYNCHRONIZE, false, pid)
	if e != nil {
		return 0
	}
	return h
}

// killHold 结束一个进程，把它的句柄留给调用方钉住它；钉不住时返回 0。
// 已经退出的进程 TerminateProcess 会报错，句柄照样留着：它把这个 pid 钉住，后面按 pid 找它的后代不会找错人。
func killHold(pid uint32) syscall.Handle {
	h := hold(pid)
	if h == 0 {
		// 钉不住（已经退出，或没有等待权限）：退回修复前的做法，只申请结束权限再结束一次。
		if t, e := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, pid); e == nil {
			syscall.TerminateProcess(t, 1)
			syscall.CloseHandle(t)
		}
		return 0
	}
	syscall.TerminateProcess(h, 1)
	return h
}

// awaitHeld 等 held 里的进程全部真正结束（每个最多等到 deadline），返回是否都已结束。
func awaitHeld(held []syscall.Handle, deadline time.Time) bool {
	all := true
	for _, h := range held {
		if !awaitHandle(h, deadline) {
			all = false
		}
	}
	return all
}

// awaitHandle 等进程句柄变成有信号（进程已结束），最多等到 deadline，返回它是否已经结束。
// 预算用完时只查一下不等待。
func awaitHandle(h syscall.Handle, deadline time.Time) bool {
	ms := time.Until(deadline).Milliseconds()
	if ms < 0 {
		ms = 0
	}
	s, err := syscall.WaitForSingleObject(h, uint32(ms))
	return err == nil && s == syscall.WAIT_OBJECT_0
}

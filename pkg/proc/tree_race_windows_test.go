//go:build windows

package proc

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 进程树漏杀的确定性回归测试（只跑 Windows：tree_windows.go 才有这个问题，类 Unix 按进程组杀，没有快照窗口）。
//
// 被测的窗口：旧实现拍完快照之后、杀主进程（或快照里的后代）之前，它又创建了子进程。旧实现按「杀主进程
// 之前拍的快照」杀后代，这个子进程不在快照里，会漏杀。负载高时快照枚举变慢、窗口变大：modules/tools/shell
// 的 TestShellTimeoutKillsTree 2026-12-11 在「3 个全量 go test + 24 个忙等进程」下 1/24 次失败
// （timeout=8 时主进程刚启动不久，正好在创建子进程）。
//
// 不靠负载碰运气：被杀的进程是本测试二进制重新拉起的 helper——主进程先写 ready，再轮询触发文件 go；
// 钩子 beforeKillHook 在「第一张快照之后、杀主进程之前」才创建 go，子进程于是一定落在旧实现
// 「快照之后、杀之前」的窗口里。孙进程同理：子进程先于快照存在（会被拍进快照），钩子 afterSnapshotHook
// 才让它起孙进程。两个钩子都等被触发的进程自己把 pid 写进文件才返回，不靠 sleep 碰时机。

const (
	helperModeEnv = "TENON_PROC_TREE_HELPER"
	helperDirEnv  = "TENON_PROC_TREE_DIR"
	modeSpawner   = "spawner" // 主进程
	modeLeaf      = "leaf"    // 主进程的长命子进程
	modeGrand     = "grand"   // 子进程的长命子进程
)

const (
	fileReady    = "ready"     // 主进程起来了
	fileGo       = "go"        // 触发：主进程起子进程
	fileLeafPID  = "leaf.pid"  // 子进程写自己的 pid
	fileGo2      = "go2"       // 触发：子进程起孙进程
	fileGrandPID = "grand.pid" // 孙进程写自己的 pid
)

// TestProcTreeHelper 不是测试：被下面两条用例当作子进程拉起时，按环境变量扮演主进程 / 子进程 / 孙进程
// （go test 的 helper process 写法）。直接跑时什么都不做。
func TestProcTreeHelper(t *testing.T) {
	mode := os.Getenv(helperModeEnv)
	if mode == "" {
		return
	}
	dir := os.Getenv(helperDirEnv)
	fail := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "helper: "+format+"\n", a...)
		os.Exit(3)
	}
	write := func(name, text string) {
		// 先写临时文件再改名：文件名出现时内容已经完整，读的一方不会读到空文件。
		// 刚创建的文件可能正被别的进程（杀毒、索引）短暂占用，写或改名失败就重试几秒。
		tmp, dst := filepath.Join(dir, name+".tmp"), filepath.Join(dir, name)
		deadline := time.Now().Add(10 * time.Second)
		for {
			err := os.WriteFile(tmp, []byte(text), 0o644)
			if err == nil {
				err = os.Rename(tmp, dst)
			}
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				fail("写 %s：%v", name, err)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	spawn := func(childMode string) {
		if err := helperCmd(childMode, dir).Start(); err != nil {
			fail("起 %s：%v", childMode, err)
		}
	}
	switch mode {
	case modeSpawner:
		write(fileReady, "x")
		awaitFile(filepath.Join(dir, fileGo))
		spawn(modeLeaf)
	case modeLeaf:
		write(fileLeafPID, strconv.Itoa(os.Getpid()))
		awaitFile(filepath.Join(dir, fileGo2))
		spawn(modeGrand)
	case modeGrand:
		write(fileGrandPID, strconv.Itoa(os.Getpid()))
	default:
		fail("未知模式 %q", mode)
	}
	for {
		time.Sleep(time.Second) // 一直活着，等被测的 Kill 来杀
	}
}

// helperCmd 把本测试二进制当作 helper 子进程拉起。
func helperCmd(mode, dir string) *exec.Cmd {
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	cmd := exec.Command(exe, "-test.run=^TestProcTreeHelper$")
	cmd.Env = append(os.Environ(), helperModeEnv+"="+mode, helperDirEnv+"="+dir)
	return cmd
}

// TestKillTreeKillsChildSpawnedAfterSnapshot 主进程在旧实现「快照拍完、还没被杀」之间创建的子进程，
// Kill 也必须杀掉。
//
// 修复前（先拍快照、再杀主进程、按快照杀后代）：子进程不在快照里，Kill 返回后它还活着 → 这条用例失败。
func TestKillTreeKillsChildSpawnedAfterSnapshot(t *testing.T) {
	dir := t.TempDir()
	cmd := startSpawner(t, dir)
	var leaf spawned
	var hookErr error
	beforeKillHook = func() { leaf, hookErr = spawnAndPin(t, dir, fileGo, fileLeafPID) }
	if err := Kill(cmd); err != nil {
		t.Fatalf("Kill 应返回 nil，实际：%v", err)
	}
	if hookErr != nil {
		t.Fatalf("钩子里主进程没能起出子进程（测试前提不成立）：%v", hookErr)
	}
	leaf.assertExited(t, "子进程")
}

// TestKillTreeKillsGrandchildSpawnedAfterSnapshot 子进程在旧实现「它已经被拍进快照、还没被杀」之间创建的
// 孙进程，Kill 也必须杀掉（主进程被杀时，子进程可能正卡在创建孙进程的中途）。
//
// 修复前（只按杀主进程之前那一张快照杀后代）：孙进程不在快照里 → 这条用例失败。
func TestKillTreeKillsGrandchildSpawnedAfterSnapshot(t *testing.T) {
	dir := t.TempDir()
	cmd := startSpawner(t, dir)
	// 子进程先于快照存在：它会被拍进快照，随后才在钩子里起孙进程。
	leaf, err := spawnAndPin(t, dir, fileGo, fileLeafPID)
	if err != nil {
		t.Fatalf("主进程没能起出子进程（测试前提不成立）：%v", err)
	}
	var grand spawned
	var hookErr error
	afterSnapshotHook = func() { // 每一轮快照之后都会被调用：孙进程起过并钉住之后不再重复触发
		if grand.h != 0 || hookErr != nil {
			return
		}
		grand, hookErr = spawnAndPin(t, dir, fileGo2, fileGrandPID)
	}
	if err := Kill(cmd); err != nil {
		t.Fatalf("Kill 应返回 nil，实际：%v", err)
	}
	if hookErr != nil {
		t.Fatalf("钩子里子进程没能起出孙进程（测试前提不成立）：%v", hookErr)
	}
	leaf.assertExited(t, "子进程")
	grand.assertExited(t, "孙进程")
}

// startSpawner 起主进程（helper）并等它就绪。钩子在 Kill 半路上被调用，不能在里面 t.Fatal（主进程会没人杀），
// 所以钩子里的错误由用例在 Kill 返回后自己判。
func startSpawner(t *testing.T, dir string) *exec.Cmd {
	t.Helper()
	cmd := helperCmd(modeSpawner, dir)
	Group(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		beforeKillHook, afterSnapshotHook = nil, nil
		killNow(uint32(cmd.Process.Pid))
		_ = cmd.Wait()
	})
	if err := waitFile(filepath.Join(dir, fileReady), 30*time.Second); err != nil {
		t.Fatalf("主进程没有就绪：%v", err)
	}
	return cmd
}

// spawned 被触发起的进程：pid 与钉住它的句柄。
type spawned struct {
	pid uint32
	h   syscall.Handle
}

// spawnAndPin 创建触发文件，等被触发的进程把自己的 pid 写进 pidFile（它这时一定已经在进程表里），
// 然后打开它的句柄钉住它：句柄开着期间 pid 不会被新进程复用，后面的断言不会认错进程。
// pidFile 已经存在（钩子被多轮调用）时直接钉住已有的进程。用例结束时结束它并关掉句柄，
// 回归（进程树没杀干净）时不留后台进程。
func spawnAndPin(t *testing.T, dir, goFile, pidFile string) (spawned, error) {
	t.Helper()
	path := filepath.Join(dir, pidFile)
	if _, err := os.Stat(path); err != nil {
		if err := os.WriteFile(filepath.Join(dir, goFile), []byte("x"), 0o644); err != nil {
			return spawned{}, err
		}
		if err := waitFile(path, 30*time.Second); err != nil {
			return spawned{}, err
		}
	}
	pid, err := readPID(path, 30*time.Second)
	if err != nil {
		return spawned{}, err
	}
	h, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE|syscall.SYNCHRONIZE, false, pid)
	if err != nil {
		return spawned{}, fmt.Errorf("打开 pid %d：%w", pid, err)
	}
	t.Cleanup(func() {
		_ = syscall.TerminateProcess(h, 1)
		syscall.CloseHandle(h)
	})
	return spawned{pid: pid, h: h}, nil
}

// assertExited 断言进程已经结束。最多等 5 秒：TerminateProcess 是异步的，进程对象稍后才变成有信号。
func (s spawned) assertExited(t *testing.T, who string) {
	t.Helper()
	if st, err := syscall.WaitForSingleObject(s.h, 5000); err != nil || st != syscall.WAIT_OBJECT_0 {
		t.Errorf("Kill 之后%s（pid %d）还活着：WaitForSingleObject 返回 %#x（%v）", who, s.pid, st, err)
	}
}

// readPID 读进程自己写下的 pid。文件刚出现时可能正被别的进程（杀毒、索引）短暂占用，
// 打不开就重试到超时；内容不是 pid 直接报错（文件名出现时内容已经写完整，见 helper 的 write）。
func readPID(path string, d time.Duration) (uint32, error) {
	deadline := time.Now().Add(d)
	for {
		b, err := os.ReadFile(path)
		if err == nil {
			n, cerr := strconv.Atoi(strings.TrimSpace(string(b)))
			if cerr != nil || n <= 0 {
				return 0, fmt.Errorf("%s 里不是 pid：%q", filepath.Base(path), b)
			}
			return uint32(n), nil
		}
		if time.Now().After(deadline) {
			return 0, err
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// killNow 结束 pid 的进程（清理用；打不开或已经退出时什么都不做）。只用 syscall，不依赖被测代码里的
// 辅助函数：把 tree_windows.go 换回修复前的版本时，这两条用例仍能编译并照常失败。
func killNow(pid uint32) {
	h, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return
	}
	defer syscall.CloseHandle(h)
	_ = syscall.TerminateProcess(h, 1)
}

// waitFile 等文件出现（轮询，2ms 一次）；超时返回错误。
func waitFile(path string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s 在 %v 内没有出现", filepath.Base(path), d)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// awaitFile 等文件出现，不设上限（helper 用：没人来触发就一直等）。
func awaitFile(path string) {
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

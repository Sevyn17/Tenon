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
// 被测的窗口：拍完快照之后、杀主进程（或快照里的后代）之前，它又创建了子进程。旧实现按「杀主进程之前拍的
// 快照」杀后代，这个子进程不在快照里，会漏杀。负载高时快照枚举变慢、窗口变大：modules/tools/shell 的
// TestShellTimeoutKillsTree 2026-12-11 在「3 个全量 go test + 24 个忙等进程」下 1/24 次失败
// （timeout=8 时主进程刚启动不久，正好在创建子进程）。
//
// 不靠负载碰运气：被杀的进程是本测试二进制重新拉起的 helper——主进程先写 ready，再轮询触发文件 go；
// 钩子 beforeKillHook 在「杀主进程之前」才创建 go，子进程于是一定落在「快照之后、杀之前」这个窗口里。
// 孙进程同理：子进程先于快照存在（会被拍进快照），钩子 afterSnapshotHook 才让它起孙进程。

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
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			fail("写 %s：%v", name, err)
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

// TestKillTreeKillsChildSpawnedAfterSnapshot 主进程在「快照拍完、还没被杀」之间创建的子进程，Kill 也必须杀掉。
//
// 修复前（先拍快照、再杀主进程、按快照杀后代）：子进程不在快照里，Kill 返回后它还活着 → 这条用例失败。
func TestKillTreeKillsChildSpawnedAfterSnapshot(t *testing.T) {
	dir := t.TempDir()
	cmd, hookErr := startSpawner(t, dir)
	beforeKillHook = func() { *hookErr = trigger(dir, fileGo, fileLeafPID) }
	if err := Kill(cmd); err != nil {
		t.Fatalf("Kill 应返回 nil，实际：%v", err)
	}
	if *hookErr != nil {
		t.Fatalf("钩子里主进程没能起出子进程（测试前提不成立）：%v", *hookErr)
	}
	assertExited(t, readPID(t, filepath.Join(dir, fileLeafPID)), "子进程")
}

// TestKillTreeKillsGrandchildSpawnedAfterSnapshot 子进程在「它已经被拍进快照、还没被杀」之间创建的孙进程，
// Kill 也必须杀掉（主进程被杀时，子进程可能正卡在创建孙进程的中途）。
//
// 修复前（只按杀主进程之前那一张快照杀后代）：孙进程不在快照里 → 这条用例失败。
func TestKillTreeKillsGrandchildSpawnedAfterSnapshot(t *testing.T) {
	dir := t.TempDir()
	cmd, hookErr := startSpawner(t, dir)
	// 子进程先于快照存在：它会被拍进快照，随后才在钩子里起孙进程。
	if err := trigger(dir, fileGo, fileLeafPID); err != nil {
		t.Fatalf("主进程没能起出子进程（测试前提不成立）：%v", err)
	}
	afterSnapshotHook = func() { *hookErr = trigger(dir, fileGo2, fileGrandPID) }
	if err := Kill(cmd); err != nil {
		t.Fatalf("Kill 应返回 nil，实际：%v", err)
	}
	if *hookErr != nil {
		t.Fatalf("钩子里子进程没能起出孙进程（测试前提不成立）：%v", *hookErr)
	}
	assertExited(t, readPID(t, filepath.Join(dir, fileLeafPID)), "子进程")
	if _, err := os.Stat(filepath.Join(dir, fileGrandPID)); err != nil {
		t.Fatalf("子进程没有起出孙进程（测试前提不成立）：%v", err)
	}
	assertExited(t, readPID(t, filepath.Join(dir, fileGrandPID)), "孙进程")
}

// startSpawner 起主进程（helper）并等它就绪。返回它和「钩子里出错的原因」：钩子在 Kill 半路上被调用，
// 不能在里面 t.Fatal（主进程会没人杀），所以把错误记下来，Kill 返回后由用例自己判。
func startSpawner(t *testing.T, dir string) (*exec.Cmd, *error) {
	t.Helper()
	cmd := helperCmd(modeSpawner, dir)
	Group(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var hookErr error
	t.Cleanup(func() {
		beforeKillHook, afterSnapshotHook = nil, nil
		killPIDFile(filepath.Join(dir, fileLeafPID))
		killPIDFile(filepath.Join(dir, fileGrandPID))
		terminate(uint32(cmd.Process.Pid))
		_ = cmd.Wait()
	})
	if err := waitFile(filepath.Join(dir, fileReady), 30*time.Second); err != nil {
		t.Fatalf("主进程没有就绪：%v", err)
	}
	return cmd, &hookErr
}

// trigger 创建触发文件，等被触发的进程把自己的 pid 写进 pidFile（它这时一定已经在进程表里）。
func trigger(dir, goFile, pidFile string) error {
	if err := os.WriteFile(filepath.Join(dir, goFile), []byte("x"), 0o644); err != nil {
		return err
	}
	return waitFile(filepath.Join(dir, pidFile), 30*time.Second)
}

// assertExited 断言 pid 的进程已经结束。最多等 5 秒：TerminateProcess 是异步的，进程对象稍后才变成有信号。
func assertExited(t *testing.T, pid uint32, who string) {
	t.Helper()
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, pid)
	if err != nil {
		return // 打不开：进程已经不在了
	}
	defer syscall.CloseHandle(h)
	if s, err := syscall.WaitForSingleObject(h, 5000); err != nil || s != syscall.WAIT_OBJECT_0 {
		t.Errorf("Kill 之后%s（pid %d）还活着：WaitForSingleObject 返回 %#x（%v）", who, pid, s, err)
	}
}

// readPID 读进程自己写下的 pid。
func readPID(t *testing.T, path string) uint32 {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读 %s：%v", path, err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n <= 0 {
		t.Fatalf("%s 里不是 pid：%q", path, b)
	}
	return uint32(n)
}

// killPIDFile 回归时（进程树没杀干净）留下的进程按 pid 结束掉，不留后台进程；正常路径下什么都不做。
func killPIDFile(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if n, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && n > 0 {
		terminate(uint32(n))
	}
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

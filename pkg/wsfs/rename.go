package wsfs

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"
)

// renameRetry 上限：Windows 上临时文件或目标被别的句柄短暂打开（同目录别的会话回合结束的快照遍历在读、
// 杀毒软件扫描）时 rename 报 ERROR_ACCESS_DENIED / ERROR_SHARING_VIOLATION，过一会儿就好。
// docs/89 K12 压测 200 会话同目录 10 个并发时偶见 write_file 失败并留下 .tenon-edit-* 残留。
var renameRetryFor = 2 * time.Second

// 便于测试替换。
var osRename = os.Rename

// rename 在 Windows 上对瞬时的共享冲突退避重试，其他错误与其他平台直接返回。
func rename(from, to string) error {
	deadline := time.Now().Add(renameRetryFor)
	wait := time.Millisecond
	for {
		err := osRename(from, to)
		if err == nil || !transient(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(wait)
		wait = min(wait*2, 100*time.Millisecond)
	}
}

// transient Windows 上可重试的 rename 错误。
func transient(err error) bool {
	if runtime.GOOS != "windows" {
		return false
	}
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	switch errno {
	case 5, 32, 33: // ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION, ERROR_LOCK_VIOLATION
		return true
	}
	return false
}
